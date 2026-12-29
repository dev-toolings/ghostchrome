package mcp

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/dev-toolings/ghostchrome/internal/core/activation"
	"github.com/dev-toolings/ghostchrome/internal/core/engine"
	"github.com/dev-toolings/ghostchrome/internal/core/scenario"
	mcpgo "github.com/mark3labs/mcp-go/mcp"
	mcpsrv "github.com/mark3labs/mcp-go/server"
)

// The OS owns the listening socket. Only the authenticated session handle
// survives a cold wake. Browser state, refs and pending calls never do.
type demandHub struct {
	mu                   sync.Mutex
	opts                 Options
	version, host, token string
	unused               time.Duration
	started              time.Time
	lastTool             time.Time
	pool                 *scenario.Pool
	clients              map[string]*demandClient
	done                 chan struct{}
	visible              bool
	stopping             bool
	active               int
}

type demandClient struct {
	server            *Server
	transport         *mcpsrv.StreamableHTTPServer
	life              context.Context
	stop              context.CancelFunc
	created, lastTool time.Time
	pending           int
	deleted           bool
}

// Each transport belongs to a single session, including its request ID
// namespace. IDs can be validated on the first POST after socket activation.
type handle string

func (id handle) Generate() string { return string(id) }
func (id handle) Validate(got string) (bool, error) {
	if string(id) != got || id == "" {
		return false, errors.New("invalid session")
	}
	return false, nil
}
func (id handle) Terminate(got string) (bool, error) { return id.Validate(got) }

func (h *demandHub) signature(id string) string {
	mac := hmac.New(sha256.New, []byte(h.token))
	mac.Write([]byte("ghostchrome/mcp/" + id))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}
func (h *demandHub) issue() string {
	id := rand.Text()
	return id + "." + h.signature(id)
}
func (h *demandHub) valid(id string) bool {
	value, sig, ok := strings.Cut(id, ".")
	return ok && len(value) > 0 && len(value) <= 64 && hmac.Equal([]byte(sig), []byte(h.signature(value)))
}

func newHub(opts Options, version, host, token string, unused time.Duration) *demandHub {
	// Explicit connections and persistent profiles belong to stdio. Each
	// interactive HTTP session gets a throwaway browser. Only isolated
	// scenarios share a bounded pool of fresh incognito contexts.
	opts.Connect, opts.UserProfile, opts.SessionName = "", "", ""
	if opts.Policy != nil {
		engine.ActivePolicy = opts.Policy
	}
	return &demandHub{opts: opts, version: version, host: host, token: token, unused: unused,
		started: time.Now(), done: make(chan struct{}), clients: make(map[string]*demandClient), pool: scenario.NewSharedPool(opts.Proxy)}
}

func (h *demandHub) open(id string) *demandClient {
	c := &demandClient{server: newSession(h.opts, h.pool), created: time.Now()}
	c.life, c.stop = context.WithCancel(context.Background())
	srv := c.server.Build("ghostchrome", h.version)
	srv.Use(h.toolLifetime(c))
	c.transport = mcpsrv.NewStreamableHTTPServer(srv,
		mcpsrv.WithSessionIdManager(handle(id)), mcpsrv.WithDisableStreaming(true),
		// Interactive references need a session. Advertise only session-capable
		// revisions, so newer clients can negotiate the legacy handshake.
		mcpsrv.WithStreamableHTTPProtocolVersions(mcpgo.ProtocolVersion20251125, mcpgo.ProtocolVersion20250618, mcpgo.ProtocolVersion20250326),
		mcpsrv.WithStreamableHTTPLogger(slog.New(slog.DiscardHandler)))
	return c
}

// DELETE cancels tool work, not the HTTP channel carrying the result back
// to an outstanding POST. Only dispatched tools extend the warm lease.
func (h *demandHub) toolLifetime(c *demandClient) mcpsrv.ToolHandlerMiddleware {
	return func(next mcpsrv.ToolHandlerFunc) mcpsrv.ToolHandlerFunc {
		return func(parent context.Context, req mcpgo.CallToolRequest) (*mcpgo.CallToolResult, error) {
			ctx, cancel := context.WithCancel(parent)
			detach := context.AfterFunc(c.life, cancel)
			defer func() {
				detach()
				cancel()
				h.mu.Lock()
				c.lastTool = time.Now()
				h.lastTool = c.lastTool
				h.mu.Unlock()
			}()
			if c.life.Err() != nil {
				return mcpgo.NewToolResultError("session cancelled"), nil
			}
			return next(ctx, req)
		}
	}
}

func (c *demandClient) close() {
	c.stop()
	_ = c.transport.Shutdown(context.Background())
	c.server.Close()
}

func (h *demandHub) begin(id string, remove bool) (*demandClient, int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.stopping {
		return nil, http.StatusServiceUnavailable
	}
	c := h.clients[id]
	if c == nil {
		if remove {
			return nil, http.StatusNoContent
		}
		if len(h.clients) >= 128 {
			return nil, http.StatusTooManyRequests
		}
		c = h.open(id)
		h.clients[id] = c
	}
	if c.deleted {
		return nil, http.StatusNotFound
	}
	h.active++
	c.pending++
	if remove {
		c.deleted = true
		c.stop()
	}
	return c, 0
}

func (h *demandHub) end(id string, c *demandClient, unissued bool) {
	h.mu.Lock()
	c.pending--
	h.active--
	release := (c.deleted || unissued) && c.pending == 0
	if release {
		delete(h.clients, id)
		if c.deleted && !h.lastTool.IsZero() {
			h.stopIfEmptyLocked()
		}
	}
	h.mu.Unlock()
	if release {
		c.close()
	}
}

const maxHTTPBody = 4 << 20

func (h *demandHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/mcp" {
		http.NotFound(w, r)
		return
	}
	if r.Host != h.host || len(r.Header.Values("Origin")) > 1 ||
		(r.Header.Get("Origin") != "" && r.Header.Get("Origin") != "http://"+h.host) {
		http.Error(w, "invalid origin", http.StatusForbidden)
		return
	}
	if len(r.Header.Values("Authorization")) != 1 || subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+h.token)) != 1 {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	r.Header.Del("Authorization")
	if r.Method != http.MethodPost && r.Method != http.MethodDelete {
		w.Header().Set("Allow", "POST, DELETE")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	var envelope struct {
		Method string `json:"method"`
	}
	if r.Method == http.MethodPost {
		b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxHTTPBody))
		if err != nil {
			http.Error(w, "request body rejected", http.StatusRequestEntityTooLarge)
			return
		}
		if json.Unmarshal(b, &envelope) != nil || envelope.Method == "" {
			http.Error(w, "expected an MCP request", http.StatusBadRequest)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(b))
	}
	id := r.Header.Get("Mcp-Session-Id")
	if len(r.Header.Values("Mcp-Session-Id")) > 1 {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	handshake := envelope.Method == "initialize" || envelope.Method == "server/discover"
	if handshake {
		if id != "" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		id = h.issue()
	} else if id == "" {
		http.Error(w, "session required", http.StatusBadRequest)
		return
	} else if !h.valid(id) {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	c, status := h.begin(id, r.Method == http.MethodDelete)
	if status != 0 {
		w.WriteHeader(status)
		return
	}
	// A discovery probe without a session header never created a lease.
	defer func() {
		h.end(id, c, handshake && w.Header().Get("Mcp-Session-Id") == "")
	}()
	if r.Method == http.MethodDelete {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	c.transport.ServeHTTP(w, r)
}

func (h *demandHub) stopIfEmptyLocked() {
	if len(h.clients) == 0 && h.active == 0 {
		h.stopLocked()
	}
}

func (h *demandHub) stopLocked() {
	if !h.stopping {
		h.stopping = true
		close(h.done)
	}
}

// Schedule the earliest lease boundary instead of polling once per second.
// The upper bound also covers newly arrived sessions and pool-only work.
func (h *demandHub) nextSweep() time.Duration {
	h.mu.Lock()
	defer h.mu.Unlock()
	delay := h.unused
	if h.opts.IdleTimeout > 0 {
		delay = min(delay, h.opts.IdleTimeout)
	}
	for _, c := range h.clients {
		left := h.unused - time.Since(c.created)
		if !c.lastTool.IsZero() {
			if h.opts.IdleTimeout <= 0 {
				continue
			}
			left = h.opts.IdleTimeout - time.Since(c.lastTool)
		}
		if left <= 0 {
			// A busy client or an open visible page outlived its lease.
			if c.pending > 0 {
				left = time.Second
			} else if h.visible {
				left = 15 * time.Second
			}
		}
		delay = min(delay, left)
	}
	return max(time.Millisecond, delay)
}

// collect only retires sessions with no calls in flight. Discovery traffic
// and pings do not extend the warm browser lease. A live visible page wins
// over both timers, including during explicit garbage collection.
func (h *demandHub) collect(now time.Time, manual bool) activation.Status {
	h.mu.Lock()
	var retired []*demandClient
	visible := false
	for id, c := range h.clients {
		if c.pending > 0 {
			continue
		}
		if c.lastTool.IsZero() {
			if !manual && now.Sub(c.created) < h.unused {
				continue
			}
		} else if h.opts.IdleTimeout <= 0 || now.Sub(c.lastTool) < h.opts.IdleTimeout {
			continue
		}
		if !h.opts.Headless {
			s := c.server
			s.mu.Lock()
			keep := s.browser != nil && !s.nothingLeftOpenLocked()
			s.mu.Unlock()
			if keep {
				visible = true
				continue
			}
		}
		delete(h.clients, id)
		retired = append(retired, c)
	}
	h.visible = visible
	if manual || !h.lastTool.IsZero() || now.Sub(h.started) >= h.unused {
		h.stopIfEmptyLocked()
	}
	s := h.statusLocked()
	s.Collected = len(retired)
	h.mu.Unlock()
	for _, c := range retired {
		c.close()
	}
	if s.Reason != "stopping" && h.opts.IdleTimeout > 0 {
		h.pool.Reap(h.opts.IdleTimeout)
	}
	return s
}

func (h *demandHub) statusLocked() activation.Status {
	s := activation.Status{PID: os.Getpid(), Version: h.version, Active: h.active, Sessions: len(h.clients), Reason: "discovery"}
	if !h.lastTool.IsZero() {
		last := h.lastTool.UTC()
		s.LastTool = &last
		s.Reason = "warm"
	}
	if h.visible {
		s.Reason = "visible-page"
	}
	if h.active != 0 {
		s.Reason = "in-flight"
	}
	if h.stopping {
		s.Reason = "stopping"
	}
	return s
}

func (h *demandHub) close() {
	h.mu.Lock()
	h.stopping = true
	clients := h.clients
	h.clients = nil
	h.mu.Unlock()
	for _, c := range clients {
		c.close()
	}
	h.pool.Close()
}

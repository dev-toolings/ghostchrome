package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/dev-toolings/ghostchrome/internal/core/activation"
)

const unusedTimeout = 30 * time.Second

// ServeActivated is the worker entry point for a single user socket. The
// OS keeps the listening descriptor when the worker drops its copy.
func ServeActivated(ctx context.Context, home, version string, opts Options) error {
	info, key, err := activation.Load(home)
	if err != nil {
		return err
	}
	opts.Stealth = info.Stealth || opts.Stealth
	listener, err := activation.Listener(info.URL)
	if err != nil {
		return err
	}
	defer listener.Close()
	control, cleanup, err := activation.Control(home)
	if err != nil {
		return err
	}
	defer cleanup()
	if _, err = os.Lstat(filepath.Join(home, ".ghostchrome", "setup.lock")); !errors.Is(err, os.ErrNotExist) {
		return errors.New("MCP activation is changing")
	}
	host := strings.TrimSuffix(strings.TrimPrefix(info.URL, "http://"), "/mcp")
	h := newHub(opts, version, host, key, unusedTimeout)
	return h.serve(ctx, listener, control)
}

func (h *demandHub) serve(ctx context.Context, listener, control net.Listener) error {
	defer h.close()
	server := func(handler http.Handler) *http.Server {
		return &http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second,
			IdleTimeout: 15 * time.Second, MaxHeaderBytes: 32 << 10, ErrorLog: log.New(io.Discard, "", 0),
			BaseContext: func(net.Listener) context.Context { return ctx }}
	}
	api := server(h)
	admin := server(http.HandlerFunc(h.control))
	failed := make(chan error, 2)
	go func() { failed <- api.Serve(listener) }()
	go func() { failed <- admin.Serve(control) }()
	timer := time.NewTimer(h.nextSweep())
	defer timer.Stop()
	var err error
loop:
	for {
		select {
		case <-ctx.Done():
			break loop
		case err = <-failed:
			break loop
		case <-h.done:
			break loop
		case <-timer.C:
			h.collect(time.Now(), false)
			timer.Reset(h.nextSweep())
		}
	}
	// Finish sending any pending HTTP responses (including the gc receipt)
	// before closing the session transports and the shared scenario pool.
	if errors.Is(err, http.ErrServerClosed) {
		err = nil
	}
	return errors.Join(err, api.Shutdown(context.Background()), admin.Shutdown(context.Background()))
}

func (h *demandHub) control(w http.ResponseWriter, r *http.Request) {
	var s activation.Status
	switch {
	case r.Method == "GET" && r.URL.Path == "/ps":
		h.mu.Lock()
		s = h.statusLocked()
		h.mu.Unlock()
	case r.Method == "POST" && r.URL.Path == "/gc":
		s = h.collect(time.Now(), true)
	case r.Method == "POST" && r.URL.Path == "/reload":
		// Stop admitting work under the same lock as begin. HTTP shutdown
		// drains accepted calls before close releases their browsers.
		h.mu.Lock()
		h.stopLocked()
		s = h.statusLocked()
		h.mu.Unlock()
	default:
		http.NotFound(w, r)
		return
	}
	s.RSSKiB = activation.ResidentKiB()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(s)
}

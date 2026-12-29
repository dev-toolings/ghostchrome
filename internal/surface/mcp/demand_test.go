package mcp

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/dev-toolings/ghostchrome/internal/core/engine"
	mcpgo "github.com/mark3labs/mcp-go/mcp"
	mcpsrv "github.com/mark3labs/mcp-go/server"
)

const initBody = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"test","version":"1"}}}`
const listBody = `{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`
const waitBody = `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"hold","arguments":{}}}`

func testHub(t *testing.T) *demandHub {
	t.Helper()
	h := newHub(Options{Headless: true, UserProfile: "must-not-use", Connect: "auto", IdleTimeout: 5 * time.Minute}, "test", "127.0.0.1:7777", "fixture", unusedTimeout)
	t.Cleanup(h.close)
	return h
}

func post(h *demandHub, id, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, "http://"+h.host+"/mcp", strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+h.token)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Accept", "application/json, text/event-stream")
	if id != "" {
		r.Header.Set("Mcp-Session-Id", id)
		r.Header.Set("MCP-Protocol-Version", "2025-11-25")
	}
	if body == "" {
		r.Method = http.MethodDelete
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func initClient(t *testing.T, h *demandHub) string {
	t.Helper()
	w := post(h, "", initBody)
	id := w.Header().Get("Mcp-Session-Id")
	if w.Code != 200 || id == "" || !h.valid(id) {
		t.Fatalf("initialize status %d, missing or invalid session", w.Code)
	}
	w = post(h, id, `{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	if w.Code != 202 {
		t.Fatalf("initialized returned %d", w.Code)
	}
	return id
}

func TestDemandRejectsBeforeDispatch(t *testing.T) {
	h := testHub(t)
	for _, tc := range []struct {
		host, origin, key string
		status            int
	}{
		{h.host, "", "", 401}, {h.host, "", "wrong", 401}, {h.host, "null", h.token, 403},
		{"localhost", "", h.token, 403}, {h.host, "https://other.invalid", h.token, 403},
	} {
		r := httptest.NewRequest("POST", "http://"+tc.host+"/mcp", strings.NewReader(initBody))
		r.Header.Set("Origin", tc.origin)
		r.Header.Set("Authorization", "Bearer "+tc.key)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != tc.status || strings.Contains(w.Body.String(), h.token) {
			t.Fatalf("rejection %d, want %d", w.Code, tc.status)
		}
	}
	if post(h, "", listBody).Code != 400 || post(h, "unknown", listBody).Code != 404 || post(h, "", "{").Code != 400 || post(h, "", strings.Repeat("x", maxHTTPBody+1)).Code != 413 {
		t.Fatal("invalid request accepted")
	}
	if len(h.clients) != 0 || !h.lastTool.IsZero() {
		t.Fatal("invalid traffic allocated sessions")
	}
}

func TestDemandDiscoveryAndColdWake(t *testing.T) {
	h := testHub(t)
	now := time.Now()
	ids := make(map[string]bool)
	for range 10 {
		id := initClient(t, h)
		if ids[id] {
			t.Fatal("session reused")
		}
		ids[id] = true
		c := h.clients[id]
		if c.server.opts.Connect != "" || c.server.opts.UserProfile != "" || c.server.tests != h.pool || c.server.browser != nil {
			t.Fatal("wrong ownership or eager browser")
		}
		if w := post(h, id, listBody); w.Code != 200 || !strings.Contains(w.Body.String(), `"scenario"`) {
			t.Fatal("tools/list failed")
		}
	}
	if s := h.collect(now.Add(29*time.Second), false); s.Sessions != 10 || s.LastTool != nil || s.Reason != "discovery" {
		t.Fatalf("premature collection: %+v", s)
	}
	if s := h.collect(time.Now().Add(unusedTimeout), false); s.Sessions != 0 || s.Collected != 10 || s.Reason != "stopping" {
		t.Fatalf("retained discovery sessions: %+v", s)
	}
	next := testHub(t)
	for id := range ids {
		if post(h, id, listBody).Code != 503 {
			t.Fatal("accepted request during shutdown")
		}
		if w := post(next, id, listBody); w.Code != 200 || !strings.Contains(w.Body.String(), `"scenario"`) {
			t.Fatal("cold wake failed")
		}
		if next.clients[id].server.refs() != nil {
			t.Fatal("recovered a stale ref table")
		}
	}
	if s := next.collect(time.Now(), true); s.Collected != 10 || s.Reason != "stopping" {
		t.Fatalf("manual collection: %+v", s)
	}
}

func TestDemandToolLeaseAndIsolation(t *testing.T) {
	h := testHub(t)
	a, b := initClient(t, h), initClient(t, h)
	ca, cb := h.clients[a], h.clients[b]
	if ca.server == cb.server || ca.transport == cb.transport {
		t.Fatal("shared interactive owner")
	}
	ca.server.opsSession().SetRefs(&engine.PageSnapshot{})
	if cb.server.refs() != nil {
		t.Fatal("cross-session references")
	}
	w := post(h, b, `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"scenario","arguments":{"steps":[]}}}`)
	if w.Code != 200 || !json.Valid(w.Body.Bytes()) || !strings.Contains(w.Body.String(), `"isError":true`) {
		t.Fatal("expected tool error")
	}
	if h.active != 0 || cb.lastTool.IsZero() {
		t.Fatal("call lease leaked")
	}
	if s := h.collect(cb.lastTool.Add(5*time.Minute-time.Nanosecond), true); s.Collected != 1 || s.Sessions != 1 || s.Reason != "warm" || !ca.server.closed || cb.server.closed {
		t.Fatalf("unsafe gc: %+v", s)
	}
	if post(h, b, listBody).Code != 200 {
		t.Fatal("peer invalidated")
	}
	if s := h.collect(cb.lastTool.Add(5*time.Minute), false); s.Collected != 1 || s.Reason != "stopping" || !cb.server.closed {
		t.Fatal("expired tool session not collected")
	}
}

func TestDemandReloadDrainsActiveCalls(t *testing.T) {
	h := testHub(t)
	id := initClient(t, h)
	c, status := h.begin(id, false)
	if status != 0 {
		t.Fatal("could not start request")
	}
	defer h.end(id, c, false)
	for range 2 {
		w := httptest.NewRecorder()
		h.control(w, httptest.NewRequest(http.MethodPost, "http://localhost/reload", nil))
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"reason":"stopping"`) {
			t.Fatalf("reload returned %d", w.Code)
		}
	}
	select {
	case <-h.done:
	default:
		t.Fatal("worker did not drain")
	}
	if c.life.Err() != nil || h.active != 1 || post(h, id, listBody).Code != http.StatusServiceUnavailable {
		t.Fatal("reload cancelled an active call or admitted new work")
	}
}

func TestDemandCancelAndDeleteDuringCall(t *testing.T) {
	ready := make(chan struct{}, 2)
	old := ExtraToolRegistrars
	ExtraToolRegistrars = []func(*mcpsrv.MCPServer){func(s *mcpsrv.MCPServer) {
		s.AddTool(mcpgo.NewTool("hold"), func(ctx context.Context, _ mcpgo.CallToolRequest) (*mcpgo.CallToolResult, error) {
			ready <- struct{}{}
			select {
			case <-ctx.Done():
				return mcpgo.NewToolResultError("cancelled"), nil
			case <-time.After(5 * time.Second):
				return mcpgo.NewToolResultError("timeout"), nil
			}
		})
	}}
	defer func() { ExtraToolRegistrars = old }()
	h := testHub(t)
	a, b := initClient(t, h), initClient(t, h)
	launch := func(id string) <-chan string {
		done := make(chan string, 1)
		go func() { done <- post(h, id, waitBody).Body.String() }()
		select {
		case <-ready:
		case <-time.After(time.Second):
			t.Fatal("tool did not start")
		}
		return done
	}
	first, second := launch(a), launch(b)
	if s := h.collect(time.Now().Add(time.Hour), true); s.Active != 2 || s.Sessions != 2 || s.Reason != "in-flight" {
		t.Fatal("busy worker not protected")
	}
	w := httptest.NewRecorder()
	h.control(w, httptest.NewRequest(http.MethodPost, "http://localhost/gc", nil))
	if !strings.Contains(w.Body.String(), `"collected":0`) || !strings.Contains(w.Body.String(), `"active_calls":2`) {
		t.Fatal("gc did not return an explicit zero for busy clients")
	}
	if post(h, a, `{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":3}}`).Code != 202 {
		t.Fatal("cancellation rejected")
	}
	select {
	case reply := <-first:
		if !json.Valid([]byte(reply)) || !strings.Contains(reply, "cancelled") {
			t.Fatal("missing cancellation response")
		}
	case <-time.After(time.Second):
		t.Fatal("cancellation not delivered")
	}
	if s := h.collect(time.Now(), true); s.Active != 1 || s.Sessions != 2 {
		t.Fatal("peer affected by cancellation")
	}
	if post(h, b, "").Code != 204 {
		t.Fatal("delete failed")
	}
	select {
	case reply := <-second:
		if !json.Valid([]byte(reply)) || !strings.Contains(reply, "cancelled") {
			t.Fatal("missing disconnect response")
		}
	case <-time.After(time.Second):
		t.Fatal("disconnect did not cancel pending call")
	}
	if h.active != 0 || len(h.clients) != 1 || h.clients[a] == nil {
		t.Fatal("wrong session cleanup")
	}
	if post(h, a, "").Code != 204 || len(h.clients) > 0 {
		t.Fatal("final session leaked")
	}
}

func TestDemandProtectsOpenVisiblePage(t *testing.T) {
	if testing.Short() {
		t.Skip("requires isolated Chrome")
	}
	h := testHub(t)
	id := initClient(t, h)
	c := h.clients[id]
	s := c.server
	s.mu.Lock()
	_, page, err := s.ensurePageLocked()
	s.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if err = page.Navigate("data:text/html,<title>Retain</title>"); err != nil {
		t.Fatal(err)
	}
	if err = page.WaitLoad(); err != nil {
		t.Fatal(err)
	}
	// Exercise the visible-page policy on a real target without showing a
	// browser window on the developer's desktop.
	h.opts.Headless = false
	c.lastTool = time.Now().Add(-time.Hour)
	for _, manual := range []bool{false, true} {
		status := h.collect(time.Now(), manual)
		if status.Reason != "visible-page" || status.Collected != 0 || s.closed {
			t.Fatal("visible page was reclaimed")
		}
	}
	if err = page.Navigate("about:blank"); err != nil {
		t.Fatal(err)
	}
	if err = page.WaitLoad(); err != nil {
		t.Fatal(err)
	}
	if status := h.collect(time.Now(), true); status.Collected != 1 || !s.closed {
		t.Fatal("blank session not released")
	}
}

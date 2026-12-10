package mcp

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/dev-toolings/ghostchrome/internal/core/engine"
	"github.com/go-rod/rod/lib/proto"
	mcpgo "github.com/mark3labs/mcp-go/mcp"
)

func callTool(t *testing.T, handler func(context.Context, mcpgo.CallToolRequest) (*mcpgo.CallToolResult, error), args map[string]any) (bool, string) {
	t.Helper()
	req := mcpgo.CallToolRequest{}
	req.Params.Arguments = args
	res, err := handler(context.Background(), req)
	if err != nil {
		t.Fatalf("call %v: %v", args, err)
	}
	var text []string
	for _, c := range res.Content {
		if tc, ok := c.(mcpgo.TextContent); ok {
			text = append(text, tc.Text)
		}
	}
	return res.IsError, strings.Join(text, "\n")
}

func listedTabs(t *testing.T, s *Server) []engine.TabInfo {
	t.Helper()
	isErr, text := callTool(t, s.handleTabs, map[string]any{"action": "list"})
	if isErr {
		t.Fatalf("tabs list: %s", text)
	}
	var tabs []engine.TabInfo
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, "[") {
			if err := json.Unmarshal([]byte(line), &tabs); err != nil {
				t.Fatalf("decode tabs: %v", err)
			}
		}
	}
	return tabs
}

func tabIndex(t *testing.T, tabs []engine.TabInfo, title string) int {
	t.Helper()
	for _, tab := range tabs {
		if tab.Title == title {
			return tab.Index
		}
	}
	t.Fatalf("no tab titled %q in %+v", title, tabs)
	return -1
}

// A tab the server did not open (one the user opens, or a sign-in flow) is
// first seen by `tabs list`. Listing used to attach it through a browser
// clone bounded to 250 ms, and rod caches the attached page with that
// context: once it expired, switching to, evaluating in or closing the tab
// failed at once with "context deadline exceeded", and the server's
// liveness probe replaced it with a blank tab.
func TestTabsOnTabOpenedOutsideTheServer(t *testing.T) {
	if testing.Short() {
		t.Skip("requires Chrome")
	}
	s := New(Options{Headless: true, TimeoutSec: 15})
	defer s.Close()
	if isErr, text := callTool(t, s.handleNavigate, map[string]any{"url": "data:text/html,<title>own</title>own"}); isErr {
		t.Fatalf("navigate: %s", text)
	}

	// Open a tab behind the server's back: a raw CDP target, never attached.
	s.mu.Lock()
	rb := s.browser.RodBrowser()
	s.mu.Unlock()
	if _, err := (proto.TargetCreateTarget{URL: "data:text/html,<title>outside</title>outside"}).Call(rb); err != nil {
		t.Fatalf("create target: %v", err)
	}
	var tabs []engine.TabInfo
	deadline := time.Now().Add(5 * time.Second)
	for {
		tabs = listedTabs(t, s)
		if len(tabs) == 2 && (tabs[0].Title == "outside" || tabs[1].Title == "outside") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("outside tab never listed: %+v", tabs)
		}
		time.Sleep(100 * time.Millisecond)
	}
	time.Sleep(400 * time.Millisecond) // past the old 250 ms listing context

	if isErr, text := callTool(t, s.handleTabs, map[string]any{"action": "switch", "index": tabIndex(t, tabs, "outside")}); isErr {
		t.Fatalf("switch to the outside tab: %s", text)
	}
	if isErr, text := callTool(t, s.handleEval, map[string]any{"expression": "document.title"}); isErr || text != "outside" {
		t.Fatalf("eval in the outside tab = %q (error %v), want outside", text, isErr)
	}

	tabs = listedTabs(t, s)
	if isErr, text := callTool(t, s.handleTabs, map[string]any{"action": "close", "index": tabIndex(t, tabs, "own")}); isErr {
		t.Fatalf("close the server's first tab: %s", text)
	}
	tabs = listedTabs(t, s)
	if len(tabs) != 1 || tabs[0].Title != "outside" || !tabs[0].Active {
		t.Fatalf("after close: %+v, want only the active outside tab", tabs)
	}
}

// An agent that closes its tabs is done browsing. In a Chrome the server
// launched, the last close used to leave an empty window behind (the first
// about:blank tab, or no tab at all on macOS) for as long as the agent session
// lived, since nothing ever quits a visible Chrome. Now Chrome quits with its
// last page and the next call relaunches it.
func TestTabsCloseQuitsChromeWithItsLastPage(t *testing.T) {
	if testing.Short() {
		t.Skip("requires Chrome")
	}
	s := New(Options{Headless: true, TimeoutSec: 15})
	defer s.Close()
	held := func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.browser != nil
	}
	open := func(title string) {
		t.Helper()
		if isErr, text := callTool(t, s.handleTabs, map[string]any{"action": "new", "url": "data:text/html,<title>" + title + "</title>" + title}); isErr {
			t.Fatalf("open %s: %s", title, text)
		}
	}
	closeTab := func(title string) string {
		t.Helper()
		isErr, text := callTool(t, s.handleTabs, map[string]any{"action": "close", "index": tabIndex(t, listedTabs(t, s), title)})
		if isErr {
			t.Fatalf("close %s: %s", title, text)
		}
		return text
	}

	// The tab Chrome starts with stays blank; the agent works in two of its own.
	open("first")
	open("second")
	if text := closeTab("first"); strings.Contains(text, "quit") || !held() {
		t.Fatalf("closing one of two pages: %q, browser held=%v; want Chrome kept", text, held())
	}
	// Only the blank tab is left once the second page goes: nothing to look at.
	if text := closeTab("second"); !strings.Contains(text, "Chrome quit") || held() {
		t.Fatalf("closing the last page: %q, browser held=%v; want Chrome quit", text, held())
	}

	// The next call relaunches a fresh Chrome.
	tabs := listedTabs(t, s)
	if !held() || len(tabs) != 1 || !engine.IsBlankTabURL(tabs[0].URL) {
		t.Fatalf("after the quit: held=%v tabs=%+v, want a relaunched Chrome on one blank tab", held(), tabs)
	}

	// While another server works in this Chrome, it is not this server's to quit.
	s.mu.Lock()
	s.profileDir = t.TempDir()
	dir := s.profileDir
	s.mu.Unlock()
	release, err := engine.RegisterProfileTenant(dir)
	if err != nil {
		t.Fatalf("register a guest: %v", err)
	}
	open("shared")
	if text := closeTab("shared"); strings.Contains(text, "quit") || !held() {
		release()
		t.Fatalf("closing the last page with a guest attached: %q, browser held=%v; want Chrome kept", text, held())
	}
	release()
}

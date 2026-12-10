package mcp

import (
	"context"
	"errors"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/dev-toolings/ghostchrome/internal/core/engine"
	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/proto"
	mcpgo "github.com/mark3labs/mcp-go/mcp"
)

func TestMCPFunctionalMatrix10(t *testing.T) {
	if testing.Short() {
		t.Skip("requires real Chrome lifecycle scenarios")
	}

	cases := []string{
		"lazy_launch_alive",
		"prewarm_launch_alive",
		"recent_idle_keeps_browser",
		"expired_idle_reaps_browser",
		"idle_reap_then_relaunch",
		"crash_then_relaunch",
		"terminal_close_rejects_ensure",
		"terminal_close_rejects_prewarm",
		"concurrent_terminal_close",
		"with_page_runs_callback",
	}
	if len(cases) != 10 {
		t.Fatalf("MCP functional cases = %d, want 10", len(cases))
	}
	for _, name := range cases {
		t.Run(name, func(t *testing.T) {
			runMCPFunctionalCase(t, name)
		})
	}
}

func runMCPFunctionalCase(t *testing.T, name string) {
	t.Helper()
	s := New(Options{Headless: true, TimeoutSec: 10, IdleTimeout: time.Second})
	defer s.Close()
	launch := func() (*engine.Browser, *rod.Page) {
		s.mu.Lock()
		b, p, err := s.ensurePageLocked()
		s.mu.Unlock()
		if err != nil {
			t.Fatalf("ensure page: %v", err)
		}
		return b, p
	}

	switch name {
	case "lazy_launch_alive":
		b, _ := launch()
		if !b.Alive(time.Second) {
			t.Fatal("lazy browser not alive")
		}
	case "prewarm_launch_alive":
		s.PrewarmAsync()
		b, _ := launch()
		if !b.Alive(time.Second) {
			t.Fatal("prewarmed browser not alive")
		}
	case "recent_idle_keeps_browser":
		b, _ := launch()
		s.reapIfIdle()
		s.mu.Lock()
		got := s.browser
		s.mu.Unlock()
		if got != b {
			t.Fatal("recent browser was reaped")
		}
	case "expired_idle_reaps_browser":
		launch()
		s.mu.Lock()
		s.lastActivity = time.Now().Add(-2 * time.Second)
		s.mu.Unlock()
		s.reapIfIdle()
		s.mu.Lock()
		got := s.browser
		s.mu.Unlock()
		if got != nil {
			t.Fatal("expired browser was not reaped")
		}
	case "idle_reap_then_relaunch":
		b1, _ := launch()
		s.mu.Lock()
		s.lastActivity = time.Now().Add(-2 * time.Second)
		s.mu.Unlock()
		s.reapIfIdle()
		b2, _ := launch()
		if b1 == b2 {
			t.Fatal("idle reap did not relaunch")
		}
	case "crash_then_relaunch":
		b1, _ := launch()
		_ = b1.RodBrowser().Close()
		deadline := time.Now().Add(5 * time.Second)
		for b1.Alive(100*time.Millisecond) && time.Now().Before(deadline) {
			time.Sleep(25 * time.Millisecond)
		}
		b2, _ := launch()
		if b1 == b2 {
			t.Fatal("crash did not relaunch")
		}
	case "terminal_close_rejects_ensure":
		launch()
		s.Close()
		s.mu.Lock()
		_, _, err := s.ensurePageLocked()
		s.mu.Unlock()
		if !errors.Is(err, errServerClosed) {
			t.Fatalf("ensure after close = %v", err)
		}
	case "terminal_close_rejects_prewarm":
		launch()
		s.Close()
		s.PrewarmAsync()
		s.mu.Lock()
		got := s.browser
		s.mu.Unlock()
		if got != nil {
			t.Fatal("prewarm relaunched after close")
		}
	case "concurrent_terminal_close":
		launch()
		var wg sync.WaitGroup
		wg.Add(8)
		for range 8 {
			go func() { defer wg.Done(); s.Close() }()
		}
		wg.Wait()
	case "with_page_runs_callback":
		called := false
		result, err := s.withPage(context.Background(), func(p *rod.Page) (*mcpgo.CallToolResult, error) {
			called = true
			if _, err := p.Info(); err != nil {
				return nil, err
			}
			return mcpgo.NewToolResultText("ok"), nil
		})
		if err != nil || result == nil || !called {
			t.Fatalf("withPage result=%v called=%v err=%v", result, called, err)
		}
	default:
		t.Fatalf("unknown MCP case %q", name)
	}
}

func TestServerCloseIsTerminalBeforeLaunch(t *testing.T) {
	s := New(Options{Headless: true, TimeoutSec: 10})
	s.Close()
	s.PrewarmAsync()

	s.mu.Lock()
	_, _, err := s.ensurePageLocked()
	s.mu.Unlock()
	if !errors.Is(err, errServerClosed) {
		t.Fatalf("ensure after Close error = %v, want %v", err, errServerClosed)
	}

	called := false
	result, err := s.withPage(context.Background(), func(*rod.Page) (*mcpgo.CallToolResult, error) {
		called = true
		return nil, nil
	})
	if err != nil {
		t.Fatalf("withPage after Close: %v", err)
	}
	if called {
		t.Fatal("withPage callback ran after terminal Close")
	}
	if result == nil || !result.IsError {
		t.Fatalf("withPage after Close result = %#v, want MCP error", result)
	}
}

func TestServerCloseAfterPrewarmCannotRelaunch(t *testing.T) {
	if testing.Short() {
		t.Skip("requires Chrome")
	}

	s := New(Options{Headless: true, TimeoutSec: 10})
	s.PrewarmAsync()
	deadline := time.Now().Add(10 * time.Second)
	for {
		s.mu.Lock()
		launched := s.browser != nil
		s.mu.Unlock()
		if launched {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("prewarm did not launch Chrome")
		}
		time.Sleep(10 * time.Millisecond)
	}

	s.Close()
	s.PrewarmAsync()
	s.mu.Lock()
	closed, browser := s.closed, s.browser
	s.mu.Unlock()
	if !closed || browser != nil {
		t.Fatalf("terminal state after Close: closed=%v browser=%p", closed, browser)
	}
}

// TestReapIfIdleNoBrowserIsNoop guards the cheap path: with no browser held
// (or reaping disabled) the reaper must never panic and must leave state alone.
// Runs without Chrome.
func TestReapIfIdleNoBrowserIsNoop(t *testing.T) {
	s := New(Options{IdleTimeout: time.Minute})
	s.reapIfIdle() // browser == nil, lastActivity zero
	if s.browser != nil {
		t.Fatal("reapIfIdle materialized a browser out of nothing")
	}

	// Disabled reaper never touches anything, even with a stale lastActivity.
	s2 := New(Options{IdleTimeout: 0})
	s2.lastActivity = time.Now().Add(-time.Hour)
	s2.reapIfIdle()
}

// TestReapIfIdleReleasesThenRelaunches proves the fix: after IdleTimeout of no
// activity the held Chrome is released, but the server stays usable and the
// next ensurePageLocked spins up a fresh browser on demand.
func TestReapIfIdleReleasesThenRelaunches(t *testing.T) {
	if testing.Short() {
		t.Skip("requires Chrome")
	}
	s := New(Options{Headless: true, TimeoutSec: 15, IdleTimeout: time.Second})
	defer s.Close()

	s.mu.Lock()
	b1, _, err := s.ensurePageLocked()
	s.mu.Unlock()
	if err != nil {
		t.Fatalf("first launch: %v", err)
	}

	// Recent activity: the reaper must leave the browser alone.
	s.reapIfIdle()
	s.mu.Lock()
	stillHeld := s.browser
	s.mu.Unlock()
	if stillHeld == nil {
		t.Fatal("reaped a browser that was just active")
	}

	// Simulate the timeout having elapsed, then reap.
	s.mu.Lock()
	s.lastActivity = time.Now().Add(-2 * time.Second)
	s.mu.Unlock()
	s.reapIfIdle()
	s.mu.Lock()
	reaped := s.browser == nil && s.refs() == nil
	s.mu.Unlock()
	if !reaped {
		t.Fatal("idle browser was not released")
	}

	// Server is still alive: the next call relaunches Chrome on demand.
	s.mu.Lock()
	b2, page2, err := s.ensurePageLocked()
	s.mu.Unlock()
	if err != nil {
		t.Fatalf("relaunch after idle reap: %v", err)
	}
	if b2 == b1 {
		t.Fatal("expected a fresh browser after reap, got the released handle")
	}
	if _, err := page2.Info(); err != nil {
		t.Fatalf("relaunched page unusable: %v", err)
	}
}

func TestReapIfIdleAttachedAndHeaded(t *testing.T) {
	now := time.Now().Add(-time.Hour)
	cases := []struct {
		name     string
		opts     Options
		released bool
	}{
		// The user's Chrome is never closed, but the tab the server opened in
		// it is (Browser.Close on an attach-fresh handle closes only that tab).
		{"attached, page idle elapsed", Options{Headless: true, Connect: "ws://127.0.0.1:9222", IdleTimeout: time.Second, PageIdleTimeout: time.Second}, true},
		{"attached, page stage disabled", Options{Headless: true, Connect: "ws://127.0.0.1:9222", IdleTimeout: time.Second, PageIdleTimeout: -1}, false},
		// A named session's serve daemon cleans its own pages.
		{"named session", Options{Headless: true, Connect: "ws://127.0.0.1:9222", SessionName: "work", IdleTimeout: time.Second, PageIdleTimeout: time.Second}, false},
		{"headed", Options{Headless: false, IdleTimeout: time.Second, PageIdleTimeout: time.Second}, false},
	}
	for _, tc := range cases {
		s := New(tc.opts)
		s.browser = &engine.Browser{}
		s.lastActivity = now
		s.reapIfIdle()
		if got := s.browser == nil; got != tc.released {
			t.Errorf("%s: released=%v, want %v", tc.name, got, tc.released)
		}
	}
}

// TestReapIfIdleBlanksPagesBeforeRelease covers the earlier stage: after
// PageIdleTimeout the owned Chrome stays up but its page is back on
// about:blank and the old refs are gone.
func TestReapIfIdleBlanksPagesBeforeRelease(t *testing.T) {
	if testing.Short() {
		t.Skip("requires Chrome")
	}
	s := New(Options{Headless: true, TimeoutSec: 15, IdleTimeout: time.Hour, PageIdleTimeout: time.Second})
	defer s.Close()

	s.mu.Lock()
	b1, page, err := s.ensurePageLocked()
	s.mu.Unlock()
	if err != nil {
		t.Fatalf("launch: %v", err)
	}
	if err := page.Navigate("data:text/html,<h1>loaded</h1>"); err != nil {
		t.Fatalf("navigate: %v", err)
	}

	s.mu.Lock()
	s.lastActivity = time.Now().Add(-2 * time.Second)
	s.mu.Unlock()
	s.reapIfIdle()

	s.mu.Lock()
	held, blanked, refs := s.browser, s.pagesBlanked, s.refs()
	s.mu.Unlock()
	if held != b1 || !blanked || refs != nil {
		t.Fatalf("held=%v blanked=%v refs=%v: want the same browser, pages blanked, refs dropped", held == b1, blanked, refs)
	}
	href, err := page.Timeout(5 * time.Second).Eval("() => location.href")
	if err != nil || href.Value.Str() != "about:blank" {
		t.Fatalf("page after cleanup: href=%v err=%v, want about:blank", href, err)
	}

	// The next tool call is activity again: the stage can run once more later.
	s.mu.Lock()
	_, _, err = s.ensurePageLocked()
	again := s.pagesBlanked
	s.mu.Unlock()
	if err != nil || again {
		t.Fatalf("after a call: err=%v blanked=%v", err, again)
	}
}

func TestPrewarmFromEnvIsOptIn(t *testing.T) {
	cases := []struct {
		prewarm, lazy string
		want          bool
	}{
		{"", "", false},
		{"", "1", false},
		{"", "0", true},
		{"1", "", true},
		{"true", "1", true},
		{"0", "0", false},
		{"bogus", "", false},
	}
	for _, c := range cases {
		t.Setenv("GHOSTCHROME_MCP_PREWARM", c.prewarm)
		t.Setenv("GHOSTCHROME_MCP_LAZY", c.lazy)
		if got := PrewarmFromEnv(); got != c.want {
			t.Errorf("PREWARM=%q LAZY=%q: got %v, want %v", c.prewarm, c.lazy, got, c.want)
		}
	}
}

// The reaper queues on s.mu behind a running call. The idle clock must start
// when that call returns, or the reaper releases Chrome (and a temporary
// profile's logins) right after any call longer than IdleTimeout.
func TestReapIfIdleSparesBrowserAfterLongCall(t *testing.T) {
	if testing.Short() {
		t.Skip("requires Chrome")
	}
	s := New(Options{Headless: true, TimeoutSec: 15, IdleTimeout: 300 * time.Millisecond, PageIdleTimeout: -1})
	defer s.Close()

	reaped := make(chan struct{})
	res, err := s.withPage(context.Background(), func(*rod.Page) (*mcpgo.CallToolResult, error) {
		go func() { s.reapIfIdle(); close(reaped) }()
		time.Sleep(600 * time.Millisecond) // longer than IdleTimeout
		return mcpgo.NewToolResultText("ok"), nil
	})
	if err != nil || res.IsError {
		t.Fatalf("withPage: res=%v err=%v", res, err)
	}
	<-reaped
	s.mu.Lock()
	held := s.browser != nil
	s.mu.Unlock()
	if !held {
		t.Fatal("browser reaped right after a call that outlasted IdleTimeout")
	}
}

// A tool call must not hold s.mu forever: the per-call budget has to reach
// the page context so engine waits stop.
func TestWithPageBudgetBoundsCall(t *testing.T) {
	if testing.Short() {
		t.Skip("requires Chrome")
	}
	s := New(Options{Headless: true, TimeoutSec: 15})
	defer s.Close()

	// Launch Chrome first: a cold start takes tens of seconds on a loaded CI
	// runner and is not what the budget bounds.
	s.mu.Lock()
	_, _, err := s.ensurePageLocked()
	s.mu.Unlock()
	if err != nil {
		t.Fatalf("launch: %v", err)
	}

	const budget = 300 * time.Millisecond
	var waited time.Duration
	start := time.Now()
	_, err = s.withPageBudget(context.Background(), budget, func(page *rod.Page) (*mcpgo.CallToolResult, error) {
		entered := time.Now()
		if _, ok := page.GetContext().Deadline(); !ok {
			t.Error("page context has no deadline")
		}
		select {
		case <-page.GetContext().Done():
		case <-time.After(5 * time.Second):
			t.Error("page context not cancelled by the call budget")
		}
		waited = time.Since(entered)
		return mcpgo.NewToolResultText("done"), nil
	})
	if err != nil {
		t.Fatalf("withPageBudget: %v", err)
	}
	if waited > 4*time.Second {
		t.Fatalf("the call ran %s inside a %s budget", waited, budget)
	}
	// Nothing around the callback may hold the server lock for long either.
	if elapsed := time.Since(start); elapsed > 30*time.Second {
		t.Fatalf("call took %s around a %s budget", elapsed, budget)
	}
}

// tempHome points HOME at a fresh directory for a test that launches Chrome on
// a persistent profile. t.TempDir cannot hold it: a Chrome that was just
// closed still writes to its profile for a moment, and the cleanup of
// t.TempDir fails the test when it finds the directory changing under it.
func tempHome(t *testing.T) {
	t.Helper()
	home, err := os.MkdirTemp("", "ghostchrome-home-")
	if err != nil {
		t.Fatalf("temp home: %v", err)
	}
	t.Setenv("HOME", home)
	t.Cleanup(func() {
		deadline := time.Now().Add(15 * time.Second)
		for {
			err := os.RemoveAll(home)
			if err == nil {
				return
			}
			if time.Now().After(deadline) {
				t.Logf("temp home %s not removed: %v", home, err)
				return
			}
			time.Sleep(200 * time.Millisecond)
		}
	})
}

// Reaper rules of a shared persistent profile, without Chrome: a guest gives
// its tab back and drops its lease, and the owner keeps Chrome for as long as
// a guest is at work in it.
func TestReapIfIdleSharedProfile(t *testing.T) {
	idleOpts := Options{Headless: true, IdleTimeout: time.Second, PageIdleTimeout: time.Second}
	longAgo := time.Now().Add(-time.Hour)

	t.Run("guest closes its tab and drops its lease", func(t *testing.T) {
		dir := t.TempDir()
		release, err := engine.RegisterProfileTenant(dir)
		if err != nil {
			t.Fatalf("register: %v", err)
		}
		s := New(idleOpts)
		s.browser, s.profileDir, s.tenantRelease, s.lastActivity = &engine.Browser{}, dir, release, longAgo
		s.reapIfIdle()
		if s.browser != nil || s.tenantRelease != nil {
			t.Fatalf("guest kept its tab: browser=%v lease=%v", s.browser != nil, s.tenantRelease != nil)
		}
		if n := engine.ProfileTenants(dir); n != 0 {
			t.Fatalf("leases after the guest left = %d, want 0", n)
		}
	})

	t.Run("guest keeps its tab while active", func(t *testing.T) {
		dir := t.TempDir()
		release, err := engine.RegisterProfileTenant(dir)
		if err != nil {
			t.Fatalf("register: %v", err)
		}
		defer release()
		s := New(idleOpts)
		s.browser, s.profileDir, s.tenantRelease, s.lastActivity = &engine.Browser{}, dir, release, time.Now()
		s.reapIfIdle()
		if s.browser == nil || engine.ProfileTenants(dir) != 1 {
			t.Fatal("an active guest lost its tab or its lease")
		}
	})

	t.Run("owner keeps Chrome while a guest is attached", func(t *testing.T) {
		dir := t.TempDir()
		release, err := engine.RegisterProfileTenant(dir)
		if err != nil {
			t.Fatalf("register: %v", err)
		}
		s := New(idleOpts)
		s.browser, s.profileDir, s.lastActivity = &engine.Browser{}, dir, longAgo
		s.reapIfIdle()
		if s.browser == nil {
			t.Fatal("owner released Chrome under a guest")
		}
		if s.pagesBlanked {
			t.Fatal("owner ran the page cleanup, which closes the guest's tab")
		}

		// The guest leaves: the next tick releases Chrome as usual.
		release()
		s.reapIfIdle()
		if s.browser != nil {
			t.Fatal("owner kept Chrome after the last guest left")
		}
	})

	t.Run("headed guest keeps its window", func(t *testing.T) {
		dir := t.TempDir()
		release, err := engine.RegisterProfileTenant(dir)
		if err != nil {
			t.Fatalf("register: %v", err)
		}
		defer release()
		s := New(Options{Headless: false, IdleTimeout: time.Second, PageIdleTimeout: time.Second})
		s.browser, s.profileDir, s.tenantRelease, s.lastActivity = &engine.Browser{}, dir, release, longAgo
		s.reapIfIdle()
		if s.browser == nil {
			t.Fatal("a visible window was closed under the user")
		}
	})
}

// Two MCP servers on one persistent profile share one Chrome: the second works
// in a tab of its own with the same cookies, neither takes the other's tab
// away, and a guest takes the profile over when its owner goes away.
func TestPersistentProfileIsSharedBetweenServers(t *testing.T) {
	if testing.Short() {
		t.Skip("requires Chrome")
	}
	tempHome(t)
	opts := Options{Headless: true, TimeoutSec: 15, UserProfile: "shared", IdleTimeout: time.Second, PageIdleTimeout: -1}
	ensure := func(s *Server) (*engine.Browser, *rod.Page, error) {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.ensurePageLocked()
	}
	idle := func(s *Server) {
		s.mu.Lock()
		s.lastActivity = time.Now().Add(-time.Minute)
		s.mu.Unlock()
		s.reapIfIdle()
	}
	held := func(s *Server) *engine.Browser {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.browser
	}

	owner := New(opts)
	defer owner.Close()
	ownerBrowser, ownerPage, err := ensure(owner)
	if err != nil {
		t.Fatalf("owner launch: %v", err)
	}
	dir, err := engine.ResolveProfileDir("shared")
	if err != nil {
		t.Fatalf("profile dir: %v", err)
	}

	guest := New(opts)
	defer guest.Close()
	_, guestPage, err := ensure(guest)
	if err != nil {
		t.Fatalf("second server on the same profile: %v", err)
	}
	if !guest.Diagnostics().ProfileGuest || owner.Diagnostics().ProfileGuest {
		t.Fatalf("roles: guest=%v owner=%v, want the second server as the only guest", guest.Diagnostics().ProfileGuest, owner.Diagnostics().ProfileGuest)
	}
	if guestPage.TargetID == ownerPage.TargetID {
		t.Fatal("the guest drives the owner's tab instead of one of its own")
	}
	if n := engine.ProfileTenants(dir); n != 1 {
		t.Fatalf("leases = %d, want 1", n)
	}

	// One profile: a login made in one session is a login in the other.
	const site = "http://shared-profile.test/"
	if err := ownerPage.SetCookies([]*proto.NetworkCookieParam{{Name: "session", Value: "kept", URL: site}}); err != nil {
		t.Fatalf("set cookie in the owner: %v", err)
	}
	cookies, err := guestPage.Cookies([]string{site})
	if err != nil || len(cookies) != 1 || cookies[0].Value != "kept" {
		t.Fatalf("guest cookies = %v, %v; want the cookie the owner set", cookies, err)
	}

	// An idle owner must not release Chrome under a guest.
	idle(owner)
	if held(owner) != ownerBrowser {
		t.Fatal("owner released Chrome while a guest was attached")
	}
	if _, err := guestPage.Timeout(5 * time.Second).Info(); err != nil {
		t.Fatalf("guest tab after the owner's idle tick: %v", err)
	}

	// An idle guest gives back its own tab only.
	idle(guest)
	if held(guest) != nil || engine.ProfileTenants(dir) != 0 {
		t.Fatalf("idle guest: browser held=%v leases=%d, want released and 0", held(guest) != nil, engine.ProfileTenants(dir))
	}
	if !ownerBrowser.Alive(2 * time.Second) {
		t.Fatal("the guest's idle cleanup closed the owner's Chrome")
	}
	if _, err := ownerPage.Timeout(5 * time.Second).Info(); err != nil {
		t.Fatalf("owner tab after the guest left: %v", err)
	}

	// Back to work: the guest joins the same Chrome again.
	if _, _, err := ensure(guest); err != nil {
		t.Fatalf("guest rejoin: %v", err)
	}
	if !guest.Diagnostics().ProfileGuest {
		t.Fatal("guest rejoin: launched its own Chrome instead of joining")
	}

	// The owner goes away and takes Chrome with it: the guest's next call
	// relaunches on the profile and owns it, logins included.
	owner.Close()
	_, relaunched, err := ensure(guest)
	if err != nil {
		t.Fatalf("guest after the owner left: %v", err)
	}
	if guest.Diagnostics().ProfileGuest || engine.ProfileTenants(dir) != 0 {
		t.Fatalf("after the owner left: guest=%v leases=%d, want an owner and 0", guest.Diagnostics().ProfileGuest, engine.ProfileTenants(dir))
	}
	if _, err := relaunched.Timeout(5 * time.Second).Info(); err != nil {
		t.Fatalf("relaunched page: %v", err)
	}
}

// A visible Chrome is a live user session: the reaper never blanks its pages
// nor quits it while a tab shows something. It used to never quit it at all,
// so the empty window an agent left behind stayed on screen for days. Once
// idle with nothing but blank tabs, it now quits.
func TestReapIfIdleHeadedQuitsOnlyAnEmptyWindow(t *testing.T) {
	if testing.Short() {
		t.Skip("requires Chrome")
	}
	s := New(Options{Headless: true, TimeoutSec: 15, IdleTimeout: time.Second, PageIdleTimeout: time.Second})
	defer s.Close()
	s.mu.Lock()
	_, page, err := s.ensurePageLocked()
	// Launched headless so the test runs without a display; the reaper only
	// reads the option, and from here on treats this Chrome as a visible one.
	s.opts.Headless = false
	s.mu.Unlock()
	if err != nil {
		t.Fatalf("launch: %v", err)
	}
	idle := func() bool {
		s.mu.Lock()
		s.lastActivity = time.Now().Add(-time.Hour)
		s.mu.Unlock()
		s.reapIfIdle()
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.browser != nil
	}

	if err := page.Navigate("data:text/html,<title>in use</title>in use"); err != nil {
		t.Fatalf("navigate: %v", err)
	}
	// The target list (what the reaper reads) follows a raw navigation with a
	// short delay: wait for the page before looking at it.
	if err := page.Timeout(5 * time.Second).WaitLoad(); err != nil {
		t.Fatalf("wait load: %v", err)
	}
	if !idle() {
		t.Fatal("a visible Chrome showing a page was quit")
	}
	if title, err := page.Timeout(5 * time.Second).Eval("() => document.title"); err != nil || title.Value.Str() != "in use" {
		t.Fatalf("the page of a visible Chrome was touched: title=%v err=%v", title, err)
	}

	if err := page.Navigate("about:blank"); err != nil {
		t.Fatalf("navigate to blank: %v", err)
	}
	if idle() {
		t.Fatal("an idle visible Chrome with only a blank tab was left open")
	}

	// The next call relaunches it (headless again: a runner has no display).
	s.mu.Lock()
	s.opts.Headless = true
	_, _, err = s.ensurePageLocked()
	relaunched := s.browser != nil
	s.mu.Unlock()
	if err != nil || !relaunched {
		t.Fatalf("relaunch after the quit: err=%v held=%v", err, relaunched)
	}
}

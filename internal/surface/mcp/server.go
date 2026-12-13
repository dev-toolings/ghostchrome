// Package mcp exposes ghostchrome as a Model Context Protocol server so
// that LLM agents (Claude Code, Codex, Cursor, ...) can drive the browser
// via stdio JSON-RPC instead of forking the CLI per call.
//
// The server holds a single long-lived *engine.Browser + *rod.Page across
// tool calls so refs (@1, @2) extracted by one tool stay valid for the
// next click/type.
package mcp

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/dev-toolings/ghostchrome/internal/core/antibot"
	"github.com/dev-toolings/ghostchrome/internal/core/engine"
	"github.com/dev-toolings/ghostchrome/internal/core/pagesetup"
	"github.com/dev-toolings/ghostchrome/internal/core/policy"
	"github.com/dev-toolings/ghostchrome/internal/runtime"
	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/proto"
	mcpgo "github.com/mark3labs/mcp-go/mcp"
	mcpsrv "github.com/mark3labs/mcp-go/server"
)

// Options configure the shared browser the MCP server attaches to. Mirrors
// the global flags exposed by the ghostchrome CLI.
type Options struct {
	Connect        string // ws:// URL or "auto" to discover, empty = auto-launch
	Headless       bool
	Invisible      bool
	UserProfile    string
	Stealth        bool
	DismissCookies bool
	Proxy          string
	TimeoutSec     int
	// BlockTrackers enables the curated anti-bot script blocker
	// (engine.AntiBotPatterns). Auto-enabled when Stealth is true unless
	// GHOSTCHROME_MCP_NO_BLOCKER=1 is set.
	BlockTrackers bool
	// IdleTimeout, when > 0, releases the held Chrome after this long with no
	// tool activity. Unlike the serve daemon (which exits), the MCP server
	// stays up and relaunches Chrome on the next tool call — bounding the RAM a
	// forgotten-but-still-open session holds. The zero value disables reaping;
	// cmd/mcp.go supplies a 5m default (GHOSTCHROME_IDLE_TIMEOUT overrides,
	// =0 disables).
	IdleTimeout time.Duration
	// PageIdleTimeout, when > 0, is the earlier cleanup stage: after this long
	// without tool activity the pages of a Chrome the server owns go back to
	// about:blank (Chrome stays warm), and in a foreign Chrome the tab the
	// server opened is closed. Zero means GHOSTCHROME_PAGE_IDLE_TIMEOUT (5m by
	// default); a negative value disables the stage.
	PageIdleTimeout time.Duration
	// Policy restricts which domains can be navigated to, and which actions
	// (eval, upload, clipboard) are allowed. Nil means no restrictions.
	Policy *policy.Policy
	// SessionName, when set, refreshes the named-session lease on every tool
	// call so serve idle reaping will not kill an attached MCP loop.
	SessionName string
}

// Server holds the shared browser and exposes tool handlers backed by the
// engine package. Methods are concurrency-safe via mu.
type Server struct {
	opts Options

	mu      sync.Mutex
	browser *engine.Browser
	page    *rod.Page
	rt      *engine.Runtime
	// ops is the shared op layer (internal/runtime), bound to the held
	// browser before every tool call. It owns ref resolution, recovery and
	// mutation diffing; this package owns the Chrome lifecycle and the
	// JSON-RPC framing. Never Shutdown() it: the binding marks it external.
	ops          *runtime.Session
	observer     *engine.Observer         // long-lived; feeds error/network info into snapshot
	observerFn   context.CancelFunc       // cancel attached to the observer's context
	blocker      *engine.InterceptSession // non-nil when anti-bot blocker is active
	dialogPolicy *engine.DialogAutoPolicy
	// emulation is the device profile installed by the `emulate` tool. CDP
	// emulation overrides die with the target, so it is replayed on every
	// page bind (crash relaunch, target recovery, tab switch) — otherwise a
	// phone-shell test silently snaps back to 1920x1080 mid-flow.
	emulation engine.EmulationState
	// profileDir is the persistent profile this server last resolved, empty for
	// a throwaway profile or an explicit Connect.
	profileDir string
	// tenantRelease is set while the server works as a guest in the Chrome
	// another server launched on profileDir: it drops the lease that tells that
	// owner a guest is present. Nil when this server owns its Chrome.
	tenantRelease func()
	// quitAfterCall is set by a tool call that left no tab showing a page in
	// a Chrome this server launched: the browser is released once the call has
	// finished using it (withPageBudget).
	quitAfterCall  bool
	lastActivity   time.Time // updated on every ensurePageLocked; drives the idle reaper
	pagesBlanked   bool      // the page-idle stage ran since the last tool call
	lastRecovery   string    // last target/browser recovery reason for diagnostics
	lastRecoveryAt time.Time
	recoveryCount  uint64
	// stealthTarget is the last target that received the stealth scripts here.
	// They stay installed, so returning to it must not stack a second copy.
	stealthTarget proto.TargetTargetID
	closed        bool           // terminal state set only by Server.Close
	done          chan struct{}  // stops background reapers after terminal close
	closeDone     chan struct{}  // closes after terminal teardown and prewarm drain
	prewarmWG     sync.WaitGroup // drains any prewarm admitted before terminal close
}

// New returns a Server that lazy-initializes the browser on the first tool
// call. Build registers all tools on a fresh MCP server and returns it.
func New(opts Options) *Server {
	if opts.TimeoutSec <= 0 {
		opts.TimeoutSec = 30
	}
	if opts.Policy != nil {
		engine.ActivePolicy = opts.Policy
	}
	if opts.PageIdleTimeout == 0 {
		opts.PageIdleTimeout = engine.PageIdleTimeout()
	}
	return &Server{opts: opts, done: make(chan struct{}), closeDone: make(chan struct{})}
}

var errServerClosed = errors.New("mcp server is closed")

// LifecycleDiagnostics describes the held MCP runtime without probing Chrome.
// It is intentionally a snapshot: callers can safely render it while a tool
// call is not in progress, and Connect is only the configured transport
// endpoint (never a browser cookie or page payload).
type LifecycleDiagnostics struct {
	Connect     string `json:"connect,omitempty"`
	BrowserHeld bool   `json:"browser_held"`
	// ProfileGuest is true while the server works in a tab of the Chrome
	// another server launched on the same persistent profile.
	ProfileGuest   bool      `json:"profile_guest,omitempty"`
	PageHeld       bool      `json:"page_held"`
	TargetID       string    `json:"target_id,omitempty"`
	LastRecovery   string    `json:"last_recovery,omitempty"`
	LastRecoveryAt time.Time `json:"last_recovery_at,omitempty"`
	RecoveryCount  uint64    `json:"recovery_count,omitempty"`
}

// Diagnostics returns the last known MCP lifecycle state. It performs no CDP
// call, so it remains safe for health reporting while Chrome is unreachable.
func (s *Server) Diagnostics() LifecycleDiagnostics {
	s.mu.Lock()
	defer s.mu.Unlock()
	d := LifecycleDiagnostics{
		Connect:        s.opts.Connect,
		BrowserHeld:    s.browser != nil,
		ProfileGuest:   s.tenantRelease != nil,
		PageHeld:       s.page != nil,
		LastRecovery:   s.lastRecovery,
		LastRecoveryAt: s.lastRecoveryAt,
		RecoveryCount:  s.recoveryCount,
	}
	if s.page != nil {
		d.TargetID = string(s.page.TargetID)
	}
	return d
}

func (s *Server) recordRecoveryLocked(reason string) {
	s.lastRecovery = reason
	s.lastRecoveryAt = time.Now()
	s.recoveryCount++
}

// PrewarmFromEnv reports whether an MCP entry point should launch Chrome at
// startup. Prewarm is opt-in: every agent session that loads the MCP server
// would otherwise hold an unused Chrome until the idle reaper releases it.
// GHOSTCHROME_MCP_PREWARM (a boolean) wins; GHOSTCHROME_MCP_LAZY=0 is kept as
// the legacy way to request a prewarm.
func PrewarmFromEnv() bool {
	if v := strings.TrimSpace(os.Getenv("GHOSTCHROME_MCP_PREWARM")); v != "" {
		on, err := strconv.ParseBool(v)
		return err == nil && on
	}
	return strings.TrimSpace(os.Getenv("GHOSTCHROME_MCP_LAZY")) == "0"
}

// PrewarmAsync spawns Chrome in the background so the first user-facing tool
// call doesn't pay the ~1.3s cold-start. Safe to call from main(): if the
// browser is already up it's a no-op; if init fails, the next withPage()
// will surface the error normally.
func (s *Server) PrewarmAsync() {
	s.mu.Lock()
	if s.closed {
		done := s.closeDone
		s.mu.Unlock()
		<-done
		return
	}
	s.prewarmWG.Add(1)
	s.mu.Unlock()
	go func() {
		defer s.prewarmWG.Done()
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.closed {
			return
		}
		_, _, _ = s.ensurePageLocked()
	}()
}

// StartIdleReaper launches a background loop that releases the held browser
// after opts.IdleTimeout of no tool activity. The MCP server itself stays
// alive: the next tool call relaunches Chrome via ensurePageLocked (the same
// path as crash-recovery), so a forgotten-but-open session stops squatting
// ~600MB of idle Chrome. No-op when IdleTimeout <= 0. The goroutine lives for
// the process lifetime; once the browser is released, ticks are near-free
// (browser == nil short-circuits) until the next call relaunches it.
func (s *Server) StartIdleReaper() {
	window := s.opts.IdleTimeout
	if p := s.opts.PageIdleTimeout; p > 0 && (window <= 0 || p < window) {
		window = p
	}
	if window <= 0 {
		return
	}
	go func() {
		// Poll at a quarter of the shortest stage, clamped to [5s, 1m], so a
		// stage fires within ~timeout+interval without a hot spin loop.
		interval := window / 4
		if interval < 5*time.Second {
			interval = 5 * time.Second
		}
		if interval > time.Minute {
			interval = time.Minute
		}
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-t.C:
				s.reapIfIdle()
			case <-s.done:
				return
			}
		}
	}()
}

// reapIfIdle releases the held browser when IdleTimeout has elapsed with no
// tool activity. Split out of the ticker loop so it can be unit-tested without
// waiting on the (>=5s) poll interval. No-op when idle reaping is disabled, no
// browser is held, or activity is recent.
func (s *Server) reapIfIdle() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.browser == nil || s.lastActivity.IsZero() {
		return
	}
	idle := time.Since(s.lastActivity)
	pageIdle := s.opts.PageIdleTimeout > 0 && idle >= s.opts.PageIdleTimeout
	releaseDue := s.opts.IdleTimeout > 0 && idle >= s.opts.IdleTimeout
	blankDue := pageIdle && !s.pagesBlanked
	switch {
	case s.foreignChrome():
		// The user's browser is never closed, but the tab this server opened
		// in it is (attach-fresh): leave nothing behind once the agent stops.
		if pageIdle {
			fmt.Fprintf(os.Stderr, "[ghostchrome mcp] idle for %s: closing its tab in the attached Chrome\n", s.opts.PageIdleTimeout)
			s.closeLocked()
		}
	case s.opts.Connect != "":
		// A named ghostchrome session: its serve daemon cleans its pages.
		return
	case !s.opts.Headless:
		// A headed Chrome is a live user session: its pages are never blanked,
		// and a guest keeps its tab. What is not kept is a window nobody uses.
		// Once the server that launched it has been idle for IdleTimeout and
		// no tab shows a page any more, Chrome quits (and relaunches on the
		// next call) instead of sitting empty on the user's screen for as long
		// as the agent session lives.
		if releaseDue && s.nothingLeftOpenLocked() {
			fmt.Fprintf(os.Stderr, "[ghostchrome mcp] idle for %s with no page open: quitting chrome (relaunches on next call)\n", s.opts.IdleTimeout)
			s.closeLocked()
		}
		return
	case s.tenantRelease != nil:
		// A guest in the Chrome another server owns holds one tab there: it
		// gives that tab back and never touches the rest of the browser.
		if pageIdle || releaseDue {
			fmt.Fprintln(os.Stderr, "[ghostchrome mcp] idle: closing its tab in the shared-profile Chrome")
			s.closeLocked()
		}
	case !releaseDue && !blankDue:
		return
	case engine.ProfileTenants(s.profileDir) > 0:
		// Other servers work in tabs of this Chrome. Both stages below would
		// take those tabs away from them, so they wait until the guests leave.
		return
	case releaseDue:
		fmt.Fprintf(os.Stderr, "[ghostchrome mcp] idle for %s — releasing chrome (relaunches on next call)\n", s.opts.IdleTimeout)
		s.closeLocked()
	case blankDue:
		if err := s.browser.BlankPages(s.page); err != nil {
			fmt.Fprintf(os.Stderr, "[ghostchrome mcp] page cleanup failed: %v\n", err)
		}
		s.pagesBlanked = true
		// The old document is gone: refs from its snapshot must not resolve.
		if s.ops != nil {
			s.ops.SetRefs(nil)
		}
	}
}

// nothingLeftOpenLocked reports whether this server holds a Chrome it launched
// in which nothing is left to look at: no guest works in it and no tab shows a
// page (none at all, or only blank ones). False whenever that cannot be
// established. Caller MUST hold s.mu.
func (s *Server) nothingLeftOpenLocked() bool {
	if s.closed || s.browser == nil || s.opts.Connect != "" || s.tenantRelease != nil {
		return false
	}
	if engine.ProfileTenants(s.profileDir) > 0 {
		return false
	}
	blank, err := s.browser.OnlyBlankTabs()
	return err == nil && blank
}

// foreignChrome reports whether the server drives a Chrome it does not own:
// an explicit --connect endpoint that is not a named ghostchrome session.
func (s *Server) foreignChrome() bool {
	return s.opts.Connect != "" && s.opts.SessionName == ""
}

// ExtraToolRegistrars lets optional, build-tagged recipes (compiled with
// `-tags recipes`) attach extra MCP tools without touching the core tool set.
// A recipe appends to it from an init(); Build() applies them after the core
// tools. Empty in the default binary — zero token cost when no recipe is on.
var ExtraToolRegistrars []func(srv *mcpsrv.MCPServer)

// Build returns an MCP server with every ghostchrome tool registered.
// Caller is expected to call mcpsrv.ServeStdio on it.
func (s *Server) Build(name, version string) *mcpsrv.MCPServer {
	srv := mcpsrv.NewMCPServer(name, version,
		mcpsrv.WithToolCapabilities(true),
		mcpsrv.WithToolHandlerMiddleware(s.traceMiddleware()),
	)
	registerTools(srv, s)
	for _, reg := range ExtraToolRegistrars {
		reg(srv)
	}
	return srv
}

// Close releases the underlying browser. Safe to call multiple times.
func (s *Server) Close() {
	s.mu.Lock()
	if s.closed {
		done := s.closeDone
		s.mu.Unlock()
		<-done
		return
	}
	s.closed = true
	close(s.done)
	s.closeLocked()
	s.mu.Unlock()
	s.prewarmWG.Wait()
	close(s.closeDone)
}

// closeLocked tears down the browser and every piece of per-browser state
// (observer, blocker, snapshot). Caller MUST hold s.mu.
func (s *Server) closeLocked() {
	if s.rt != nil {
		if hub := s.rt.EventHub(); hub != nil {
			hub.Stop()
		}
	} else if s.observer != nil {
		_ = s.observer.Stop()
	}
	s.observer = nil
	if s.observerFn != nil {
		s.observerFn()
		s.observerFn = nil
	}
	if s.blocker != nil {
		_ = s.blocker.Stop()
		s.blocker = nil
	}
	if s.browser != nil {
		s.browser.Close()
		s.browser = nil
		s.page = nil
		s.rt = nil
		// Relaunch invalidates refs (@1, @2) from earlier snapshots: drop the
		// ref table so ref-based tools tell the agent to re-snapshot instead
		// of clicking into the void.
		if s.ops != nil {
			s.ops.SetRefs(nil)
		}
	}
	s.releaseTenantLocked()
}

// alivenessProbeTimeout bounds the per-call liveness ping on the held
// browser. Deliberately much shorter than the 30s CDP default: on a live
// Chrome the ping is ~1ms, on a dead one it fails instantly.
const alivenessProbeTimeout = 2 * time.Second

// ensurePage opens the browser+page on first call. Subsequent calls reuse
// the held instances after a cheap liveness probe: if Chrome died under us
// (crash, OOM kill, ...) the stale handles are torn down and a fresh
// browser is launched instead of failing every call forever. Caller MUST
// hold s.mu (or be inside a tool handler that does so via withPage).
func (s *Server) ensurePageLocked() (*engine.Browser, *rod.Page, error) {
	if s.closed {
		return nil, nil, errServerClosed
	}
	// Refresh the idle clock on every call (cached-page reuse, cold launch, and
	// crash-relaunch alike) so the reaper only fires after real inactivity.
	s.lastActivity = time.Now()
	s.pagesBlanked = false
	defer func() { s.lastActivity = time.Now() }()
	if s.opts.SessionName != "" {
		engine.TouchSessionLease(s.opts.SessionName)
	}
	if s.page != nil && s.browser != nil {
		relaunchReason := "chrome is unresponsive"
		if browserAlive := s.browser.Alive(alivenessProbeTimeout); browserAlive {
			// Browser.getVersion only proves that Chrome is reachable. A closed
			// target leaves the browser alive while the cached rod.Page becomes
			// unusable, which used to make every subsequent MCP call reuse the
			// dead target forever. Probe the target itself before returning it.
			if info, err := s.page.Timeout(alivenessProbeTimeout).Info(); err == nil && info != nil {
				return s.browser, s.page, nil
			} else {
				targetID := string(s.page.TargetID)
				reason := fmt.Sprintf("page target %s unavailable", targetID)
				if err != nil {
					reason = fmt.Sprintf("%s: %v", reason, err)
				}
				s.recordRecoveryLocked(reason)
				fmt.Fprintf(os.Stderr, "[ghostchrome mcp] %s — recovering page on the existing browser\n", reason)
				if page, recoverErr := s.recoverPageLocked(s.browser, s.page); recoverErr == nil {
					return s.browser, page, nil
				} else {
					s.recordRecoveryLocked(fmt.Sprintf("%s; same-browser recovery failed: %v", reason, recoverErr))
					relaunchReason = fmt.Sprintf("%s; relaunching browser", reason)
					fmt.Fprintf(os.Stderr, "[ghostchrome mcp] same-browser page recovery failed: %v\n", recoverErr)
				}
				// The target is gone and no replacement page could be resolved.
				// Fall through to the existing full browser reconnect path.
			}
		} else {
			s.recordRecoveryLocked("browser is unresponsive")
		}
		// Relaunch invalidates refs (@1, @2) from earlier snapshots;
		// closeLocked drops the snapshot so ref-based tools tell the agent
		// to re-snapshot instead of clicking into the void.
		fmt.Fprintf(os.Stderr, "[ghostchrome mcp] %s — relaunching a fresh browser\n", relaunchReason)
		s.closeLocked()
		b, page, err := s.launchPageLocked()
		if err != nil {
			return nil, nil, fmt.Errorf("chrome process died and could not be relaunched: %w", err)
		}
		return b, page, nil
	}
	if s.browser != nil && s.page == nil && s.browser.Alive(alivenessProbeTimeout) {
		page, err := s.browser.Page()
		if err != nil {
			return nil, nil, err
		}
		s.page = page
		return s.browser, page, nil
	}
	return s.launchPageLocked()
}

// recoverPageLocked replaces only the page/target binding. Browser ownership,
// CDP connection, cookies, and the profile remain untouched. Caller falls
// back to a full reconnect when this returns an error and MUST hold s.mu.
func (s *Server) recoverPageLocked(b *engine.Browser, previous *rod.Page) (*rod.Page, error) {
	page, err := b.ReacquirePage(previous)
	if err != nil {
		return nil, err
	}
	if info, err := page.Timeout(alivenessProbeTimeout).Info(); err != nil || info == nil {
		if err == nil {
			err = errors.New("reacquired target returned no metadata")
		}
		return nil, err
	}
	s.bindPageLocked(b, page)
	return page, nil
}

// bindPageLocked attaches the per-page MCP helpers after a target switch.
// Browser-level state (anti-bot blocker and runtime) is deliberately reused.
// Caller MUST hold s.mu.
func (s *Server) bindPageLocked(b *engine.Browser, page *rod.Page) {
	s.page = page
	s.opsSession().SetRefs(b.Snapshot(page))
	if s.opts.Stealth && page.TargetID != s.stealthTarget {
		_ = engine.ApplyStealth(page)
		s.stealthTarget = page.TargetID
	}
	if s.dialogPolicy == nil {
		s.dialogPolicy = &engine.DialogAutoPolicy{Accept: true}
	}
	engine.StartDialogAutoHandler(page, s.dialogPolicy)
	if s.rt == nil {
		s.rt = engine.NewRuntime(b)
	}
	if !s.opts.Stealth {
		if hub := s.rt.AttachEvents(page); hub != nil {
			s.observer = hub.Observer()
		}
	}
	s.replayEmulationLocked(page)
	pagesetup.PrewarmDomains(page)
}

// replayEmulationLocked re-installs the device profile requested through the
// `emulate` tool on a freshly bound page. Caller MUST hold s.mu.
func (s *Server) replayEmulationLocked(page *rod.Page) {
	if page == nil || s.emulation.Empty() {
		return
	}
	if err := engine.ApplyEmulationProfile(page, s.emulation); err != nil {
		fmt.Fprintf(os.Stderr, "[ghostchrome mcp] emulation not restored: %v\n", err)
		return
	}
	fmt.Fprintf(os.Stderr, "[ghostchrome mcp] emulation restored: %s\n", s.emulation.Summary())
}

// launchPageLocked launches (or connects to) Chrome and initializes all
// per-browser state. Caller MUST hold s.mu.
func (s *Server) launchPageLocked() (*engine.Browser, *rod.Page, error) {
	bopts := engine.BrowserOpts{
		ConnectURL: s.opts.Connect,
		Headless:   s.opts.Headless,
		Invisible:  s.opts.Invisible,
		TimeoutSec: s.opts.TimeoutSec,
		Proxy:      s.opts.Proxy,
	}
	if s.opts.Connect == "auto" {
		ws, err := engine.DiscoverCDP(nil, 800*time.Millisecond)
		if err != nil {
			return nil, nil, fmt.Errorf("connect=auto: %w (start Chrome with --remote-debugging-port=9222)", err)
		}
		bopts.ConnectURL = ws
		bopts.AttachFresh = true
	}
	if s.foreignChrome() {
		// Work in a tab this server creates and closes, never in one of the
		// user's tabs.
		bopts.AttachFresh = true
	}
	if s.opts.UserProfile != "" && s.opts.Connect == "" {
		dir, err := engine.ResolveProfileDir(s.opts.UserProfile)
		if err != nil {
			return nil, nil, fmt.Errorf("user-profile: %w", err)
		}
		s.profileDir = dir
		bopts.UserDataDir = dir
	}

	b, err := s.openBrowserLocked(bopts)
	if err != nil {
		return nil, nil, err
	}
	page, err := b.Page()
	if err != nil {
		b.Close()
		s.releaseTenantLocked()
		return nil, nil, fmt.Errorf("page: %w", err)
	}
	if s.opts.Stealth {
		_ = engine.ApplyStealth(page)
		s.stealthTarget = page.TargetID
	}

	// Anti-bot script blocker. Default-on when Stealth is set, opt-out via
	// GHOSTCHROME_MCP_NO_BLOCKER=1. Blocking heavy fingerprinting JS up
	// front is what prevents the autoscout24-style 30s eval freezes:
	// DataDome's main-thread bursts can't run if the script never loads.
	wantBlocker := s.opts.BlockTrackers || (s.opts.Stealth && os.Getenv("GHOSTCHROME_MCP_NO_BLOCKER") != "1")
	if wantBlocker {
		if sess, err := antibot.StartAntiBotBlocker(b.RodBrowser()); err == nil {
			s.blocker = sess
		} else {
			fmt.Fprintf(os.Stderr, "[ghostchrome mcp] anti-bot blocker disabled: %v\n", err)
		}
	}

	// Long-lived Observer so the `errors` tool can return events accumulated
	// since the session started, not only those captured during the call.
	// Skipped in stealth mode: it subscribes to Runtime.consoleAPICalled /
	// Runtime.exceptionThrown, which makes rod auto-enable the Runtime CDP
	// domain on every session — a persistent, detectable signal in stealth
	// mode. The `errors` tool degrades to empty instead of leaking it.
	if s.opts.Stealth {
		fmt.Fprintln(os.Stderr, "[ghostchrome mcp] observer disabled in stealth (avoids Runtime.enable); errors tool will return empty")
	} else {
		if s.rt == nil {
			s.rt = engine.NewRuntime(b)
		}
		if hub := s.rt.AttachEvents(page); hub != nil {
			s.observer = hub.Observer()
		}
	}

	// Pre-enable CDP domains the first extract/snapshot will need. Each is
	// idempotent on the page; doing them now means the first user-facing
	// tool call doesn't pay one round-trip per domain (~5-20ms saved).
	pagesetup.PrewarmDomains(page)

	s.browser = b
	s.page = page
	if s.dialogPolicy == nil {
		s.dialogPolicy = &engine.DialogAutoPolicy{Accept: true}
	}
	engine.StartDialogAutoHandler(page, s.dialogPolicy)
	if s.rt == nil {
		s.rt = engine.NewRuntime(b)
	}
	// A relaunch after a Chrome crash gets a virgin target: without this the
	// agent keeps testing a phone shell on a 1920x1080 desktop viewport.
	s.replayEmulationLocked(page)
	return b, page, nil
}

// profileJoinWait bounds how long a server waits for the Chrome that holds its
// profile to expose its endpoint: that Chrome may have taken the lock an
// instant ago and not written DevToolsActivePort yet.
const profileJoinWait = 5 * time.Second

// openBrowserLocked launches Chrome, or joins the one that already holds the
// persistent profile. Two Chromes cannot open one user-data-dir, so the first
// server launches and owns the process and every later one works in a tab of
// its own there, with the same cookies and logins. Caller MUST hold s.mu.
func (s *Server) openBrowserLocked(bopts engine.BrowserOpts) (*engine.Browser, error) {
	dir := bopts.UserDataDir
	if dir == "" {
		b, err := engine.NewBrowserWith(bopts)
		if err != nil {
			return nil, fmt.Errorf("browser: %w", err)
		}
		return b, nil
	}
	busy := engine.CheckProfileAvailableNow(dir)
	if busy != nil && !errors.Is(busy, engine.ErrProfileOtherHost) {
		// The usual case of a second session: the holder is up and answers.
		if b, err := s.joinProfileLocked(dir, bopts, 0); err == nil {
			return b, nil
		}
		// It did not answer. It is either winding down (its lock outlives it
		// for a moment, and the profile is then free to launch on) or still
		// starting: give it the grace period before deciding.
		busy = engine.CheckProfileAvailable(dir)
	}
	switch {
	case busy == nil:
		b, err := engine.NewBrowserWith(bopts)
		if err == nil {
			return b, nil
		}
		// Another server may have taken the profile between the check and the
		// launch: the losing Chrome exits at once. Join the winner if there is
		// one, otherwise report the launch failure itself.
		if engine.CheckProfileAvailableNow(dir) != nil {
			if joined, joinErr := s.joinProfileLocked(dir, bopts, profileJoinWait); joinErr == nil {
				return joined, nil
			}
		}
		return nil, fmt.Errorf("browser: %w", err)
	case errors.Is(busy, engine.ErrProfileOtherHost):
		return nil, fmt.Errorf("user-profile %q: %w; set GHOSTCHROME_ISOLATED=true or another GHOSTCHROME_PROFILE", s.opts.UserProfile, busy)
	}
	b, err := s.joinProfileLocked(dir, bopts, profileJoinWait)
	if err != nil {
		return nil, fmt.Errorf("user-profile %q: %w, and it could not be joined: %v; close that Chrome, or set GHOSTCHROME_ISOLATED=true or another GHOSTCHROME_PROFILE", s.opts.UserProfile, busy, err)
	}
	return b, nil
}

// joinProfileLocked attaches to the Chrome that holds dir and registers this
// server as its guest; wait bounds how long its endpoint may take to appear.
// The lease is written before the connection so the owner cannot release
// Chrome in between. Caller MUST hold s.mu.
func (s *Server) joinProfileLocked(dir string, bopts engine.BrowserOpts, wait time.Duration) (*engine.Browser, error) {
	ws, err := engine.ProfileOwnerEndpoint(dir, wait)
	if err != nil {
		return nil, err
	}
	release, err := engine.RegisterProfileTenant(dir)
	if err != nil {
		return nil, fmt.Errorf("register as a guest of the profile: %w", err)
	}
	bopts.UserDataDir = ""
	bopts.ConnectURL = ws
	// A tab of its own, with the page profile a launched Chrome would get: the
	// browser belongs to ghostchrome, not to the user. A visible one gets none.
	bopts.AttachFresh = true
	bopts.ApplyProfile = s.opts.Headless || s.opts.Invisible
	bopts.VisibleOwner = !bopts.ApplyProfile
	b, err := engine.NewBrowserWith(bopts)
	if err != nil {
		release()
		return nil, err
	}
	s.tenantRelease = release
	fmt.Fprintf(os.Stderr, "[ghostchrome mcp] profile %q is open in another ghostchrome Chrome: working in a tab of its own there\n", s.opts.UserProfile)
	return b, nil
}

// releaseTenantLocked drops the guest lease, if any. Caller MUST hold s.mu.
func (s *Server) releaseTenantLocked() {
	if s.tenantRelease != nil {
		s.tenantRelease()
		s.tenantRelease = nil
	}
}

// withPage runs fn under the server lock with a guaranteed-live page.
//
// The page passed to fn is a short-lived clone bound to the MCP request
// context. That makes notifications/cancelled stop in-flight Rod waits without
// poisoning the long-lived page held by the server for the next tool call.
// Returns an MCP error result on initialization failure or cancelled context.
func (s *Server) withPage(ctx context.Context, fn func(page *rod.Page) (*mcpgo.CallToolResult, error)) (*mcpgo.CallToolResult, error) {
	return s.withPageBudget(ctx, defaultCallBudget, fn)
}

// defaultCallBudget bounds one tool call. Engine waits derive their own,
// shorter budgets from the page deadline (actionBudget, navTimeout); without a
// deadline a rod wait such as Element.WaitInteractable polls forever and, since
// the call holds s.mu, freezes every queued tool call behind it.
const defaultCallBudget = 2 * time.Minute

// withPageBudget is withPage with an explicit per-call deadline, for tools
// whose caller-supplied timeout may exceed defaultCallBudget.
func (s *Server) withPageBudget(ctx context.Context, budget time.Duration, fn func(page *rod.Page) (*mcpgo.CallToolResult, error)) (*mcpgo.CallToolResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return errResult(err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return errResult(err)
	}
	_, page, err := s.ensurePageLocked()
	if err != nil {
		return mcpgo.NewToolResultError(err.Error()), nil
	}
	// The idle clock must count from the end of the call, not its start: the
	// reaper waits on s.mu behind a long call and would otherwise release
	// Chrome (and a temporary profile's logins) the moment the call returns.
	defer func() { s.lastActivity = time.Now() }()
	if budget <= 0 {
		budget = defaultCallBudget
	}
	// Keep the long-lived page context as the parent: closing the target or its
	// browser must still interrupt this operation. The request context is wired
	// in separately so MCP notifications/cancelled interrupt it as well.
	opCtx, cancel := context.WithTimeout(page.GetContext(), budget)
	stop := context.AfterFunc(ctx, cancel)
	defer stop()
	defer cancel()
	s.bindOps(page.Context(opCtx))
	// Registered first so it runs last, after syncFromOps has read the op
	// layer: the browser a call asked to quit is released only once nothing
	// in this call uses it any more.
	defer func() {
		if s.quitAfterCall {
			s.quitAfterCall = false
			s.closeLocked()
		}
	}()
	defer s.syncFromOps(page)
	return fn(page.Context(opCtx))
}

// opsSession returns the shared op layer, constructing it on first use. It is
// deliberately not bound here: bindOps rebinds it to the live browser and page
// before every tool call. Caller MUST hold s.mu.
func (s *Server) opsSession() *runtime.Session {
	if s.ops == nil {
		s.ops = runtime.New(runtime.Config{
			// Stealth must mirror the server option: it is what keeps an op
			// that adopts a new target from attaching the event hub (and thus
			// enabling the Runtime CDP domain) on a stealth session.
			Stealth:    s.opts.Stealth,
			TimeoutSec: s.opts.TimeoutSec,
		})
	}
	return s.ops
}

// bindOps points the op layer at the live browser and the request-scoped page
// for the duration of one tool call. Caller MUST hold s.mu.
func (s *Server) bindOps(page *rod.Page) *runtime.Session {
	ops := s.opsSession()
	ops.Bind(runtime.Binding{
		Browser:      s.browser,
		Page:         page,
		Runtime:      s.rt,
		DialogPolicy: s.dialogPolicy,
	})
	return ops
}

// syncFromOps re-reads the page an op may have adopted (a click popup, a tab
// switch/new/close). internal/runtime already did the shared half of the
// adoption — SetCurrentPage, the dialog handler, the event hub — so all that
// is left here is the MCP-only half: the held page and the emulation replay,
// without which a phone-shell test silently snaps back to a desktop viewport
// on the new target. Caller MUST hold s.mu.
func (s *Server) syncFromOps(previous *rod.Page) {
	adopted := s.ops.Page()
	if adopted == nil {
		// The last tab was closed and no replacement could be bound.
		s.page = nil
		return
	}
	if previous != nil && adopted.TargetID == previous.TargetID {
		return
	}
	s.page = adopted
	s.replayEmulationLocked(adopted)
}

// refs returns the ref table held by the op layer, or nil before the first op.
// Caller MUST hold s.mu.
func (s *Server) refs() *engine.PageSnapshot {
	if s.ops == nil {
		return nil
	}
	return s.ops.Refs()
}

// errResult turns a Go error into an MCP error tool result.
func errResult(err error) (*mcpgo.CallToolResult, error) {
	return mcpgo.NewToolResultError(err.Error()), nil
}

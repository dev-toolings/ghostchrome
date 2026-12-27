package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/proto"
)

// Tab garbage collection. ghostchrome must not leave pages behind once an
// agent stops browsing:
//
//   - In a foreign Chrome it works in tabs it created itself (OwnTab or
//     AttachFresh) and closes only those.
//   - In a Chrome it owns (daemon, MCP), pages go back to about:blank after
//     PageIdleTimeout without activity, so no site keeps running JS or network
//     while the browser stays warm for the next command.

//   - A Chrome an MCP server launched does not outlive its last tab: once no
//     tab shows a page any more (OnlyBlankTabs), the server quits it instead of
//     leaving an empty window on the user's screen.

// IsBlankTabURL reports whether a tab shows nothing anybody would come back to:
// a fresh tab, or the page the idle cleanup leaves behind.
func IsBlankTabURL(tabURL string) bool {
	if tabURL == "" || tabURL == "about:blank" {
		return true
	}
	return strings.HasPrefix(tabURL, "chrome://newtab") || strings.HasPrefix(tabURL, "chrome://new-tab-page")
}

// OnlyBlankTabs reports whether no tab of the browser shows a page: it has no
// tab at all, or every tab is blank. Like ListTabs it reads the target list
// without attaching to any tab. An error means the answer is unknown: callers
// must then leave the browser alone.
func (b *Browser) OnlyBlankTabs() (bool, error) {
	return b.canReleaseTabs(true)
}

// A shared browser may contain another user's blank tab or an independent
// browser context. Either one rules out automatic cleanup of the browser.
func (b *Browser) canReleaseTabs(requireBlank bool) (bool, error) {
	if b == nil || b.browser == nil {
		return false, errors.New("no browser")
	}
	probe := b.browser.Timeout(2 * time.Second)
	defer probe.CancelTimeout()
	if b.createdTabs != nil {
		contexts, err := (proto.TargetGetBrowserContexts{}).Call(probe)
		if err != nil || len(contexts.BrowserContextIDs) != 0 {
			return false, err
		}
	}
	list, err := proto.TargetGetTargets{}.Call(probe)
	if err != nil {
		return false, err
	}
	for _, target := range list.TargetInfos {
		if target.Type != proto.TargetTargetInfoTypePage {
			continue
		}
		if requireBlank && !IsBlankTabURL(target.URL) || b.createdTabs != nil && !b.createdTabs[target.TargetID] {
			return false, nil
		}
	}
	return true, nil
}

// TrackCreatedTab records only tabs opened by this session. Switching to
// another client's tab never transfers ownership.
func (b *Browser) TrackCreatedTab(page *rod.Page) {
	if b.createdTabs != nil && page != nil {
		b.createdTabs[page.TargetID] = true
	}
}

// PruneClosedTabs drops cached refs and ownership for background tabs that
// disappeared outside MCP. Only a confirmed absence can release ownership.
func (b *Browser) PruneClosedTabs() {
	if len(b.createdTabs) == 0 {
		return
	}
	w := watcherFor(b.browser)
	if w == nil || !w.destroyed.Swap(false) {
		return
	}
	live, err := livePageTargets(b.browser)
	if err != nil {
		w.destroyed.Store(true)
		return
	}
	for id := range b.createdTabs {
		if !live[id] {
			_ = b.DeleteSnapshot(id)
		}
	}
}

func livePageTargets(browser *rod.Browser) (map[proto.TargetTargetID]bool, error) {
	tabs, err := ListTabs(browser, "")
	if err != nil {
		return nil, err
	}
	live := make(map[proto.TargetTargetID]bool, len(tabs))
	for _, tab := range tabs {
		live[proto.TargetTargetID(tab.TargetID)] = true
	}
	return live, nil
}

// RemainingPage selects a replacement after a close without attaching to
// unrelated targets or adopting the first tab of another client.
func (b *Browser) RemainingPage() (*rod.Page, error) {
	tabs, err := ListTabs(b.browser, "")
	if err != nil {
		return nil, err
	}
	for _, tab := range tabs {
		id := proto.TargetTargetID(tab.TargetID)
		if b.createdTabs == nil || b.createdTabs[id] {
			return b.browser.PageFromTarget(id)
		}
	}
	return nil, nil
}

func (b *Browser) closeCreatedTabs() {
	if len(b.createdTabs) == 0 {
		return
	}
	// The last request's context may already be cancelled. Use our own
	// connection and exact IDs, never a shifting index or the active tab.
	rb := b.browser.Timeout(5 * time.Second)
	defer rb.CancelTimeout()
	// Target.closeTarget acknowledges the request before pagehide finishes.
	// Subscribe first and keep the profile lock until Chrome destroys our
	// targets, so the next guest doesn't count a departing tab as another user.
	events := rb.Event()
	pending := make(map[proto.TargetTargetID]bool, len(b.createdTabs))
	for id := range b.createdTabs {
		if _, err := (proto.TargetCloseTarget{TargetID: id}).Call(rb); err == nil {
			pending[id] = true
		}
		_ = b.DeleteSnapshot(id)
	}
	for len(pending) > 0 {
		msg, ok := <-events
		if !ok {
			return // disconnected or the shared shutdown deadline expired
		}
		var destroyed proto.TargetTargetDestroyed
		if msg.Load(&destroyed) {
			delete(pending, destroyed.TargetID)
		}
	}
}

// DefaultPageIdleTimeout is how long an owned Chrome keeps idle pages loaded.
const DefaultPageIdleTimeout = 5 * time.Minute

// PageIdleTimeout parses GHOSTCHROME_PAGE_IDLE_TIMEOUT: empty means the 5m
// default, 0/off disables the stage, otherwise a Go duration or seconds.
func PageIdleTimeout() time.Duration {
	v := strings.TrimSpace(os.Getenv("GHOSTCHROME_PAGE_IDLE_TIMEOUT"))
	switch strings.ToLower(v) {
	case "":
		return DefaultPageIdleTimeout
	case "0", "off", "false", "no":
		return 0
	}
	if d, err := time.ParseDuration(v); err == nil && d > 0 {
		return d
	}
	var secs int
	if _, err := fmt.Sscanf(v, "%d", &secs); err == nil && secs > 0 {
		return time.Duration(secs) * time.Second
	}
	return DefaultPageIdleTimeout
}

// ownedPage returns this session's own tab in a foreign Chrome, creating it
// in a new window the first time. A remembered target is reused only if
// ghostchrome created it, so a tab id saved by an older version (one of the
// user's tabs) is never driven again.
func (b *Browser) ownedPage() (*rod.Page, error) {
	if b.state != nil && b.state.CurrentTargetID != "" && slices.Contains(b.state.OwnedTargetIDs, b.state.CurrentTargetID) {
		if p, err := b.browser.PageFromTarget(proto.TargetTargetID(b.state.CurrentTargetID)); err == nil {
			b.page = p
			b.maybeApplyProfile(p)
			return p, nil
		}
	}
	// A background tab is hidden: Chrome stops requestAnimationFrame there and
	// clicks waiting for a stable layout hang. A window of its own keeps the
	// tab visible without switching any of the user's tabs.
	p, err := b.browser.Page(proto.TargetCreateTarget{URL: "about:blank", NewWindow: true})
	if err != nil {
		return nil, err
	}
	b.page = p
	if b.state != nil {
		b.state.OwnedTargetIDs = pruneOwned(b.browser, append(b.state.OwnedTargetIDs, string(p.TargetID)))
		_ = b.setCurrentTargetID(p.TargetID)
	}
	b.maybeApplyProfile(p)
	return p, nil
}

// pruneOwned drops owned ids whose target no longer exists.
func pruneOwned(browser *rod.Browser, ids []string) []string {
	targets, err := proto.TargetGetTargets{}.Call(browser)
	if err != nil {
		return ids
	}
	live := map[string]bool{}
	for _, t := range targets.TargetInfos {
		live[string(t.TargetID)] = true
	}
	out := ids[:0]
	for _, id := range ids {
		if live[id] && !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	return out
}

// CloseOwnedTabs closes the tabs ghostchrome created in the foreign Chrome
// behind connectURL and forgets them. The user's own tabs and the browser are
// left alone. It returns how many tabs were closed.
func CloseOwnedTabs(connectURL string, timeout time.Duration) (int, error) {
	path, err := sessionStatePath(connectURL)
	if err != nil {
		return 0, err
	}
	state, err := loadSessionState(path)
	if err != nil {
		return 0, err
	}
	if len(state.OwnedTargetIDs) == 0 {
		return 0, nil
	}
	rb, disconnect, err := connectRodBrowser(connectURL, timeout, 0, nil)
	if err != nil {
		return 0, err
	}
	defer disconnect()
	closed := 0
	for _, id := range state.OwnedTargetIDs {
		if _, err := (proto.TargetCloseTarget{TargetID: proto.TargetTargetID(id)}).Call(rb); err == nil {
			closed++
		}
		delete(state.Snapshots, id)
		if state.CurrentTargetID == id {
			state.CurrentTargetID = ""
		}
	}
	state.OwnedTargetIDs = nil
	return closed, saveSessionState(path, state)
}

// BlankPages sends every page of a Chrome ghostchrome owns back to
// about:blank and closes the extra ones, keeping one empty tab. It talks to
// the DevTools HTTP endpoints only, so it opens no websocket and cannot close
// the browser. It returns how many pages it cleared (0 when all were blank).
func BlankPages(port int, timeout time.Duration) (int, error) {
	base := fmt.Sprintf("http://127.0.0.1:%d", port)
	client := &http.Client{Timeout: timeout}
	pages, err := listPageTargets(client, base)
	if err != nil {
		return 0, err
	}
	loaded := 0
	for _, p := range pages {
		if p.URL != "about:blank" {
			loaded++
		}
	}
	if loaded == 0 && len(pages) <= 1 {
		return 0, nil
	}
	// Open the replacement first: Chrome exits when its last tab closes.
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPut, base+"/json/new?"+url.QueryEscape("about:blank"), nil)
	if err != nil {
		return 0, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	var fresh cdpTarget
	err = json.NewDecoder(resp.Body).Decode(&fresh)
	resp.Body.Close()
	if err != nil || resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("open blank tab: HTTP %d %v", resp.StatusCode, err)
	}
	pending := map[string]bool{}
	for _, p := range pages {
		if p.ID != fresh.ID {
			pending[p.ID] = true
		}
	}
	total := len(pending)
	// /json/close only starts the close: a tab can stay listed for a while,
	// and a request can fail on a busy browser. Re-send it until /json/list
	// confirms every tab is gone, so the count reports closed tabs only.
	deadline := time.Now().Add(timeout)
	for {
		for id := range pending {
			if resp, err := client.Get(base + "/json/close/" + id); err == nil {
				resp.Body.Close()
			}
		}
		time.Sleep(100 * time.Millisecond)
		if current, err := listPageTargets(client, base); err == nil {
			open := map[string]bool{}
			for _, p := range current {
				open[p.ID] = true
			}
			for id := range pending {
				if !open[id] {
					delete(pending, id)
				}
			}
		}
		if len(pending) == 0 {
			return total, nil
		}
		if time.Now().After(deadline) {
			return total - len(pending), fmt.Errorf("%d page(s) still open after close", len(pending))
		}
	}
}

type cdpTarget struct {
	ID   string `json:"id"`
	Type string `json:"type"`
	URL  string `json:"url"`
}

func listPageTargets(client *http.Client, base string) ([]cdpTarget, error) {
	resp, err := client.Get(base + "/json/list")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var all []cdpTarget
	if err := json.NewDecoder(resp.Body).Decode(&all); err != nil {
		return nil, err
	}
	pages := all[:0]
	for _, t := range all {
		if t.Type == "page" {
			pages = append(pages, t)
		}
	}
	return pages, nil
}

// BlankPages is the in-process variant for a held Browser (MCP, JSONL agent):
// keep (the caller's current page, or the Browser's when nil) goes back to
// about:blank, other pages are closed, and the stored refs are dropped
// because they pointed at the old document.
func (b *Browser) BlankPages(keep *rod.Page) error {
	if b == nil || b.browser == nil {
		return nil
	}
	if b.createdTabs != nil {
		if safe, err := b.canReleaseTabs(false); err != nil || !safe {
			return err
		}
	}
	pages, err := b.browser.Pages()
	if err != nil {
		return err
	}
	if keep == nil {
		keep = b.page
	}
	if keep == nil && len(pages) > 0 {
		keep = pages[0]
	}
	for _, p := range pages {
		if keep != nil && p.TargetID == keep.TargetID {
			continue
		}
		if b.createdTabs != nil && !b.createdTabs[p.TargetID] {
			continue
		}
		if err := p.Close(); err == nil {
			forgetPageEventState(p)
			_ = b.DeleteSnapshot(p.TargetID)
		}
	}
	if keep == nil || (b.createdTabs != nil && !b.createdTabs[keep.TargetID]) {
		return nil
	}
	_ = b.deleteSnapshot(keep.TargetID)
	target := keep.Timeout(10 * time.Second)
	defer target.CancelTimeout()
	return target.Navigate("about:blank")
}

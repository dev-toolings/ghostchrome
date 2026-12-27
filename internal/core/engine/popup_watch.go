package engine

import (
	"context"
	"errors"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/proto"
)

const popupWatchCap = 32

// openerHistoryCap bounds the opener links kept for popups that closed. It is
// larger than popupWatchCap because every target=_blank link adds one while a
// sign-in popup may still be open.
const openerHistoryCap = 256

type popupEvt struct {
	seq    uint64
	opener proto.TargetTargetID
	target proto.TargetTargetID
}

type popupWatch struct {
	browser   *rod.Browser
	mu        sync.Mutex
	seq       uint64
	events    []popupEvt
	opened    []popupEvt // same events, kept after adoption to find the way back
	downloads uint64
	changed   chan struct{}
	destroyed atomic.Bool
	stop      context.CancelFunc
}

var popupWatchers sync.Map // *rod.Browser -> *popupWatch

var clickHints sync.Map // pageSessionKey -> last activation kind

func watcherFor(browser *rod.Browser) *popupWatch {
	if browser == nil {
		return nil
	}
	if v, ok := popupWatchers.Load(browser); ok {
		if w, _ := v.(*popupWatch); w != nil {
			return w
		}
	}
	w := startPopupWatch(browser)
	actual, loaded := popupWatchers.LoadOrStore(browser, w)
	if loaded {
		w.Stop()
		if existing, _ := actual.(*popupWatch); existing != nil {
			return existing
		}
	}
	return w
}

func startPopupWatch(browser *rod.Browser) *popupWatch {
	w := &popupWatch{browser: browser}
	ctx, cancel := context.WithCancel(context.Background())
	w.stop = cancel
	_ = proto.BrowserSetDownloadBehavior{
		Behavior:      proto.BrowserSetDownloadBehaviorBehaviorAllowAndName,
		DownloadPath:  os.TempDir(),
		EventsEnabled: true,
	}.Call(browser)
	go w.loop(ctx)
	return w
}

func (w *popupWatch) loop(ctx context.Context) {
	if w == nil || w.browser == nil {
		return
	}
	events := w.browser.Context(ctx).Event()
	for {
		select {
		case <-ctx.Done():
			return
		case msg, ok := <-events:
			if !ok || msg == nil {
				return
			}
			switch msg.Method {
			case (proto.TargetTargetDestroyed{}).ProtoEvent():
				// Reconcile under the caller's session lock, never in the
				// event goroutine. A burst of closes needs only one poll.
				w.destroyed.Store(true)
			case (proto.TargetDetachedFromTarget{}).ProtoEvent():
				// Popups and frames can disappear without a tabs close call.
				var e proto.TargetDetachedFromTarget
				if msg.Load(&e) && e.SessionID != "" {
					forgetSessionState(pageSessionKey{browser: w.browser, session: e.SessionID})
				}
			case (proto.TargetTargetCreated{}).ProtoEvent():
				e := &proto.TargetTargetCreated{}
				if !msg.Load(e) || e.TargetInfo == nil || e.TargetInfo.OpenerID == "" {
					continue
				}
				switch e.TargetInfo.Type {
				case proto.TargetTargetInfoTypeBackgroundPage, proto.TargetTargetInfoTypeServiceWorker, proto.TargetTargetInfoTypeSharedWorker, proto.TargetTargetInfoTypeBrowser:
					continue
				}
				w.push(e.TargetInfo.OpenerID, e.TargetInfo.TargetID)
			case (proto.BrowserDownloadWillBegin{}).ProtoEvent(), (proto.PageDownloadWillBegin{}).ProtoEvent():
				w.noteDownload()
			}
		}
	}
}

func (w *popupWatch) Stop() {
	if w == nil {
		return
	}
	if w.stop != nil {
		w.stop()
		w.stop = nil
	}
	if w.browser != nil {
		popupWatchers.CompareAndDelete(w.browser, w)
	}
}

func (w *popupWatch) push(opener, target proto.TargetTargetID) {
	if w == nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.signalLocked()
	w.seq++
	w.events = append(w.events, popupEvt{seq: w.seq, opener: opener, target: target})
	if len(w.events) > popupWatchCap {
		w.events = append([]popupEvt(nil), w.events[len(w.events)-popupWatchCap:]...)
	}
	w.opened = append(w.opened, popupEvt{seq: w.seq, opener: opener, target: target})
	if len(w.opened) > openerHistoryCap {
		w.opened = append([]popupEvt(nil), w.opened[len(w.opened)-openerHistoryCap:]...)
	}
}

func (w *popupWatch) signalLocked() {
	if w.changed != nil {
		close(w.changed)
		w.changed = nil
	}
}

// Arm before checking the cursor so an event between the check and the wait
// cannot be lost. There is only one channel per watcher, shared by waiters.
func (w *popupWatch) nextChange() <-chan struct{} {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.changed == nil {
		w.changed = make(chan struct{})
	}
	return w.changed
}

func (w *popupWatch) mark() uint64 {
	if w == nil {
		return 0
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.seq
}

func (w *popupWatch) take(opener proto.TargetTargetID, mark uint64) proto.TargetTargetID {
	if w == nil {
		return ""
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	for i, e := range w.events {
		if e.seq <= mark || e.opener != opener {
			continue
		}
		w.events = append(w.events[:i], w.events[i+1:]...)
		return e.target
	}
	return ""
}

func (w *popupWatch) noteDownload() {
	if w == nil {
		return
	}
	w.mu.Lock()
	w.signalLocked()
	w.downloads++
	w.mu.Unlock()
}

func (w *popupWatch) downloadMark() uint64 {
	if w == nil {
		return 0
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.downloads
}

// openerOf returns the target that opened target, or "" when it is not a popup.
func (w *popupWatch) openerOf(target proto.TargetTargetID) proto.TargetTargetID {
	if w == nil {
		return ""
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	for i := len(w.opened) - 1; i >= 0; i-- {
		if w.opened[i].target == target {
			return w.opened[i].opener
		}
	}
	return ""
}

// unadopted returns the popups opener created that no click has taken.
func (w *popupWatch) unadopted(opener proto.TargetTargetID) map[proto.TargetTargetID]bool {
	if w == nil {
		return nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	var out map[proto.TargetTargetID]bool
	for _, e := range w.events {
		if e.opener != opener {
			continue
		}
		if out == nil {
			out = make(map[proto.TargetTargetID]bool)
		}
		out[e.target] = true
	}
	return out
}

// IsPopupOf reports whether opener opened popup.
func IsPopupOf(popup, opener *rod.Page) bool {
	if popup == nil || opener == nil {
		return false
	}
	return watcherFor(opener.Browser()).openerOf(popup.TargetID) == opener.TargetID
}

// PendingPopups lists the open popups of page that no click adopted, for
// example one that a script opened after an asynchronous request. It costs no
// CDP call unless such a popup was seen.
func PendingPopups(page *rod.Page) ([]TabInfo, error) {
	if page == nil {
		return nil, nil
	}
	ids := watcherFor(page.Browser()).unadopted(page.TargetID)
	if len(ids) == 0 {
		return nil, nil
	}
	tabs, err := ListTabs(page.Browser().Context(page.GetContext()), "")
	if err != nil {
		return nil, err
	}
	var out []TabInfo
	for _, tab := range tabs {
		if ids[proto.TargetTargetID(tab.TargetID)] {
			out = append(out, tab)
		}
	}
	return out, nil
}

// openerCloseGrace covers the delay between the detach event that fails an
// operation and the target leaving Target.getTargets.
const openerCloseGrace = 500 * time.Millisecond

// targetsOnceClosed returns the open page targets once the popup id is gone.
// ok is false when id is not a popup, is still open, or cannot be checked.
func targetsOnceClosed(browser *rod.Browser, id proto.TargetTargetID) (live map[proto.TargetTargetID]bool, ok bool) {
	if watcherFor(browser).openerOf(id) == "" {
		return nil, false
	}
	deadline := time.Now().Add(openerCloseGrace)
	for {
		live, err := livePageTargets(browser)
		if err != nil {
			return nil, false
		}
		if !live[id] {
			return live, true
		}
		if !time.Now().Before(deadline) {
			return nil, false
		}
		time.Sleep(25 * time.Millisecond)
	}
}

// closedAfterInput is only called after the down event succeeded. A popup
// that closed on input may detach before Chrome acknowledges the release.
// Confirm destruction on the parent browser, never retry the input.
func closedAfterInput(page *rod.Page, err error) bool {
	if !errors.Is(err, context.Canceled) {
		return false
	}
	_, closed := targetsOnceClosed(page.Browser(), page.TargetID)
	return closed
}

// OpenerOfClosed returns the nearest open page that led to closed, following
// popups opened by popups. An OAuth popup closes itself once the user has
// agreed, and the result is delivered to its opener. It returns nil while
// closed is still open, when it was not a popup, or when no opener is left.
func (b *Browser) OpenerOfClosed(closed *rod.Page) *rod.Page {
	if b == nil || b.browser == nil || closed == nil {
		return nil
	}
	live, ok := targetsOnceClosed(b.browser, closed.TargetID)
	if !ok {
		return nil
	}
	if b.createdTabs[closed.TargetID] {
		_ = b.DeleteSnapshot(closed.TargetID)
		forgetPageEventState(closed)
	}
	w := watcherFor(b.browser)
	for id := w.openerOf(closed.TargetID); id != ""; id = w.openerOf(id) {
		if !live[id] {
			continue
		}
		page, err := b.browser.PageFromTarget(id)
		if err != nil {
			return nil
		}
		return page
	}
	return nil
}

// StopPopupWatch cancels the Target.targetCreated subscriber for browser.
func StopPopupWatch(browser *rod.Browser) {
	if browser == nil {
		return
	}
	if v, ok := popupWatchers.Load(browser); ok {
		if w, _ := v.(*popupWatch); w != nil {
			w.Stop()
		}
	}
}

// PopupMark snapshots the popup-event cursor for page's browser. Call this
// before a click so TakePopup can see targets created during the action.
func PopupMark(page *rod.Page) uint64 {
	if page == nil {
		return 0
	}
	return watcherFor(page.Browser()).mark()
}

// TakePopup returns a page opened by page since mark. wait=0 is a non-blocking
// peek so the button click hot path does not sleep.
func TakePopup(page *rod.Page, mark uint64, wait time.Duration) *rod.Page {
	if page == nil {
		return nil
	}
	w := watcherFor(page.Browser())
	if w == nil {
		return nil
	}
	var timeout <-chan time.Time
	if wait > 0 {
		timer := time.NewTimer(wait)
		defer timer.Stop()
		timeout = timer.C
	}
	for {
		var changed <-chan struct{}
		if wait > 0 {
			changed = w.nextChange()
		}
		if id := w.take(page.TargetID, mark); id != "" {
			popup, err := w.browser.PageFromTarget(id)
			if err == nil {
				return popup
			}
		}
		if wait <= 0 {
			return nil
		}
		select {
		case <-changed:
		case <-timeout:
			return nil
		case <-page.GetContext().Done():
			return nil
		}
	}
}

func setClickHint(page *rod.Page, hint string) {
	if page == nil {
		return
	}
	if hint == "" || hint == "<nil>" {
		clickHints.Delete(sessionKey(page))
		return
	}
	clickHints.Store(sessionKey(page), hint)
}

func clickHint(page *rod.Page) string {
	if page == nil {
		return ""
	}
	v, _ := clickHints.Load(sessionKey(page))
	hint, _ := v.(string)
	return hint
}

// ClickPopupHint reports whether the last actionability probe saw a new window.
func ClickPopupHint(page *rod.Page) bool { return clickHint(page) == "popup" }

// ClickNavHint reports whether the last actionability probe saw a same-tab link or submit.
func ClickNavHint(page *rod.Page) bool { return clickHint(page) == "nav" }

func ClickDownloadHint(page *rod.Page) bool { return clickHint(page) == "download" }

// Check the pre-click cursor first: Chrome can announce a download before
// the mouse release returns.
func (w *popupWatch) waitDownload(ctx context.Context, mark uint64) {
	timer := time.NewTimer(250 * time.Millisecond)
	defer timer.Stop()
	for {
		changed := w.nextChange()
		if w.downloadMark() > mark {
			return
		}
		select {
		case <-changed:
		case <-timer.C:
			return
		case <-ctx.Done():
			return
		}
	}
}

// WaitForClickNavigation also handles keyboard activation, which has no
// mouse-down timestamp.
func WaitForClickNavigation(page *rod.Page) {
	waitForClickNavigation(page, time.Now().UnixMilli()-50)
}

func waitForClickNavigation(page *rod.Page, since int64) {
	if page == nil || !ClickNavHint(page) || page.GetContext().Err() != nil {
		return
	}
	// A handler canceled the default activation and already edited the DOM.
	// Keep waiting for real navigations, including asynchronous redirects
	// with no immediate update and handlers that assign location themselves.
	if watchForAction(page).check(page, "() => this.intercepted()") {
		return
	}
	peek := 250 * time.Millisecond
	if remain := navTimeout(page); remain > 0 && remain < peek {
		peek = remain
	}
	ctx, cancel := context.WithTimeout(page.GetContext(), peek)
	defer cancel()
	if hub := HubForPage(page); hub != nil {
		obs := hub.Observer()
		if obs == nil {
			return
		}
		nav, err := obs.waitPageEvent(ctx, since, func(e *ObserverEvent) bool {
			return e.Event == "frameNavigated" || e.Event == "navigatedWithinDocument"
		})
		if err == nil && nav.Event == "frameNavigated" {
			load, stop := context.WithTimeout(page.GetContext(), time.Second)
			defer stop()
			_ = hub.waitLifecycle(load, proto.PageLifecycleEventNameDOMContentLoaded, proto.PageFrameID(nav.Frame), proto.NetworkLoaderID(nav.Loader), since)
			StartFileChooserIntercept(page)
		}
		return
	}
	// A stealth or one-shot page may have no lifecycle subscriber.
	probe := page.Context(ctx)
	before, err := InspectionInfo(probe)
	if err != nil {
		return
	}
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			info, err := InspectionInfo(probe)
			if err == nil && info.URL != "" && info.URL != before.URL {
				_ = WaitForPage(probe, "domcontentloaded")
				StartFileChooserIntercept(page)
				return
			}
		}
	}
}

func popupWaitAfterClick(page *rod.Page, snapshot *PageSnapshot, ref string) time.Duration {
	if ClickPopupHint(page) || RefMayOpenPopup(snapshot, ref) {
		return 250 * time.Millisecond
	}
	return 0
}

// AdoptClickPopup waits (briefly, only when the last click looked like a popup)
// for a Target.targetCreated opened by page since mark. Button clicks peek
// without sleeping.
func AdoptClickPopup(page *rod.Page, mark uint64, snapshot *PageSnapshot, ref string) *rod.Page {
	return TakePopup(page, mark, popupWaitAfterClick(page, snapshot, ref))
}

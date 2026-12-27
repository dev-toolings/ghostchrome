package engine

import (
	"context"
	"sync"
	"time"

	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/proto"
)

var (
	pageHubs  sync.Map // pageSessionKey -> *EventHub
	pageHubMu sync.Mutex
)

// EventHub is the single CDP event subscriber for a page session.
// CLI/JSONL/MCP should reuse this instead of stacking EachEvent loops.
type EventHub struct {
	page   *rod.Page
	obs    *Observer
	mu     sync.Mutex
	cancel context.CancelFunc
}

// StartEventHub enables Network/Page (and Runtime unless evasion is on)
// and keeps a bounded Drain ring. The live channel is drained so
// producers never block. Safe to call repeatedly for the same page.
func StartEventHub(page *rod.Page) (*EventHub, error) {
	return startEventHub(page, ObserverOpts{})
}

func startEventHub(page *rod.Page, opts ObserverOpts) (*EventHub, error) {
	if page == nil {
		return nil, nil
	}
	pageHubMu.Lock()
	defer pageHubMu.Unlock()
	if existing := HubForPage(page); existing != nil {
		return existing, nil
	}
	obs := NewObserver(page, opts)
	ctx, cancel := context.WithCancel(context.Background())
	if err := obs.Start(ctx); err != nil {
		cancel()
		return nil, err
	}
	hub := &EventHub{page: page, obs: obs, cancel: cancel}
	go func() {
		for range obs.Events() {
		}
	}()
	pageHubs.Store(sessionKey(page), hub)
	return hub, nil
}

// HubForPage returns the EventHub registered for page, if any.
func HubForPage(page *rod.Page) *EventHub {
	if page == nil {
		return nil
	}
	if v, ok := pageHubs.Load(sessionKey(page)); ok {
		if hub, _ := v.(*EventHub); hub != nil {
			return hub
		}
	}
	return nil
}

func (h *EventHub) Observer() *Observer {
	if h == nil {
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.obs
}

func (h *EventHub) Drain(sinceMS int64) []ObserverEvent {
	obs := h.Observer()
	if obs == nil {
		return nil
	}
	return obs.Drain(sinceMS)
}

// WaitLifecycle blocks until a page lifecycle event matching name/frame/loader
// is observed. An empty frame or loader matches any.
func (h *EventHub) WaitLifecycle(name proto.PageLifecycleEventName, frame proto.PageFrameID, loader proto.NetworkLoaderID, timeout time.Duration) error {
	return h.WaitLifecycleSince(name, frame, loader, timeout, time.Now().UnixMilli()-250)
}

func (h *EventHub) WaitLifecycleSince(name proto.PageLifecycleEventName, frame proto.PageFrameID, loader proto.NetworkLoaderID, timeout time.Duration, sinceMS int64) error {
	if h == nil || h.page == nil {
		return context.DeadlineExceeded
	}
	if timeout <= 0 {
		timeout = NavWaitTimeout
	}
	if sinceMS <= 0 {
		sinceMS = time.Now().UnixMilli() - 250
	}
	ctx, cancel := context.WithTimeout(h.page.GetContext(), timeout)
	defer cancel()
	return h.waitLifecycle(ctx, name, frame, loader, sinceMS)
}

func (h *EventHub) waitLifecycle(ctx context.Context, name proto.PageLifecycleEventName, frame proto.PageFrameID, loader proto.NetworkLoaderID, sinceMS int64) error {
	obs := h.Observer()
	if obs == nil {
		return context.DeadlineExceeded
	}
	_, err := obs.waitPageEvent(ctx, sinceMS, func(e *ObserverEvent) bool {
		return e.Event == string(name) && (frame == "" || e.Frame == string(frame)) &&
			(loader == "" || e.Loader == string(loader))
	})
	return err
}

func (h *EventHub) Stop() {
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.page != nil {
		pageHubs.CompareAndDelete(sessionKey(h.page), h)
	}
	if h.obs != nil {
		_ = h.obs.Stop()
		h.obs = nil
	}
	if h.cancel != nil {
		h.cancel()
		h.cancel = nil
	}
}

// stopBrowserEventHubs releases every hub attached to a browser. Runtime and
// MCP normally stop their current hub explicitly, but Browser.Close is also a
// public ownership boundary and must not leave page-keyed hubs retained when
// callers close the browser directly.
func stopBrowserEventHubs(browser *rod.Browser) {
	if browser == nil {
		return
	}
	pageHubs.Range(func(_, value interface{}) bool {
		hub, ok := value.(*EventHub)
		if !ok || hub == nil || hub.page == nil || hub.page.Browser() != browser {
			return true
		}
		hub.Stop()
		return true
	})
}

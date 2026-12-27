package engine

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/cdp"
	"github.com/go-rod/rod/lib/proto"
)

// Count work on the wire, independently of machine speed. Do not retain call
// arguments, page contents, or response bodies.
type measuredCDP struct {
	*cdp.Client
	full, scoped, fullDOM, releases atomic.Int32
	rejectQuery, loseMouseUp        atomic.Bool
	cancelOnArm                     atomic.Pointer[func()]
	resolved                        atomic.Int32
	liveNodes                       sync.Map
}

func (c *measuredCDP) Call(ctx context.Context, session, method string, params any) ([]byte, error) {
	switch r := params.(type) {
	case proto.DOMResolveNode:
		data, err := c.Client.Call(ctx, session, method, params)
		if err == nil {
			var result proto.DOMResolveNodeResult
			if err := json.Unmarshal(data, &result); err != nil {
				return nil, err
			}
			c.resolved.Add(1)
			c.liveNodes.Store(result.Object.ObjectID, true)
		}
		return data, err
	case proto.RuntimeReleaseObject:
		data, err := c.Client.Call(ctx, session, method, params)
		if err == nil {
			c.liveNodes.Delete(r.ObjectID)
		}
		return data, err
	case proto.RuntimeCallFunctionOn:
		if strings.Contains(r.FunctionDeclaration, actionWatchJS) {
			if cancel := c.cancelOnArm.Swap(nil); cancel != nil {
				result, err := c.Client.Call(ctx, session, method, params)
				(*cancel)()
				if ctx.Err() != nil {
					return nil, ctx.Err()
				}
				return result, err
			}
		}
	case proto.AccessibilityGetFullAXTree:
		c.full.Add(1)
	case proto.AccessibilityQueryAXTree:
		c.scoped.Add(1)
		if c.rejectQuery.Load() {
			return nil, errors.New("scoped query unsupported")
		}
	case proto.DOMGetDocument:
		if r.Depth != nil && *r.Depth == -1 {
			c.fullDOM.Add(1)
		}
	case proto.InputDispatchMouseEvent:
		if r.Type == proto.InputDispatchMouseEventTypeMouseReleased && c.loseMouseUp.Load() {
			c.releases.Add(1)
			// Chrome receives the event but the popup disappears before its
			// acknowledgement reaches the caller.
			_, _ = c.Client.Call(ctx, session, method, params)
			return nil, context.Canceled
		}
	}
	return c.Client.Call(ctx, session, method, params)
}

func measuredPage(t *testing.T) (*rod.Page, *measuredCDP) {
	t.Helper()
	if testing.Short() {
		t.Skip("requires Chrome")
	}
	endpoint, _ := newConnectedBrowser(t)
	socket := &cdp.WebSocket{}
	if err := socket.Connect(t.Context(), endpoint, nil); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = socket.Close() })
	client := &measuredCDP{Client: cdp.New().Start(socket)}
	b, cancel := rod.New().NoDefaultDevice().Client(client).WithCancel()
	t.Cleanup(cancel)
	if err := b.Connect(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		StopPopupWatch(b)
		stopBrowserEventHubs(b)
		forgetBrowserEventState(b)
	})
	page, err := b.Page(proto.TargetCreateTarget{URL: "about:blank"})
	if err != nil {
		t.Fatal(err)
	}
	return page, client
}

func TestBrowserWorkBudget(t *testing.T) {
	page, c := measuredPage(t)
	page.MustSetDocumentContent(`<!doctype html><section id="zone"><h2>Scope</h2><button>First</button><button>Next</button></section>` +
		strings.Repeat("<article><button>Outside</button></article>", 250))
	for _, level := range []ExtractLevel{LevelSkeleton, LevelContent, LevelFull} {
		c.rejectQuery.Store(false)
		full, scoped := c.full.Load(), c.scoped.Load()
		fast, err := Extract(page, level, "#zone", false)
		if err != nil {
			t.Fatal(err)
		}
		if c.scoped.Load() != scoped+1 || c.full.Load() != full || c.fullDOM.Load() != 0 || len(fast.Refs) != 2 || fast.Stats.TotalNodes >= 250 {
			t.Fatalf("scoped %s read the full page or lost refs: %+v", level, fast.Stats)
		}
		c.rejectQuery.Store(true)
		legacy, err := Extract(page, level, "#zone", false)
		if err != nil || c.full.Load() != full+1 {
			t.Fatalf("missing full-tree fallback: %v", err)
		}
		legacy.Stats.TotalNodes = fast.Stats.TotalNodes // counts nodes read from CDP
		if !reflect.DeepEqual(fast, legacy) {
			t.Fatalf("scoped and fallback %s results differ", level)
		}
	}
	page.MustSetDocumentContent("<!doctype html><button><span>Static</span></button>")
	initial, err := Extract(page, LevelSkeleton, "", false)
	if err != nil {
		t.Fatal(err)
	}
	prev, err := BuildSnapshot(page, initial)
	if err != nil {
		t.Fatal(err)
	}
	watched, stop := WatchAction(page)
	defer stop()
	c.liveNodes.Clear()
	c.resolved.Store(0)
	if err := ClickRef(watched, "@1", prev); err != nil {
		t.Fatal(err)
	}
	if c.resolved.Load() == 0 {
		t.Fatal("no DOM handles observed during click")
	}
	c.liveNodes.Range(func(_, _ any) bool {
		t.Error("click retained a DOM handle")
		return false
	})
	full := c.full.Load()
	diff, _, err := CaptureMutation(nil, watched, prev)
	if err != nil || !diff.Unchanged || c.full.Load() != full+1 || c.fullDOM.Load() != 0 {
		t.Fatalf("quiet click: full AX reads=%d, full DOM reads=%d, diff=%+v, err=%v", c.full.Load()-full, c.fullDOM.Load(), diff, err)
	}
}

func TestPopupLostMouseRelease(t *testing.T) {
	page, c := measuredPage(t)
	page.MustSetDocumentContent(`<button onclick="window.open('about:blank')">Open</button>`)
	mark := PopupMark(page)
	page.MustElement("button").MustClick()
	popup := TakePopup(page, mark, 3*time.Second)
	if popup == nil {
		t.Fatal("no popup")
	}
	popup.MustSetDocumentContent(`<button onclick="window.close()">Allow</button>`)
	c.loseMouseUp.Store(true)
	if err := ClickElement(popup, popup.MustElement("button")); err != nil {
		t.Fatalf("known popup closed after input: %v", err)
	}
	if c.releases.Load() != 1 {
		t.Fatal("expected exactly one mouse release")
	}
	// The same transport error on a live target must remain an error.
	page.MustSetDocumentContent("<button>Stay</button>")
	if err := ClickElement(page, page.MustElement("button")); !errors.Is(err, context.Canceled) {
		t.Fatalf("live tab cancellation hidden: %v", err)
	}
}

func TestActionWatchCleanup(t *testing.T) {
	page, client := measuredPage(t)
	page.MustSetDocumentContent(`<!doctype html><button onclick="setTimeout(()=>this.textContent='Loaded', 20)">Load</button>`)
	// Count resources in this synthetic document only. Include cleanup after
	// the original request has been canceled, while the page remains usable.
	page.MustEval(`() => {
		const timers = new Set(), observers = new Set(), listeners = new Set();
		const schedule = window.setTimeout, clear = window.clearTimeout;
		window.setTimeout = (f, ms) => {
			const id = schedule(() => { timers.delete(id); f(); }, ms);
			timers.add(id);
			return id;
		};
		window.clearTimeout = id => { timers.delete(id); clear(id); };
		window.MutationObserver = class extends MutationObserver {
			observe(...args) { observers.add(this); super.observe(...args); }
			disconnect() { observers.delete(this); super.disconnect(); }
		};
		for (const target of [document, window.navigation].filter(Boolean)) {
			const add = target.addEventListener, remove = target.removeEventListener;
			target.addEventListener = function(type, fn, ...args) {
				listeners.add(fn); return add.call(this, type, fn, ...args);
			};
			target.removeEventListener = function(type, fn, ...args) {
				listeners.delete(fn); return remove.call(this, type, fn, ...args);
			};
		}
		window.countResources = () => timers.size + observers.size + listeners.size;
	}`)
	original, err := Extract(page, LevelSkeleton, "", false)
	if err != nil {
		t.Fatal(err)
	}
	prev, err := BuildSnapshot(page, original)
	if err != nil {
		t.Fatal(err)
	}
	for _, outcome := range []string{"success", "error", "cancel", "cancelOnArm"} {
		t.Run(outcome, func(t *testing.T) {
			request, cancel := page.WithCancel()
			defer cancel()
			if outcome == "cancelOnArm" {
				client.cancelOnArm.Store(&cancel)
			}
			func() {
				watched, stop := WatchAction(request)
				defer stop()
				if outcome == "cancelOnArm" {
					if watched.GetContext().Err() == nil {
						t.Error("cancellation did not reach the action")
					}
					return
				}
				if watchForAction(watched) == nil || page.MustEval("() => countResources()").Int() < 3 {
					t.Fatal("action watch was not armed")
				}
				switch outcome {
				case "success":
					if err := ClickRef(watched, "@1", prev); err != nil {
						t.Fatal(err)
					}
					diff, result, err := CaptureMutation(nil, watched, prev)
					if err != nil || diff.Unchanged || result.Refs["@1"].Name != "Loaded" {
						t.Fatalf("missed delayed update: %v", err)
					}
				case "error":
					if err := ClickRef(watched, "@99", prev); !errors.Is(err, ErrStaleRef) {
						t.Fatal("expected a stale ref")
					}
				case "cancel":
					cancel()
				}
			}()
			if got := page.MustEval("() => countResources()").Int(); got != 0 {
				t.Fatalf("action retained %d timers, observers or listeners", got)
			}
		})
	}
}

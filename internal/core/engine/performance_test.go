package engine

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strconv"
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
	axEnables                               atomic.Int32
	pageEnables, logEnables, chooserEnables atomic.Int32
	full, scoped, fullDOM, releases         atomic.Int32
	rejectQuery, loseMouseUp                atomic.Bool
	cancelOnArm                             atomic.Pointer[func()]
	resolved                                atomic.Int32
	quads, scrolls, frameWaits              atomic.Int32
	liveNodes                               sync.Map
	measureLookup                           atomic.Bool
	lookupCalls                             atomic.Int32
	lookupObjects                           sync.Map
}

func (c *measuredCDP) Call(ctx context.Context, session, method string, params any) ([]byte, error) {
	switch r := params.(type) {
	case proto.PageEnable, *proto.PageEnable:
		c.pageEnables.Add(1)
	case proto.LogEnable, *proto.LogEnable:
		c.logEnables.Add(1)
	case proto.PageSetInterceptFileChooserDialog:
		if r.Enabled {
			c.chooserEnables.Add(1)
		}
	case proto.DOMGetContentQuads:
		c.quads.Add(1)
	case proto.DOMScrollIntoViewIfNeeded:
		c.scrolls.Add(1)
	case proto.AccessibilityEnable:
		c.axEnables.Add(1)
	case proto.DOMResolveNode:
		data, err := c.Client.Call(ctx, session, method, params)
		if err == nil {
			var result proto.DOMResolveNodeResult
			if err := json.Unmarshal(data, &result); err != nil {
				return nil, err
			}
			c.resolved.Add(1)
			c.liveNodes.Store(result.Object.ObjectID, r.ObjectGroup)
		}
		return data, err
	case proto.RuntimeReleaseObjectGroup:
		data, err := c.Client.Call(ctx, session, method, params)
		if err == nil && r.ObjectGroup != "" {
			c.liveNodes.Range(func(id, group any) bool {
				if group == r.ObjectGroup {
					c.liveNodes.Delete(id)
				}
				return true
			})
		}
		return data, err
	case proto.RuntimeReleaseObject:
		data, err := c.Client.Call(ctx, session, method, params)
		if err == nil {
			c.liveNodes.Delete(r.ObjectID)
			c.lookupObjects.Delete(r.ObjectID)
		}
		return data, err
	case proto.RuntimeCallFunctionOn:
		if strings.Contains(r.FunctionDeclaration, "requestAnimationFrame") {
			c.frameWaits.Add(1)
		}
		if c.measureLookup.Load() {
			c.lookupCalls.Add(1)
			body, err := c.Client.Call(ctx, session, method, params)
			if err == nil {
				var response proto.RuntimeCallFunctionOnResult
				if err := json.Unmarshal(body, &response); err != nil {
					return nil, err
				}
				if o := response.Result; o != nil && o.ObjectID != "" {
					c.lookupObjects.Store(o.ObjectID, true)
				}
			}
			return body, err
		}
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
	b, cancel := rod.New().NoDefaultDevice().Client(objectGroupClient{client}).WithCancel()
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

func TestPreviewSessionBudget(t *testing.T) {
	page, c := measuredPage(t)
	preview := func(title string) {
		t.Helper()
		url := dataURL("<title>" + title + "</title><input type=file>")
		pv, err := Preview(page, url, "load", LevelContent, nil, false)
		if err != nil || pv.PageInfo.Title != title {
			t.Fatalf("preview %s: %v", title, err)
		}
	}
	preview("first")
	counts := func() [3]int32 {
		return [3]int32{c.pageEnables.Load(), c.logEnables.Load(), c.chooserEnables.Load()}
	}
	initial := counts()
	preview("second")
	if got := counts(); got != initial {
		t.Errorf("repeated Page, Log or file chooser setup: %v -> %v", initial, got)
	}
	p := page.Timeout(3 * time.Second)
	defer p.CancelTimeout()
	var event proto.PageFileChooserOpened
	wait := p.WaitEvent(&event)
	if _, err := p.Evaluate(rod.Eval(`() => document.querySelector('input').click()`).ByUser()); err != nil {
		t.Fatal(err)
	}
	wait()
	if event.Mode == "" {
		t.Fatal("file chooser interception lost on navigation")
	}
	if err := (proto.PageSetInterceptFileChooserDialog{Enabled: false}).Call(page); err != nil {
		t.Fatal(err)
	}
	if err := (proto.LogDisable{}).Call(page); err != nil {
		t.Fatal(err)
	}
	preview("third")
	if c.chooserEnables.Load() != initial[2]+1 || c.logEnables.Load() != initial[1]+1 {
		t.Errorf("disabled domains not restored: %v -> %v", initial, counts())
	}
}

func TestFormActionBudget(t *testing.T) {
	page, c := measuredPage(t)
	page.MustSetDocumentContent(`<!doctype html>
		<input aria-label="Code" value="old">
		<select aria-label="Size"><option>Small</option><option>Large</option></select>
		<script>
			window.changes = [];
			document.addEventListener('change', e => changes.push(e.target.value));
		</script>`)
	initial, err := Extract(page, LevelSkeleton, "", false)
	if err != nil {
		t.Fatal(err)
	}
	snap, err := BuildSnapshot(page, initial)
	if err != nil {
		t.Fatal(err)
	}
	c.quads.Store(0)
	c.scrolls.Store(0)
	if err := TypeRef(page, "@1", "new", snap); err != nil {
		t.Fatal(err)
	}
	if quads, scrolls := c.quads.Swap(0), c.scrolls.Swap(0); quads != 1 || scrolls != 1 {
		t.Errorf("type: quads=%d scrolls=%d, want one native hit test and scroll", quads, scrolls)
	}
	c.frameWaits.Store(0)
	if err := SelectOption(page, "@2", []string{"Large"}, snap); err != nil {
		t.Fatal(err)
	}
	if quads, scrolls := c.quads.Load(), c.scrolls.Load(); quads != 0 || scrolls != 1 {
		t.Errorf("select: quads=%d scrolls=%d, want only one native scroll", quads, scrolls)
	}
	if n := c.frameWaits.Load(); n != 0 {
		t.Errorf("select: %d frame waits for an already available option", n)
	}
	if got := page.MustEval(`() => changes.join(',')`).Str(); got != "new,Large" {
		t.Fatalf("unexpected change events: %q", got)
	}
}

func TestAXProjectionBudget(t *testing.T) {
	page, _ := measuredPage(t)
	page.MustSetDocumentContent(`<!doctype html><title>Fixture</title>
		<h1>Heading</h1><label for="entry">Label</label><input id="entry" value="Value">
		<a href="/visit">Link</a><button disabled>Disabled</button><input type="checkbox" checked>` +
		strings.Repeat("<button>Action</button>", 100))
	page.EnableDomain(proto.AccessibilityEnable{})
	req := proto.AccessibilityGetFullAXTree{}
	raw, err := page.Call(t.Context(), string(page.SessionID), req.ProtoReq(), req)
	if err != nil {
		t.Fatal(err)
	}
	var full proto.AccessibilityGetFullAXTreeResult
	var projected extractAXTree
	if err := json.Unmarshal(raw, &full); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &projected); err != nil {
		t.Fatal(err)
	}
	if len(full.Nodes) < 100 || len(full.Nodes) != len(projected.Nodes) {
		t.Fatal("incomplete AX tree")
	}
	for i, n := range projected.Nodes {
		src := full.Nodes[i]
		if src.NodeID != n.NodeID || src.ParentID != n.ParentID || src.Ignored != n.Ignored ||
			src.BackendDOMNodeID != n.BackendDOMNodeID || !reflect.DeepEqual(src.ChildIDs, n.ChildIDs) ||
			axValueStr(src.Name) != axText(n.Name.Value) || axValueStr(src.Role) != axText(n.Role.Value) ||
			axValueStr(src.Value) != axText(n.Value.Value) || len(src.Properties) != len(n.Properties) {
			t.Fatalf("extraction fields differ at node %d", i)
		}
		for j, prop := range n.Properties {
			want := src.Properties[j]
			if prop.Name != want.Name || (prop.Value == nil) != (want.Value == nil) ||
				(prop.Value != nil && axText(prop.Value.Value) != axValueStr(want.Value)) {
				t.Fatalf("extraction fields differ at node %d, property %d", i, j)
			}
		}
	}
	measure := func(newResult func() any) float64 {
		return testing.AllocsPerRun(10, func() {
			if err := json.Unmarshal(raw, newResult()); err != nil {
				t.Fatal(err)
			}
		})
	}
	all := measure(func() any { return &proto.AccessibilityGetFullAXTreeResult{} })
	used := measure(func() any { return &extractAXTree{} })
	t.Logf("%d AX nodes, full allocations %.0f, extraction allocations %.0f", len(full.Nodes), all, used)
	if used > all*0.7 {
		t.Error("extraction should save at least 30% of full AX decoding allocations")
	}
}

func TestAXFlatteningBudget(t *testing.T) {
	// Each row contributes one text node through two filtered wrappers.
	// Allocations should grow with the output slice, not with every row.
	const rows = 128
	root := &extractAXNode{NodeID: "root", Role: extractAXValue{"generic"}}
	nodes := []*extractAXNode{root}
	for i := range rows {
		name := strconv.Itoa(i)
		wrapper := proto.AccessibilityAXNodeID("row-" + name)
		label := proto.AccessibilityAXNodeID(name)
		root.ChildIDs = append(root.ChildIDs, wrapper)
		nodes = append(nodes,
			&extractAXNode{NodeID: wrapper, ParentID: "root", Ignored: true, ChildIDs: []proto.AccessibilityAXNodeID{label}},
			&extractAXNode{NodeID: label, ParentID: wrapper, Role: extractAXValue{"StaticText"}, Name: extractAXValue{name}},
		)
	}
	var result *ExtractionResult
	allocs := testing.AllocsPerRun(10, func() {
		result = extractNodes(nil, LevelContent, nodes, nil)
	})
	if len(result.Nodes) != rows || result.Stats.FilteredNodes != rows || result.Stats.TotalNodes != len(nodes) {
		t.Fatalf("lost rows: %+v", result.Stats)
	}
	for i, node := range result.Nodes {
		if node.Name != strconv.Itoa(i) || node.Role != "StaticText" {
			t.Fatalf("row %d: %+v", i, node)
		}
	}
	t.Logf("%d flattened rows: %.0f allocations", rows, allocs)
	if allocs >= rows/2 {
		t.Error("flattening allocated temporary slices per row")
	}
}

func TestScopedSelectorBudget(t *testing.T) {
	page, c := measuredPage(t)
	page.MustSetDocumentContent(`<!doctype html><section id="zone"><button>First</button></section>`)
	first, err := resolveScope(page, "#zone")
	if err != nil {
		t.Fatal(err)
	}
	c.measureLookup.Store(true)
	const n = 20
	for range n {
		found, err := resolveScope(page, `[id="zone"]`)
		if err != nil || found.BackendNodeID != first.BackendNodeID || len(found.Children) != 1 {
			t.Fatalf("scope changed during a repeated lookup: %v", err)
		}
	}
	c.checkLookups(t, page, n)
	page.MustEval(`() => { setTimeout(() => document.querySelector("section").id = "late", 30) }`)
	late, err := resolveScope(page, "#late")
	if err != nil || late.BackendNodeID != first.BackendNodeID {
		t.Fatalf("missed delayed selector: %v", err)
	}
}

func (c *measuredCDP) liveLookups(page *rod.Page) int {
	c.measureLookup.Store(false)
	live := 0
	c.lookupObjects.Range(func(id, _ any) bool {
		probe := proto.RuntimeCallFunctionOn{
			ObjectID: id.(proto.RuntimeRemoteObjectID), FunctionDeclaration: "() => true", ReturnByValue: true,
		}
		if reply, err := probe.Call(page); err == nil && reply.ExceptionDetails == nil && reply.Result.Value.Bool() {
			live++
		}
		return true
	})
	return live
}

func (c *measuredCDP) checkLookups(t *testing.T, page *rod.Page, n int32) {
	t.Helper()
	live := c.liveLookups(page)
	t.Logf("%d lookups issued %d JS calls and left %d live remote objects", n, c.lookupCalls.Load(), live)
	if c.lookupCalls.Load() > n || live != 0 {
		t.Errorf("want at most %d calls and no objects", n)
	}
}

func TestLocatorObjectBudget(t *testing.T) {
	page, c := measuredPage(t)
	page.MustSetDocumentContent(`<!doctype html><button id="ok">Accept</button><button>Other</button><button hidden>Accept</button>`)
	for _, target := range []string{"#ok", "button", `getByText("Accept")`, `getByRole("button", { name: "Accept" })`} {
		c.lookupObjects.Clear()
		c.measureLookup.Store(true)
		for range 3 {
			el, err := ResolveTarget(page, target, nil)
			if (err != nil) != (target == "button") {
				t.Fatalf("unexpected resolution of %q: %v", target, err)
			}
			if el != nil {
				if v, err := el.Eval(`() => this.id`); err != nil || v.Value.Str() != "ok" {
					t.Fatalf("released the selected element while discarding hidden matches: %v", err)
				}
				ReleaseElement(el)
			}
		}
		if live := c.liveLookups(page); live != 0 {
			t.Errorf("3 resolutions of %q retained %d remote objects", target, live)
		}
	}
}

func TestRefObjectBudget(t *testing.T) {
	page, c := measuredPage(t)
	page.MustSetDocumentContent(`<!doctype html><button onclick="this.dataset.n = String(Number(this.dataset.n||0)+1)">Run</button>`)
	x, err := Extract(page, LevelContent, "", false)
	if err != nil {
		t.Fatal(err)
	}
	prev, err := BuildSnapshot(page, x)
	if err != nil {
		t.Fatal(err)
	}
	other, err := ResolveRef(page, "@1", prev)
	if err != nil {
		t.Fatal(err)
	}
	defer ReleaseElement(other)
	c.measureLookup.Store(true)
	for range 10 {
		if err := ClickRef(page, "@1", prev); err != nil {
			t.Fatal(err)
		}
	}
	request, cancel := page.WithCancel()
	el, err := ResolveRef(request, "@1", prev)
	cancel()
	if err != nil {
		t.Fatal(err)
	}
	ReleaseElement(el)
	if n := c.liveLookups(page); n != 0 {
		t.Errorf("10 clicks and one cancelled lookup retained %d remote objects", n)
	}
	if _, err := el.Context(t.Context()).Eval(`() => this.tagName`); err == nil {
		t.Error("cancelled lookup retained its node")
	}
	if v, err := other.Eval(`() => this.dataset.n`); err != nil || v.Value.Str() != "10" {
		t.Fatalf("lost an independent handle or sent the wrong number of clicks: %v", err)
	}
}

func TestFrameObjectBudget(t *testing.T) {
	page, c := measuredPage(t)
	page.MustSetDocumentContent(`<!doctype html><iframe srcdoc="<p>Sibling</p>"></iframe><iframe srcdoc="<button>Inner</button>"></iframe>`)
	wait := page.Timeout(3 * time.Second)
	defer wait.CancelTimeout()
	if err := wait.Wait(rod.Eval(`() => !!frames[1]?.document?.querySelector("button")`)); err != nil {
		t.Fatal(err)
	}
	x, err := Extract(page, LevelContent, "", false)
	if err != nil || len(x.Refs) != 1 {
		t.Fatalf("frame snapshot: %v", err)
	}
	prev, err := BuildSnapshot(page, x)
	if err != nil {
		t.Fatal(err)
	}
	c.liveNodes.Clear()
	c.measureLookup.Store(true)
	for range 3 {
		el, err := ResolveRef(page, "@1", prev)
		if err != nil {
			t.Fatal(err)
		}
		if v, err := el.Eval(`() => this.textContent`); err != nil || v.Value.Str() != "Inner" {
			t.Fatalf("frame owner released too early: %v", err)
		}
		ReleaseElement(el)
	}
	live := 0
	c.liveNodes.Range(func(_, _ any) bool { live++; return true })
	if other := c.liveLookups(page); live != 0 || other != 0 {
		t.Errorf("3 frame resolutions left %d DOM handles and %d other remote objects", live, other)
	}
}

func TestSelectorPollBudget(t *testing.T) {
	page, c := measuredPage(t)
	page.MustSetDocumentContent(`<!doctype html><button>Ready</button><button>Next</button><div hidden>Secret</div>`)
	c.measureLookup.Store(true)
	for range 5 {
		if !HasSelector(page, "button") || CountSelector(page, "button") != 2 {
			t.Fatal("wrong number of buttons")
		}
		if err := WaitForSelector(page, "button", 1); err != nil {
			t.Fatal(err)
		}
		if err := WaitForText(page, "Ready", time.Second); err != nil {
			t.Fatal(err)
		}
	}
	c.checkLookups(t, page, 20)
	page.MustEval(`() => { setTimeout(() => document.querySelector("button").textContent = "Saved", 30) }`)
	c.lookupCalls.Store(0)
	c.measureLookup.Store(true)
	if err := WaitForText(page, "Saved", time.Second); err != nil {
		t.Fatal(err)
	}
	c.checkLookups(t, page, 1)
	// A negative probe cannot consume the deadline of other conditions.
	p := page.Timeout(time.Second)
	defer p.CancelTimeout()
	if HasSelector(p, "#absent") || p.GetContext().Err() != nil {
		t.Error("negative probe should return without waiting")
	}
	if HasSelector(page, "[") || CountSelector(page, "[") != 0 {
		t.Error("malformed CSS must not match")
	}
	if err := WaitForText(page, "Secret", 50*time.Millisecond); err == nil {
		t.Error("matched hidden text")
	}
	page.MustEval(`() => { setTimeout(() => document.body.id = 'late', 30) }`)
	if err := WaitForSelector(page, "#late", 2); err != nil {
		t.Fatalf("missed delayed selector: %v", err)
	}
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
	if n := c.axEnables.Load(); n != 1 {
		t.Errorf("enabled accessibility %d times on one session, want once", n)
	}
	if err := (proto.AccessibilityDisable{}).Call(page); err != nil {
		t.Fatal(err)
	}
	page.MustSetDocumentContent("<!doctype html><button><span>Static</span></button>")
	initial, err := Extract(page, LevelSkeleton, "", false)
	if err != nil {
		t.Fatal(err)
	}
	if n := c.axEnables.Load(); n != 2 || len(initial.Refs) != 1 {
		t.Errorf("accessibility after disable: enables=%d refs=%d", n, len(initial.Refs))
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

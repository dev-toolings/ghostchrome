package engine

import (
	"context"
	"crypto/rand"
	"sync"
	"sync/atomic"
	"time"

	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/proto"
)

type elementGroupKey struct{}
type elementGroup struct {
	name    string
	owner   proto.RuntimeRemoteObjectID
	frames  []*rod.Element
	query   atomic.Bool
	mu      sync.Mutex
	members map[proto.RuntimeRemoteObjectID]bool
}

// Group only the explicit selector query and lazy frame document handles.
// In particular, never put Rod's shared page window into an action group.
type objectGroupClient struct{ rod.CDPClient }
type frameGroupKey struct{}

func (c objectGroupClient) Call(ctx context.Context, session, method string, params any) ([]byte, error) {
	if node, ok := params.(proto.DOMResolveNode); ok && node.ObjectGroup == "" {
		if name, ok := ctx.Value(frameGroupKey{}).(string); ok {
			node.ObjectGroup = name
			params = node
		}
	}
	if call, ok := params.(proto.RuntimeCallFunctionOn); ok && !call.ReturnByValue && call.ObjectGroup == "" && len(call.Arguments) > 0 {
		if g, ok := ctx.Value(elementGroupKey{}).(*elementGroup); ok && g.query.Swap(false) {
			call.ObjectGroup = g.name
			params = call
		}
	}
	return c.CDPClient.Call(ctx, session, method, params)
}

// Rod obtains the individual nodes with Runtime.getProperties, whose
// results inherit the temporary array's object group. Keep that group
// until all returned elements have been released, including hidden ones.
func queryElements(page *rod.Page, query *rod.EvalOptions) (rod.Elements, error) {
	g := &elementGroup{name: "ghostchrome-" + rand.Text()}
	g.query.Store(true)
	src := page.Context(context.WithValue(page.GetContext(), elementGroupKey{}, g))
	els, err := src.ElementsByJS(query)
	if err != nil || len(els) == 0 {
		releaseGroup(page, g.name)
		return nil, err
	}
	if len(els) == 1 {
		g.owner = els[0].Object.ObjectID
	} else {
		g.members = make(map[proto.RuntimeRemoteObjectID]bool, len(els))
		for _, el := range els {
			g.members[el.Object.ObjectID] = true
		}
	}
	return els, nil
}

func (g *elementGroup) last(id proto.RuntimeRemoteObjectID) bool {
	if g.members == nil {
		return g.owner == id
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.members[id] {
		return false
	}
	delete(g.members, id)
	return len(g.members) == 0
}

// ElementFromObject also looks up the node's window. CDP automatically
// groups that result with its receiver. Give each resolution a separate
// group, even when two actions are resolving the same backend node.
func elementFromBackend(page *rod.Page, id proto.DOMBackendNodeID) (*rod.Element, error) {
	group := &elementGroup{name: "ghostchrome-" + rand.Text()}
	defer func() {
		if group.owner == "" {
			releaseGroup(page, group.name)
		}
	}()
	node, err := (proto.DOMResolveNode{BackendNodeID: id, ObjectGroup: group.name}).Call(page)
	if err != nil {
		return nil, err
	}
	src := page.Context(context.WithValue(page.GetContext(), elementGroupKey{}, group))
	el, err := src.ElementFromObject(node.Object)
	if err != nil {
		return nil, err
	}
	// Match Rod's ElementFromNode behavior for accessibility text nodes.
	if node.Object.ClassName == "Text" {
		el, err = el.Parent()
		if err != nil {
			return nil, err
		}
	}
	group.owner = el.Object.ObjectID
	return el, nil
}

func releaseGroup(page *rod.Page, name string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(page.GetContext()), 250*time.Millisecond)
	defer cancel()
	_ = (proto.RuntimeReleaseObjectGroup{ObjectGroup: name}).Call(page.Context(ctx))
}

// ReleaseElement frees a resolved element even on cancellation.
// A derived element can share the page context but must never release
// the original owner's group.
func ReleaseElement(el *rod.Element) {
	if el == nil {
		return
	}
	group, _ := el.Page().GetContext().Value(elementGroupKey{}).(*elementGroup)
	if group != nil && group.last(el.Object.ObjectID) {
		releaseGroup(el.Page(), group.name)
		releaseFrameElements(group.frames)
		return
	}
	releaseObject(el.Page(), el.Object)
}

func releaseObject(page *rod.Page, obj *proto.RuntimeRemoteObject) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(page.GetContext()), 250*time.Millisecond)
	defer cancel()
	_ = page.Context(ctx).Release(obj)
}

// The watch belongs to one action, never to a tab or a browser. The CDP object
// holds the listener privately so concurrent clients do not share page globals.
type actionWatchKey struct{}

type actionWatch struct {
	session pageSessionKey
	object  *proto.RuntimeRemoteObject
}

// WatchAction returns a request clone that can distinguish a synchronous edit
// from a quiet click. A navigation destroys the object, in which case the
// caller falls back to the normal navigation and extraction paths.
func WatchAction(page *rod.Page) (*rod.Page, func()) {
	if page.GetContext().Err() != nil {
		return page, func() {}
	}
	// If cancellation races with the reply, keep the handle needed for
	// cleanup. Only the bookkeeping RPC outlives cancellation, never input.
	arm, cancel := context.WithTimeout(context.WithoutCancel(page.GetContext()), 250*time.Millisecond)
	defer cancel()
	obj, err := page.Context(arm).Evaluate(rod.Eval(actionWatchJS).ByObject())
	if err != nil || obj == nil || obj.ObjectID == "" {
		return page, func() {}
	}
	w := &actionWatch{session: sessionKey(page), object: obj}
	ctx := context.WithValue(page.GetContext(), actionWatchKey{}, w)
	return page.Context(ctx), func() {
		// The MCP request may already be canceled. Bound the cleanup separately
		// and address only this action's object in its original CDP session.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(page.GetContext()), 250*time.Millisecond)
		defer cancel()
		p := page.Context(ctx)
		_, _ = p.Evaluate(rod.Eval("() => this.stop()").This(obj))
		_ = p.Release(obj)
	}
}

func watchForAction(page *rod.Page) *actionWatch {
	w, _ := page.GetContext().Value(actionWatchKey{}).(*actionWatch)
	if w != nil && w.session == sessionKey(page) {
		return w
	}
	return nil
}

func (w *actionWatch) check(page *rod.Page, js string, args ...any) bool {
	if w == nil {
		return false
	}
	probe := page.Timeout(defaultImminentDOMTimeout + time.Second)
	defer probe.CancelTimeout()
	result, err := probe.Evaluate(rod.Eval(js, args...).This(w.object).ByPromise())
	return err == nil && result != nil && result.Value.Bool()
}

// A quiet action gets the usual grace period BEFORE its only extraction.
// Changed pages still take the immediate path. The watchdog also disconnects
// if the client loses the transport before it can release the remote object.
const actionWatchJS = `() => {
	let changed = false, navigating = false, click, wake, timer, watchdog;
	const onNavigate = () => { navigating = true; };
	const capture = e => { if (e.isTrusted) click = e; };
	const observer = new MutationObserver(() => {
		changed = true;
		if (wake) wake();
	});
	const stop = () => {
		observer.disconnect();
		document.removeEventListener('click', capture, true);
		window.navigation?.removeEventListener('navigate', onNavigate);
		clearTimeout(watchdog);
		clearTimeout(timer);
		click = null;
		if (wake) wake();
		changed = true;
	};
	watchdog = setTimeout(stop, 30000);
	document.addEventListener('click', capture, true);
	window.navigation?.addEventListener('navigate', onNavigate);
	observer.observe(document, {childList:true, attributes:true, characterData:true, subtree:true});
	return {
		stop,
		intercepted: () => !!(click && click.defaultPrevented && changed && !navigating && !window.navigation?.transition),
		waitIfQuiet: ms => {
			if (changed) return false;
			return new Promise(resolve => {
				wake = () => { wake = null; clearTimeout(timer); resolve(true); };
				timer = setTimeout(wake, ms);
			});
		}
	};
}`

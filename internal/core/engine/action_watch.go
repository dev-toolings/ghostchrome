package engine

import (
	"context"
	"time"

	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/proto"
)

// A ref lookup creates a CDP remote object. Release it even when the action
// failed or the request was canceled, without extending the action deadline.
func releaseElement(el *rod.Element) {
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

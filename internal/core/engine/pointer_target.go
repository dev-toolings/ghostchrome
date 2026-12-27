package engine

import (
	"errors"
	"fmt"
	"time"

	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/cdp"
	"github.com/go-rod/rod/lib/proto"
)

// pointerSettle is how long a pointer action waits for an element that both
// hit tests find covered to clear (an overlay fading out, a panel sliding in).
const pointerSettle = 2 * time.Second

// pointerPoint returns the point of el a pointer action is dispatched to.
//
// It stands in for rod's Element.WaitInteractable, which Element.Click and
// Element.Hover call first and which has no deadline of its own: it retries
// for as long as rod's hit test reports the element covered. That test asks
// whether the element contains the node under the point, and it is wrong when
// that node is a CSS pseudo-element (::before, ::after): a pseudo-element is
// not a DOM node, so no element "contains" it, although a click on it reaches
// the element it is drawn for. A card whose hover layer is an ::after was
// therefore never clickable, and the call ran until the caller's deadline.
//
// Rod's verdict is checked against ghostchrome's own hit test instead
// (checkActionable): covered for rod but actionable for ghostchrome means the
// point is good. An element both tests find covered gets pointerSettle to
// clear, then the cover is reported.
func pointerPoint(page *rod.Page, el *rod.Element) (*proto.Point, error) {
	deadline := time.Now().Add(pointerBudget(page))
	for {
		// A lazily laid out element can sit outside the viewport, where no
		// point of it can be hit.
		var scrollErr error
		if stableInViewport(page, el) {
			// Chrome still checks for clipping by ancestor scroll containers.
			scrollErr = proto.DOMScrollIntoViewIfNeeded{ObjectID: el.Object.ObjectID}.Call(el)
		} else {
			scrollErr = el.ScrollIntoView()
		}
		if scrollErr != nil {
			return nil, fmt.Errorf("scroll: %w", scrollErr)
		}
		pt, hit, err := pointerHit(page, el)
		if err != nil {
			return nil, err
		}
		if hit {
			return pt, nil
		}
		err = checkActionable(el)
		if err == nil {
			return pt, nil
		}
		if !time.Now().Before(deadline) {
			return nil, err
		}
		select {
		case <-el.GetContext().Done():
			return nil, el.GetContext().Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// Rod's Interactable resolves the node under the pointer into another remote
// element, but never returns that handle on success. Run the same native hit
// test with a short-lived object, including when a child receives the event.
func pointerHit(page *rod.Page, el *rod.Element) (*proto.Point, bool, error) {
	state, err := el.Eval(`() => ({
		disabled: getComputedStyle(this).pointerEvents === 'none',
		x: window.scrollX, y: window.scrollY
	})`)
	if err != nil {
		return nil, false, err
	}
	if state.Value.Get("disabled").Bool() {
		return nil, false, &rod.NoPointerEventsError{Element: el}
	}
	shape, err := el.Shape()
	if err != nil {
		return nil, false, err
	}
	pt := shape.OnePointInside()
	if pt == nil {
		return nil, false, &rod.InvisibleShapeError{Element: el}
	}
	// Same-process frames use root coordinates for the CDP hit test.
	if el.Page().IsIframe() && page != nil && page.SessionID == el.Page().SessionID {
		state, err = page.Context(el.GetContext()).Eval(`() => ({x: window.scrollX, y: window.scrollY})`)
		if err != nil {
			return nil, false, err
		}
	}
	node, err := proto.DOMGetNodeForLocation{
		X: int(pt.X) + state.Value.Get("x").Int(),
		Y: int(pt.Y) + state.Value.Get("y").Int(),
	}.Call(el)
	if errors.Is(err, cdp.ErrNodeNotFoundAtPos) {
		return nil, false, &rod.InvisibleShapeError{Element: el}
	}
	if err != nil {
		return nil, false, err
	}
	result, err := proto.DOMResolveNode{BackendNodeID: node.BackendNodeID}.Call(el)
	if err != nil {
		return nil, false, err
	}
	defer releaseObject(el.Page(), result.Object)
	hit, err := el.Eval(`node => {
		for (; node; node = node.parentElement) if (node === this) return true;
		return false;
	}`, result.Object)
	if err != nil {
		return nil, false, err
	}
	return pt, hit.Value.Bool(), nil
}

// Rod's scroll waits for two future paints, even for an already visible
// control. Sample the current and next frame together for simple top-level
// boxes. Moving, offscreen and framed controls keep Rod's full scroll path.
// Both paths still go through the native hit test before dispatch.
func stableInViewport(page *rod.Page, el *rod.Element) bool {
	if page == nil || el.Page().IsIframe() || el.Page().SessionID != page.SessionID {
		return false
	}
	stable, err := el.Eval(`() => {
		const frame = document.timeline.currentTime;
		const rect = this.getBoundingClientRect();
		if (frame == null || document.visibilityState !== 'visible' || !this.isConnected ||
			getComputedStyle(this).visibility !== 'visible' || this.getAnimations().length ||
			this.getClientRects().length !== 1 ||
			rect.width <= 0 || rect.height <= 0 || rect.left < 0 || rect.top < 0 ||
			rect.right > innerWidth || rect.bottom > innerHeight) return false;
		return new Promise(resolve => {
			const sample = () => {
				const next = this.getBoundingClientRect();
				resolve(this.isConnected && document.timeline.currentTime !== frame &&
					getComputedStyle(this).visibility === 'visible' && !this.getAnimations().length &&
					next.x === rect.x && next.y === rect.y &&
					next.width === rect.width && next.height === rect.height);
			};
			// A callback registered during rendering can still observe this frame.
			requestAnimationFrame(() => {
				if (document.timeline.currentTime === frame) requestAnimationFrame(sample);
				else sample();
			});
		});
	}`)
	return err == nil && stable != nil && stable.Value.Bool()
}

// pointerBudget is pointerSettle, shortened to what is left of the page
// deadline so the wait never outlives the call it belongs to.
func pointerBudget(page *rod.Page) time.Duration {
	if budget := actionBudget(page); budget < pointerSettle {
		return budget
	}
	return pointerSettle
}

// pointerClick moves the mouse to el and clicks count times. Unlike rod's
// Element.Click it does not call WaitEnabled, another wait without a deadline:
// EnsureActionable has already refused a disabled element.
func pointerClick(page *rod.Page, el *rod.Element, button proto.InputMouseButton, count int) error {
	pt, err := pointerPoint(page, el)
	if err != nil {
		return err
	}
	mouse := el.Page().Context(el.GetContext()).Mouse
	if err := mouse.MoveTo(*pt); err != nil {
		return err
	}
	if err := el.GetContext().Err(); err != nil {
		return err
	}
	if err := mouse.Down(button, count); err != nil {
		return err
	}
	err = mouse.Up(button, count)
	if err != nil && closedAfterInput(page, err) {
		return nil
	}
	return err
}

// pointerHover moves the mouse to el.
func pointerHover(page *rod.Page, el *rod.Element) error {
	pt, err := pointerPoint(page, el)
	if err != nil {
		return err
	}
	return el.Page().Context(el.GetContext()).Mouse.MoveTo(*pt)
}

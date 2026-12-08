package engine

import (
	"errors"
	"fmt"
	"time"

	"github.com/go-rod/rod"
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
		if err := el.ScrollIntoView(); err != nil {
			return nil, fmt.Errorf("scroll: %w", err)
		}
		pt, err := el.Interactable()
		if err == nil {
			return pt, nil
		}
		var covered *rod.CoveredError
		if !errors.As(err, &covered) {
			return nil, err
		}
		reason := checkActionable(el)
		if reason == nil && pt != nil {
			return pt, nil
		}
		if reason != nil {
			err = reason
		}
		if !time.Now().Before(deadline) {
			return nil, err
		}
		time.Sleep(100 * time.Millisecond)
	}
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
	return mouse.Click(button, count)
}

// pointerHover moves the mouse to el.
func pointerHover(page *rod.Page, el *rod.Element) error {
	pt, err := pointerPoint(page, el)
	if err != nil {
		return err
	}
	return el.Page().Context(el.GetContext()).Mouse.MoveTo(*pt)
}

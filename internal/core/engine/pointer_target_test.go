package engine

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/proto"
)

// pointerTargetDocument holds the two shapes that tell rod's hit test and
// ghostchrome's apart: a card whose hover layer is an ::after pseudo-element
// (covered for rod, clickable for a user) and a button under a real overlay
// (covered for both). Keep the card away from (0, 0), where Headless Shell
// can fire mouseenter at load before the test dispatches any pointer input.
const pointerTargetDocument = `<!doctype html>
<style>
  body { margin: 0 }
  #card { position: relative; margin-left: 20px; width: 300px; height: 60px }
  #card::after { content: ''; position: absolute; inset: 0; background: rgba(0, 0, 0, .05) }
  #veiled { position: absolute; left: 0; top: 100px; width: 300px; height: 60px }
  #veil { position: fixed; left: 0; top: 90px; width: 320px; height: 80px; z-index: 5 }
</style>
<div id="card" role="button" tabindex="0">Open</div>
<button id="veiled">Under an overlay</button>
<div id="veil"></div>
<script>
  window.log = [];
  const card = document.getElementById('card');
  card.addEventListener('click', e => log.push('click:' + e.detail));
  card.addEventListener('dblclick', () => log.push('dblclick'));
  card.addEventListener('mouseenter', () => log.push('enter'));
  document.getElementById('veiled').addEventListener('click', () => log.push('veiled'));
</script>`

func pointerTargetPage(t *testing.T) *rod.Page {
	t.Helper()
	_, page := newIsolatedPage(t)
	if _, err := Navigate(page, dataURL(pointerTargetDocument), "load"); err != nil {
		t.Fatalf("navigate: %v", err)
	}
	return page
}

func pointerLog(t *testing.T, page *rod.Page) string {
	t.Helper()
	res, err := page.Timeout(5 * time.Second).Eval(`() => window.log.join(',')`)
	if err != nil {
		t.Fatalf("read event log: %v", err)
	}
	return res.Value.Str()
}

// within fails the test when fn outlives limit: the regression these tests
// guard against is a call that only returns at the caller's deadline.
func within(t *testing.T, name string, limit time.Duration, fn func() error) error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- fn() }()
	select {
	case err := <-done:
		return err
	case <-time.After(limit):
		t.Fatalf("%s did not return within %s", name, limit)
		return nil
	}
}

// A card drawn under its own ::after layer: rod reports it covered by a
// CSSPseudoElement forever, and click, double-click and hover used to wait on
// that until the two-minute call budget ran out.
func TestPointerActionsReachElementUnderItsOwnPseudoElement(t *testing.T) {
	if testing.Short() {
		t.Skip("requires Chrome")
	}
	page := pointerTargetPage(t)
	card, err := page.Element("#card")
	if err != nil {
		t.Fatalf("resolve card: %v", err)
	}

	// The premise, logged rather than asserted: a rod or Chrome that stops
	// reporting the pseudo-element as a cover makes the workaround redundant,
	// not wrong.
	var covered *rod.CoveredError
	if _, ierr := card.Interactable(); !errors.As(ierr, &covered) {
		t.Logf("rod no longer reports the pseudo-element as a cover (err = %v)", ierr)
	}

	if err := within(t, "hover", 10*time.Second, func() error { return HoverElement(page, card) }); err != nil {
		t.Fatalf("hover: %v", err)
	}
	if err := within(t, "click", 10*time.Second, func() error { return ClickElement(page, card) }); err != nil {
		t.Fatalf("click: %v", err)
	}
	if got := pointerLog(t, page); got != "enter,click:1" {
		t.Fatalf("events after hover and click = %q, want enter,click:1", got)
	}

	err = within(t, "double-click", 10*time.Second, func() error {
		return dblClickElementWithButton(page, card, proto.InputMouseButtonLeft)
	})
	if err != nil {
		t.Fatalf("double-click: %v", err)
	}
	if got := pointerLog(t, page); !strings.HasSuffix(got, ",dblclick") {
		t.Fatalf("events after double-click = %q, want a trailing dblclick", got)
	}
}

// A real overlay is still a cover: the wait is short, the error names the
// covering element, and nothing is clicked through it.
func TestPointerPointReportsARealCoverAfterTheSettleWindow(t *testing.T) {
	if testing.Short() {
		t.Skip("requires Chrome")
	}
	page := pointerTargetPage(t)
	veiled, err := page.Element("#veiled")
	if err != nil {
		t.Fatalf("resolve button: %v", err)
	}

	start := time.Now()
	err = within(t, "pointerPoint", 15*time.Second, func() error {
		_, perr := pointerPoint(page, veiled)
		return perr
	})
	if err == nil || !strings.Contains(err.Error(), "covered by <div#veil>") {
		t.Fatalf("pointerPoint under an overlay: err = %v, want the covering element named", err)
	}
	if waited := time.Since(start); waited < pointerSettle {
		t.Fatalf("gave up after %s, before the %s settle window", waited, pointerSettle)
	}
	if got := pointerLog(t, page); got != "" {
		t.Fatalf("events = %q, want none", got)
	}

	// The wait never outlives the page deadline it runs under.
	if got := pointerBudget(nil); got != pointerSettle {
		t.Fatalf("budget without a page = %s, want %s", got, pointerSettle)
	}
	start = time.Now()
	_, err = pointerPoint(page.Timeout(500*time.Millisecond), veiled)
	if err == nil {
		t.Fatal("pointerPoint under an overlay and a short deadline: want an error")
	}
	if waited := time.Since(start); waited >= pointerSettle {
		t.Fatalf("waited %s under a 500ms page deadline", waited)
	}
}

// An overlay that goes away inside the settle window does not fail the action.
func TestPointerPointWaitsForATransientCover(t *testing.T) {
	if testing.Short() {
		t.Skip("requires Chrome")
	}
	page := pointerTargetPage(t)
	veiled, err := page.Element("#veiled")
	if err != nil {
		t.Fatalf("resolve button: %v", err)
	}
	if _, err := page.Eval(`() => { setTimeout(() => document.getElementById('veil').remove(), 500) }`); err != nil {
		t.Fatalf("schedule overlay removal: %v", err)
	}

	err = within(t, "pointerClick", 15*time.Second, func() error {
		return pointerClick(page, veiled, proto.InputMouseButtonLeft, 1)
	})
	if err != nil {
		t.Fatalf("click once the overlay is gone: %v", err)
	}
	if got := pointerLog(t, page); got != "veiled" {
		t.Fatalf("events = %q, want veiled", got)
	}
}

func TestPointerStabilityAndClipping(t *testing.T) {
	if testing.Short() {
		t.Skip("requires Chrome")
	}
	_, page := newIsolatedPage(t)
	doc := `<div style="height:40px;overflow:auto"><div style="height:120px"></div>
		<button onclick="window.log.push(event.isTrusted)">Click</button></div>
		<script>window.log = []</script>`
	if _, err := Navigate(page, dataURL(doc), "load"); err != nil {
		t.Fatal(err)
	}
	el, err := page.Element("button")
	if err != nil {
		t.Fatal(err)
	}
	defer ReleaseElement(el)
	for _, style := range []string{"visibility:hidden", "position:absolute;top:200vh", ""} {
		if _, err := el.Eval(`style => {
			this.style.cssText = style;
			if (!style) this.animate([{opacity:1}, {opacity:0.7}], {duration:1000,iterations:Infinity});
		}`, style); err != nil {
			t.Fatal(err)
		}
		if stableInViewport(page, el) {
			t.Fatalf("accepted hidden, offscreen or animating control with style %q", style)
		}
	}
	if _, err := el.Eval(`() => this.getAnimations().forEach(a => a.cancel())`); err != nil {
		t.Fatal(err)
	}
	if !stableInViewport(page, el) {
		t.Fatal("stationary box within the viewport should use the short stability check")
	}
	if err := pointerClick(page, el, proto.InputMouseButtonLeft, 1); err != nil {
		t.Fatal(err)
	}
	if got := pointerLog(t, page); got != "true" {
		t.Fatalf("click inside scroller = %q, want one trusted click", got)
	}
}

func TestPointerClickRechecksAfterHover(t *testing.T) {
	if testing.Short() {
		t.Skip("requires Chrome")
	}
	_, page := newIsolatedPage(t)
	page.MustSetDocumentContent(`<!doctype html>
		<style>button {position:absolute; left:20px; top:24px; width:140px; height:40px}</style>
		<button id="other">Other</button>
		<button id="target" onmouseenter="this.style.left='220px'">Target</button>
		<script>
			window.log = [];
			document.addEventListener('click', e => log.push(e.target.id + ':' + e.isTrusted));
		</script>`)
	el := page.MustElement("#target")
	defer ReleaseElement(el)
	if err := ClickElement(page, el); err != nil {
		t.Fatal(err)
	}
	if got := pointerLog(t, page); got != "target:true" {
		t.Fatalf("click after hover = %q, want target:true", got)
	}
}

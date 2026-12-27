package scenario

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dev-toolings/ghostchrome/internal/core/engine"
	"github.com/go-rod/rod/lib/cdp"
	"github.com/go-rod/rod/lib/defaults"
	"github.com/go-rod/rod/lib/proto"
)

// Count protocol calls only. Never record selectors, values or responses.
type probeCounter struct {
	calls, byObject atomic.Int32
}

func (c *probeCounter) Println(args ...any) {
	for _, arg := range args {
		if req, ok := arg.(*cdp.Request); ok {
			if call, ok := req.Params.(proto.RuntimeCallFunctionOn); ok {
				c.calls.Add(1)
				if !call.ReturnByValue {
					c.byObject.Add(1)
				}
			}
		}
	}
}

func TestCSSObservationBudget(t *testing.T) {
	if testing.Short() {
		t.Skip("requires an isolated Chrome")
	}
	counter := &probeCounter{}
	old := defaults.CDP
	defaults.CDP = counter
	defer func() { defaults.CDP = old }()
	b, err := engine.NewBrowserWith(engine.BrowserOpts{Headless: true, TimeoutSec: 15})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	page, err := b.Page()
	if err != nil {
		t.Fatal(err)
	}
	page.MustSetDocumentContent(`<!doctype html><button>OK</button><button>Cancel</button><input data-testid="item" value="one">`)
	p := &chromePage{page: page}
	counter.calls.Store(0)
	counter.byObject.Store(0)
	for range 5 {
		for _, check := range []Check{
			{Kind: "count", Target: "button", Value: "2"},
			{Kind: "value", Target: "testid=item", Value: "one"},
			{Kind: "hidden", Target: ".absent"},
			{Kind: "visible", Target: "button:first-child"},
		} {
			if o, err := p.Observe(t.Context(), check); err != nil || !o.Match {
				t.Fatalf("CSS observation %s: %+v %v", check.Kind, o, err)
			}
		}
	}
	t.Logf("20 assertions, %d JS calls including %d by object", counter.calls.Load(), counter.byObject.Load())
	if counter.calls.Load() != 20 || counter.byObject.Load() != 0 {
		t.Error("each CSS observation must be one atomic read by value")
	}
	if o, err := p.Observe(t.Context(), Check{Kind: "visible", Target: "button"}); !errors.Is(err, Ambiguous) || o.Match {
		t.Error("accepted a non-unique button")
	}
	if o, err := p.Observe(t.Context(), Check{Kind: "hidden", Target: "["}); !errors.Is(err, InvalidTarget) || o.Match {
		t.Error("accepted an invalid selector as hidden")
	}
}

func chromePool(t *testing.T) *Pool {
	t.Helper()
	if testing.Short() {
		t.Skip("requires an isolated Chrome")
	}
	pool := NewPool(4, "")
	t.Cleanup(pool.Close)
	return pool
}
func assertClean(t *testing.T, p *Pool) {
	t.Helper()
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.active != 0 || len(p.slots) != 0 {
		t.Fatal("outstanding scenario lease")
	}
	if p.browser == nil {
		t.Fatal("missing test browser")
	}
	contexts, err := (proto.TargetGetBrowserContexts{}).Call(p.browser.RodBrowser())
	if err != nil || len(contexts.BrowserContextIDs) != 0 {
		t.Fatalf("left a browser context: %v %v", contexts, err)
	}
}

func TestChromeOrder(t *testing.T) {
	pool := chromePool(t)
	var orders atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/orders" && r.Method == "POST" {
			orders.Add(1)
			w.WriteHeader(201)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<!DOCTYPE html><title>Order</title><input aria-label="Item">
   <button data-testid="buy" onclick="this.remove();fetch('/orders',{method:'POST'}).then(()=>setTimeout(()=>document.querySelector('output').textContent='Confirmed',80))">Buy</button>
   <output></output><a>Same</a><a>Same</a>`)
	}))
	defer srv.Close()
	c := Case{Steps: []Step{
		{Op: "navigate", URL: srv.URL, Expect: &Check{Kind: "title", Value: "Order"}},
		{Op: "fill", Target: `getByLabel("Item")`, Value: "1", Expect: &Check{Kind: "value", Target: "input", Value: "1"}},
		{Op: "click", Target: "testid=buy", Expect: &Check{Kind: "response", Method: "POST", Path: "/orders", Status: 201}},
		{Op: "expect", Expect: &Check{Kind: "text", Target: "output", Value: "Confirmed"}},
		{Op: "expect", Expect: &Check{Kind: "requests", Method: "POST", Path: "/orders", Value: "1"}},
		{Op: "expect", Expect: &Check{Kind: "count", Target: "a", Value: "2"}},
		{Op: "expect", Expect: &Check{Kind: "hidden", Target: "button"}},
		{Op: "expect", Expect: &Check{Kind: "no_console_errors"}},
	}}
	if r := pool.Run(t.Context(), c); !r.Passed || orders.Load() != 1 {
		t.Fatalf("orders=%d %+v", orders.Load(), r)
	}
	assertClean(t, pool)
	wrong := Case{Steps: []Step{
		{Op: "navigate", URL: srv.URL},
		{Op: "fill", Target: "button", Value: "text", Expect: &Check{Kind: "text", Value: "Confirmed"}},
	}}
	if r := pool.Run(t.Context(), wrong); r.Code != "invalid_target" || r.Steps[1].State != "not_sent" || orders.Load() != 1 {
		t.Fatalf("fill activated a button: orders=%d %+v", orders.Load(), r)
	}
	c.Steps[2].Target = "a"
	if r := pool.Run(t.Context(), c); r.Passed || r.Code != "ambiguous_target" || r.Steps[2].State != "not_sent" {
		t.Fatalf("ambiguity accepted: %+v", r)
	}
	c.Steps[2].Target = `getByRole("button", { name: "Buy" })`
	c.Steps[2].Expect.Status = 202
	c.Steps[2].TimeoutMS = 600
	if r := pool.Run(t.Context(), c); r.Passed || r.Code != "mismatch" || r.Steps[2].State != "failed" || orders.Load() != 2 || r.Steps[2].Observed != "201" || len(r.Evidence) != 1 {
		t.Fatalf("false success or wrong evidence: orders=%d %+v", orders.Load(), r)
	}
	assertClean(t, pool)
	pool.Reap(0)
	if pool.browser != nil {
		t.Fatal("idle Chrome retained")
	}
}

func TestCancelledFrameHandleReleased(t *testing.T) {
	if testing.Short() {
		t.Skip("requires an isolated Chrome")
	}
	b, err := engine.NewBrowserWith(engine.BrowserOpts{Headless: true, TimeoutSec: 15})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	page, err := b.Page()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := page.Eval(`() => document.body.innerHTML = '<iframe srcdoc="ready"></iframe>'`); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	driver, err := Current(page)(ctx, &Events{})
	if err != nil {
		t.Fatal(err)
	}
	if err := driver.Act(ctx, Step{Op: "frame", Target: "iframe"}); err != nil {
		_ = driver.Close()
		t.Fatal(err)
	}
	frame := driver.(*chromePage).frames[0].Context(t.Context())
	probe := `function(){ return this.tagName }`
	if out, err := frame.Eval(probe); err != nil || out.Value.Str() != "IFRAME" {
		t.Fatal("frame owner unavailable before cancellation")
	}
	cancel()
	if err := driver.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := frame.Eval(probe); err == nil {
		_ = frame.Release()
		t.Fatal("cancelled scenario retained a live frame handle on its caller's page")
	}
	if _, err := page.Eval(`() => document.title`); err != nil {
		t.Fatal("cleanup broke the caller's page")
	}
}

func TestAmbiguousCandidateEvidence(t *testing.T) {
	p := chromePool(t)
	var writes atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" {
			writes.Add(1)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<!doctype html><title>Fixture</title><output>Pending</output>
			<button data-testid="pay">Confirm</button><button data-testid="pay">Confirm</button>
			<div id="host"></div>
			<script>
			document.querySelector('#host').attachShadow({mode:'open'}).innerHTML='<button>One</button><button>Two</button>'
			document.addEventListener('click',()=>fetch('/',{method:'POST'}))
			</script>`)
	}))
	defer srv.Close()
	for _, target := range []string{"testid=pay", `getByRole("button", { name: "Confirm" })`, `getByText("Confirm")`, "shadow=#host >> button"} {
		c := Case{Steps: []Step{
			{Op: "navigate", URL: srv.URL},
			{Op: "click", Target: target, Expect: &Check{Kind: "text", Target: "output", Value: "Done"}},
		}}
		r := p.Run(t.Context(), c)
		if r.Code != "ambiguous_target" || r.Steps[1].State != "not_sent" || writes.Load() != 0 {
			t.Fatalf("ambiguous action dispatched or misclassified: %+v", r)
		}
		count := 0
		for _, element := range r.DOM {
			if element.Matched && element.Tag == "button" {
				count++
			}
		}
		if count != 2 || len(r.DOM) > 8 {
			t.Errorf("%s highlighted %d of 2 ambiguous buttons", target, count)
		}
		assertClean(t, p)
	}
}

func TestIndependentAccountsAndCancellation(t *testing.T) {
	p := chromePool(t)
	started := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		if r.URL.Path == "/started" {
			select {
			case started <- struct{}{}:
			default:
			}
			return
		}
		if r.URL.Path == "/alice" {
			fmt.Fprint(w, `<script>localStorage.name='alice';document.cookie='test=alice';fetch('/started')</script><p>Alice</p>`)
			return
		}
		fmt.Fprint(w, `<script>document.title=localStorage.name||document.cookie||'clean'</script><p>Bob</p>`)
	}))
	defer srv.Close()
	a := Case{Steps: []Step{{Op: "navigate", URL: srv.URL + "/alice"}, {Op: "expect", Expect: &Check{Kind: "text", Value: "never"}, TimeoutMS: 15000}}}
	b := Case{Steps: []Step{{Op: "navigate", URL: srv.URL + "/bob", Expect: &Check{Kind: "title", Value: "clean"}}}}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan Report, 1)
	go func() { done <- p.Run(ctx, a) }()
	select {
	case <-started:
	case r := <-done:
		t.Fatalf("first scenario returned early: %+v", r)
	case <-time.After(15 * time.Second):
		t.Fatal("first scenario did not navigate")
	}
	p.Reap(0)
	if r := p.Run(t.Context(), b); !r.Passed {
		t.Fatalf("second scenario: %+v", r)
	}
	cancel()
	if r := <-done; r.Code != "cancelled" {
		t.Fatalf("cancel: %+v", r)
	}
	assertClean(t, p)
	if r := p.Run(t.Context(), b); !r.Passed {
		t.Fatalf("subsequent scenario: %+v", r)
	}
	assertClean(t, p)
}

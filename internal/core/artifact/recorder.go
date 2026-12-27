package artifact

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"sync"
	"time"

	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/proto"
)

// RecorderOp is a single user-action op, ready to be written as JSONL.
// The schema matches the agentRequest format consumed by `ghostchrome agent`.
type RecorderOp struct {
	Op   string         `json:"op"`
	Args map[string]any `json:"args"`
}

// RecorderOpts configures a Recorder session.
type RecorderOpts struct {
	IncludeScrolls bool
	IncludeHovers  bool
	StopOnNavigate bool // stop recording after first user-triggered navigation
}

// Recorder injects a JS listener into the page, coalesces typing, and emits
// JSONL ops to w. It uses Runtime.addBinding so the JS → Go channel is
// clean (no console-log pollution).
//
// Call Start() once then either Wait() (blocks until done) or Stop().
type Recorder struct {
	page *rod.Page
	opts RecorderOpts
	w    io.Writer
	mu   sync.Mutex
	enc  *json.Encoder

	stopCDP   func()
	binding   string
	script    proto.PageScriptIdentifier
	done      chan struct{}
	closeOnce sync.Once

	// typing coalescer state
	typeTimers  map[string]*time.Timer // key: stable selector
	typePending map[string]string      // key: stable selector → accumulated text
	typeMu      sync.Mutex

	lastURL string
}

// Each recorder owns its binding even when callers share a page.
const recorderBinding = "__gcRec"

// NewRecorder creates a recorder but does not start it.
func NewRecorder(page *rod.Page, w io.Writer, opts RecorderOpts) *Recorder {
	return &Recorder{
		page:        page,
		opts:        opts,
		w:           w,
		enc:         json.NewEncoder(w),
		done:        make(chan struct{}),
		typeTimers:  map[string]*time.Timer{},
		typePending: map[string]string{},
	}
}

// Start registers the CDP binding and begins listening. Call once.
func (r *Recorder) Start() error {
	// Capture initial URL for navigation dedup.
	if info, err := r.page.Info(); err == nil && info != nil {
		r.lastURL = info.URL
	}

	r.binding = recorderBinding + rand.Text()
	if err := (proto.RuntimeAddBinding{Name: r.binding}).Call(r.page); err != nil {
		r.Stop()
		return fmt.Errorf("recorder: addBinding: %w", err)
	}

	// Inject the listener script and expose it as a page script so it survives
	// navigation (addScriptToEvaluateOnNewDocument).
	if err := r.injectListenerScript(); err != nil {
		r.Stop()
		return fmt.Errorf("recorder: inject script: %w", err)
	}

	// EachEvent returns a blocking waiter, not an unsubscribe function.
	page, cancel := r.page.WithCancel()
	initial := true
	wait := page.EachEvent(
		func(e *proto.RuntimeBindingCalled) bool {
			if e.Name != r.binding {
				return false
			}
			r.handleBinding(e.Payload)
			return false
		},
		func(e *proto.PageFrameNavigated) bool {
			if e.Frame.ParentID != "" {
				return false // ignore subframes
			}
			r.handleFrameNavigated(e.Frame.URL)
			stop := !initial && r.opts.StopOnNavigate
			initial = false
			return stop
		},
	)
	drained := make(chan struct{})
	r.stopCDP = func() {
		cancel()
		<-drained
	}
	go func() {
		wait()
		close(drained)
		r.Stop()
	}()

	return nil
}

// Stop tears down the recorder and flushes any pending typed text.
func (r *Recorder) Stop() {
	r.closeOnce.Do(func() {
		if r.stopCDP != nil {
			r.stopCDP()
		}
		r.flushAllTyping()
		if r.binding != "" {
			r.detach()
		}
		close(r.done)
	})
}

func (r *Recorder) detach() {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.page.GetContext()), 2*time.Second)
	defer cancel()
	page := r.page.Context(ctx)
	if r.script != "" {
		_ = (proto.PageRemoveScriptToEvaluateOnNewDocument{Identifier: r.script}).Call(page)
	}
	_ = (proto.RuntimeRemoveBinding{Name: r.binding}).Call(page)
	_, _ = page.Eval(`name => {
		const cleanup = window[name + '_cleanup']
		if (typeof cleanup === 'function') cleanup()
	}`, r.binding)
}

// Done returns a channel closed when the recorder stops.
func (r *Recorder) Done() <-chan struct{} {
	return r.done
}

// injectListenerScript registers a JS listener that posts events to Go via the
// CDP binding. Uses event delegation (one listener per event type on document).
func (r *Recorder) injectListenerScript() error {
	js := buildListenerJS(r.binding, r.opts.IncludeScrolls, r.opts.IncludeHovers)

	registration, err := (proto.PageAddScriptToEvaluateOnNewDocument{Source: js}).Call(r.page)
	if err != nil {
		return err
	}
	r.script = registration.Identifier
	// Rod calls the supplied function, whereas CDP expects a script.
	_, err = r.page.Eval("() => {" + js + "}")
	return err
}

// buildListenerJS returns the JS string for the injected listener.
// It is a self-contained IIFE, kept small with event delegation.
func buildListenerJS(binding string, includeScrolls, includeHovers bool) string {
	scrollListener := ""
	if includeScrolls {
		scrollListener = fmt.Sprintf(`
  document.addEventListener('scroll', function(e) {
    window[%q]('{"t":"scroll","dy":' + Math.round(window.scrollY) + '}');
  }, {capture:true, passive:true, signal:controller.signal});`, binding)
	}

	hoverListener := ""
	if includeHovers {
		hoverListener = fmt.Sprintf(`
  document.addEventListener('mouseover', function(e) {
    var el = e.target;
    var sel = gcStableSelector(el);
    if (sel) window[%q](JSON.stringify({t:'hover',sel:sel}));
  }, {capture:true, passive:true, signal:controller.signal});`, binding)
	}

	return fmt.Sprintf(`(function() {
  const name = %q, key = name + '_cleanup'
  if (window !== window.top || window[key]) return;
  const controller = new AbortController()
  const options = {capture:true, signal:controller.signal}
  const bound = window[name]
  window[key] = () => {
    controller.abort()
    if (window[name] === bound) delete window[name]
    delete window[key]
  }

  function gcStableSelector(el) {
    if (!el || el === document) return null;
    if (el.id) return '#' + el.id;
    var tag = el.tagName.toLowerCase();
    var name = el.getAttribute('name');
    if (name) return tag + '[name="' + name + '"]';
    var ph = el.getAttribute('placeholder');
    if (ph) return tag + '[placeholder="' + ph + '"]';
    var aria = el.getAttribute('aria-label');
    if (aria) return tag + '[aria-label="' + aria + '"]';
    var txt = (el.textContent || '').trim().slice(0, 40);
    if (txt) return tag + ':text("' + txt + '")';
    return tag;
  }

  function send(obj) {
    try { bound(JSON.stringify(obj)); } catch(e) {}
  }

  // Enter already replays the native activation. Recording the resulting
  // zero-detail click as another action would submit the same form twice.
  let enterDown = false;
  document.addEventListener('keyup', function(e) {
    if (e.key === 'Enter') enterDown = false;
  }, options);
  window.addEventListener('blur', function() { enterDown = false; }, {signal:controller.signal});
  document.addEventListener('click', function(e) {
    if (enterDown && e.detail === 0) return;
    var el = e.target;
    var sel = gcStableSelector(el);
    send({t:'click',sel:sel,txt:(el.textContent||'').trim().slice(0,60)});
  }, options);

  // change / input coalescing: we emit 'input' to Go, which debounces
  document.addEventListener('input', function(e) {
    var el = e.target;
    var tag = el.tagName.toLowerCase();
    if (tag !== 'input' && tag !== 'textarea') return;
    if (/^(checkbox|radio|file|hidden)$/.test(el.type)) return;
    var sel = gcStableSelector(el);
    var sensitive = el.type === 'password' ||
      /password|one-time-code|cc-|passcode|secret|token|api[-_]?key|otp/i.test([el.autocomplete,el.id,el.name].join(' '));
    send({t:'input',sel:sel,val:sensitive ? '' : el.value});
  }, options);

  // change for select elements
  document.addEventListener('change', function(e) {
    var el = e.target;
    if (el.tagName.toLowerCase() === 'select') {
      var sel = gcStableSelector(el);
      var val = el.value;
      send({t:'select',sel:sel,val:val});
    }
  }, options);

  // keydown: only meaningful keys
  var meaningfulKeys = {Enter:1,Tab:1,Escape:1};
  document.addEventListener('keydown', function(e) {
    if (!meaningfulKeys[e.key]) return;
    if (e.key === 'Enter') enterDown = true;
    send({t:'key',key:e.key});
  }, options);

  // Submit is a flush boundary. The original key or click triggers it.
  document.addEventListener('submit', function(e) {
    send({t:'submit'});
  }, options);
%s%s
})();`, binding, scrollListener, hoverListener)
}

// jsEvent is the shape posted by the JS listener via the binding.
type jsEvent struct {
	T   string `json:"t"`
	Sel string `json:"sel,omitempty"`
	Txt string `json:"txt,omitempty"`
	Val string `json:"val,omitempty"`
	Key string `json:"key,omitempty"`
	Dy  int    `json:"dy,omitempty"`
}

func (r *Recorder) handleBinding(payload string) {
	var ev jsEvent
	if err := json.Unmarshal([]byte(payload), &ev); err != nil {
		return
	}

	switch ev.T {
	case "click":
		r.flushTypingFor("") // flush any pending type before click
		r.emit(RecorderOp{Op: "click", Args: map[string]any{
			"target": ev.Sel,
			"byText": ev.Txt,
		}})

	case "input":
		r.coalesceType(ev.Sel, ev.Val)

	case "select":
		r.emit(RecorderOp{Op: "select", Args: map[string]any{
			"target": ev.Sel,
			"value":  ev.Val,
		}})

	case "key":
		r.flushTypingFor("")
		r.emit(RecorderOp{Op: "press", Args: map[string]any{
			"key": ev.Key,
		}})

	case "submit":
		r.flushTypingFor("")

	case "scroll":
		r.emit(RecorderOp{Op: "scroll_by", Args: map[string]any{
			"dy": ev.Dy,
		}})

	case "hover":
		r.emit(RecorderOp{Op: "hover", Args: map[string]any{
			"target": ev.Sel,
		}})
	}
}

func (r *Recorder) handleFrameNavigated(url string) {
	r.mu.Lock()
	last := r.lastURL
	r.mu.Unlock()

	if url == last {
		return
	}

	r.mu.Lock()
	r.lastURL = url
	r.mu.Unlock()

	r.flushAllTyping()
	r.emit(RecorderOp{Op: "navigate", Args: map[string]any{
		"url": recordingURL(url),
	}})
}

func recordingURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return ""
	}
	u.User, u.RawQuery, u.Fragment, u.ForceQuery = nil, "", "", false
	return u.String()
}

// coalesceType debounces typing events per input field.
// After 300ms of no input activity the accumulated value is emitted as a
// single `type` op. On subsequent inputs for the same field the timer resets.
func (r *Recorder) coalesceType(sel, val string) {
	r.typeMu.Lock()
	defer r.typeMu.Unlock()

	r.typePending[sel] = val

	if t, ok := r.typeTimers[sel]; ok {
		t.Stop()
	}
	var timer *time.Timer
	timer = time.AfterFunc(300*time.Millisecond, func() {
		r.typeMu.Lock()
		defer r.typeMu.Unlock()
		if r.typeTimers[sel] == timer {
			r.emitType(sel)
		}
	})
	r.typeTimers[sel] = timer
}

// flushTypingFor emits the pending type op for sel and removes its timer.
// If sel is empty it flushes all pending.
func (r *Recorder) flushTypingFor(sel string) {
	r.typeMu.Lock()
	defer r.typeMu.Unlock()

	if sel == "" {
		for k := range r.typePending {
			r.emitType(k)
		}
		return
	}
	r.emitType(sel)
}

func (r *Recorder) flushAllTyping() {
	r.typeMu.Lock()
	defer r.typeMu.Unlock()

	for k := range r.typePending {
		r.emitType(k)
	}
}

// emitType emits a type op and removes the pending entry. Must be called
// with typeMu held.
func (r *Recorder) emitType(sel string) {
	val, ok := r.typePending[sel]
	if !ok {
		return
	}
	delete(r.typePending, sel)
	if t, ok := r.typeTimers[sel]; ok {
		t.Stop()
		delete(r.typeTimers, sel)
	}
	r.emit(RecorderOp{Op: "type", Args: map[string]any{
		"target": sel,
		"text":   val,
	}})
}

func (r *Recorder) emit(op RecorderOp) {
	r.mu.Lock()
	defer r.mu.Unlock()
	_ = r.enc.Encode(op)
}

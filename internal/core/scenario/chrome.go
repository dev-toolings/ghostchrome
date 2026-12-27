package scenario

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/dev-toolings/ghostchrome/internal/core/engine"
	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/proto"
)

type chromePage struct {
	page     *rod.Page
	top      *rod.Page
	opener   *rod.Page
	frames   []*rod.Element
	events   *Events
	lifetime context.Context
	owner    *rod.Browser
	id       proto.BrowserBrowserContextID
	stop     func()
	release  func()
}

// Context creation must finish even if the request is cancelled while CDP is
// replying. Otherwise the server cannot know which context to dispose.
func openChrome(ctx context.Context, b *rod.Browser, events *Events) (*chromePage, error) {
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	setup := b.Timeout(5 * time.Second)
	defer setup.CancelTimeout()
	c, err := (proto.TargetCreateBrowserContext{DisposeOnDetach: true}).Call(setup)
	if err != nil {
		return nil, err
	}
	p := &chromePage{owner: b, id: c.BrowserContextID}
	target, err := (proto.TargetCreateTarget{BrowserContextID: p.id, URL: "about:blank", Background: true}).Call(setup)
	if err == nil {
		// Keep the owning browser identity so the existing session cleanup and
		// popup watcher see every detach, including self-closing popups.
		p.page, err = b.PageFromTarget(target.TargetID)
	}
	if err == nil {
		p.top, p.events, p.lifetime = p.page, events, ctx
		err = p.listen(ctx, events)
	}
	if err != nil {
		return nil, errors.Join(err, p.Close())
	}
	return p, nil
}

func Current(page *rod.Page) Open {
	return func(ctx context.Context, events *Events) (Page, error) {
		p := &chromePage{page: page, top: page, events: events, lifetime: ctx}
		if events.Network {
			info, err := page.Context(ctx).Info()
			if err != nil {
				return nil, err
			}
			events.origin = origin(info.URL)
		}
		if err := p.listen(ctx, events); err != nil {
			return nil, err
		}
		return p, nil
	}
}

func (p *chromePage) listen(ctx context.Context, e *Events) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	var callbacks []any
	if e.Network {
		callbacks = append(callbacks,
			func(r *proto.NetworkRequestWillBeSent) {
				if r.Request != nil {
					e.Request(string(r.RequestID), r.Request.Method, r.Request.URL)
				}
			},
			func(r *proto.NetworkResponseReceived) {
				if r.Response != nil {
					e.Response(string(r.RequestID), r.Response.Status)
				}
			},
			func(r *proto.NetworkLoadingFailed) { e.Response(string(r.RequestID), -1) })
	}
	if e.Console {
		callbacks = append(callbacks,
			func(v *proto.RuntimeConsoleAPICalled) {
				if v.Type == proto.RuntimeConsoleAPICalledTypeError {
					e.ConsoleError()
				}
			},
			func(*proto.RuntimeExceptionThrown) { e.ConsoleError() })
	}
	if len(callbacks) == 0 {
		return nil
	}
	watch, cancel := context.WithCancel(ctx)
	wait := p.page.Context(watch).EachEvent(callbacks...)
	done := make(chan struct{})
	go func() {
		defer close(done)
		wait()
		if watch.Err() == nil {
			e.mu.Lock()
			e.disconnected = true
			e.mu.Unlock()
		}
	}()
	p.stop = func() { cancel(); <-done }
	return nil
}

func (p *chromePage) Close() error {
	p.leaveFrames()
	if p.release != nil {
		defer p.release()
	}
	if p.stop != nil {
		p.stop()
	}
	if p.owner == nil {
		return nil
	}
	b := p.owner.Timeout(5 * time.Second)
	defer b.CancelTimeout()
	return (proto.TargetDisposeBrowserContext{BrowserContextID: p.id}).Call(b)
}

func cssTarget(t string) string {
	if s, ok := strings.CutPrefix(t, "testid="); ok {
		quoted, _ := json.Marshal(s)
		return "[data-testid=" + string(quoted) + "]"
	}
	return t
}

func semantic(t string) bool {
	t = strings.TrimSpace(t)
	return strings.HasPrefix(t, "getBy") || strings.HasPrefix(t, "page.getBy")
}

func validLocator(t string) bool {
	loc, matched, err := engine.ParseLocator(t)
	return matched && err == nil && strings.TrimSpace(loc.Role+loc.Label+loc.Text) != ""
}

func findChrome(page *rod.Page, target string) (rod.Elements, error) {
	var els rod.Elements
	var err error
	if semantic(target) {
		loc, matched, parseErr := engine.ParseLocator(target)
		if !matched || parseErr != nil {
			return nil, InvalidTarget
		}
		els, err = engine.LocatorElements(page, loc)
	} else if host, child, ok := shadowTarget(target); ok {
		parent, n, e := lookup(page, host)
		if e != nil {
			return nil, e
		}
		if n > 1 {
			return nil, Ambiguous
		}
		if n == 0 {
			return nil, NotReady
		}
		defer engine.ReleaseElement(parent)
		root, e := parent.ShadowRoot()
		if e != nil {
			return nil, NotReady
		}
		defer engine.ReleaseElement(root)
		els, err = engine.CSSElements(page, root, cssTarget(child))
	} else {
		els, err = engine.CSSElements(page, nil, cssTarget(target))
	}
	if err != nil {
		return nil, InvalidTarget
	}
	return els, nil
}

func lookup(page *rod.Page, target string) (*rod.Element, int, error) {
	els, err := findChrome(page, target)
	if err != nil {
		return nil, 0, err
	}
	if len(els) == 1 {
		return els[0], 1, nil
	}
	for _, el := range els {
		engine.ReleaseElement(el)
	}
	return nil, len(els), nil
}

func (p *chromePage) Act(ctx context.Context, s Step) error {
	page := p.page.Context(ctx)
	switch s.Op {
	case "top":
		p.leaveFrames()
		return nil
	case "popup", "opener":
		return p.switchWindow(ctx, s.Op)
	case "navigate":
		p.leaveFrames()
		if err := engine.ActivePolicy.AllowURL(s.URL); err != nil {
			return Denied
		}
		_, err := engine.Navigate(p.page.Context(ctx), s.URL, "domcontentloaded")
		return err
	case "press":
		return engine.PressKey(page, s.Value, "", nil)
	}
	var target *rod.Element
	err := poll(ctx, func() (bool, error) {
		el, n, err := lookup(page, s.Target)
		if errors.Is(err, NotReady) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if n > 1 {
			return false, Ambiguous
		}
		if n == 0 {
			return false, nil
		}
		if s.Op == "fill" || s.Op == "upload" || s.Op == "select" {
			state, err := el.Eval(inputStateJS, s.Op)
			if err != nil || state.Value.Str() != "ready" {
				engine.ReleaseElement(el)
				if err != nil {
					return false, err
				}
				if state.Value.Str() == "invalid" {
					return false, InvalidTarget
				}
				return false, nil
			}
		}
		target = el
		return true, nil
	})
	if err != nil {
		if ctx.Err() != nil {
			return NotReady
		}
		return err
	}
	if s.Op == "frame" {
		// The frame owner supplies geometry for later steps. Keep its remote
		// handle until we return to the top page or dispose the test.
		owner := target.Context(p.lifetime)
		child, err := engine.FramePage(owner)
		if err != nil {
			engine.ReleaseElement(owner)
			return InvalidTarget
		}
		p.frames = append(p.frames, owner)
		p.page = child.Context(p.lifetime)
		return nil
	}
	defer engine.ReleaseElement(target)
	switch s.Op {
	case "upload":
		if err := engine.ActivePolicy.AllowAction("upload"); err != nil {
			return Denied
		}
		return target.SetFiles([]string{s.Value})
	case "click":
		return engine.ClickElement(page, target)
	case "fill":
		if err := target.SelectAllText(); err != nil {
			return err
		}
		focus, err := target.Eval(`function(){ return this.isConnected && this.getRootNode().activeElement === this }`)
		if err != nil {
			return err
		}
		if !focus.Value.Bool() {
			return NotReady
		}
		return page.InsertText(s.Value)
	case "hover":
		return engine.HoverElement(page, target)
	case "select":
		// Recordings contain the option value, not its display label. Resolve
		// and select in one turn so a reordered list cannot change the choice.
		result, err := target.Eval(`function(value) {
			const options = Array.from(this.options || []).filter(o => o.value === value)
			if (options.length !== 1) return options.length
			if (this.matches(':disabled') || options[0].matches(':disabled')) return 0
			this.selectedIndex = options[0].index
			this.dispatchEvent(new Event('input',{bubbles:true}))
			this.dispatchEvent(new Event('change',{bubbles:true}))
			return 1
		}`, s.Value)
		if err != nil {
			return err
		}
		switch result.Value.Int() {
		case 0:
			return NotReady
		case 1:
			return nil
		default:
			return Ambiguous
		}
	}
	return Unsupported
}

func (p *chromePage) Observe(ctx context.Context, c Check) (Observation, error) {
	page := p.page.Context(ctx)
	var obj *proto.RuntimeRemoteObject
	var err error
	if c.Target == "" {
		obj, err = page.Eval(probeJS, c.Kind, c.Value)
	} else {
		var el *rod.Element
		var n int
		if _, _, shadow := shadowTarget(c.Target); !shadow && !semantic(c.Target) {
			obj, err = page.Eval(cssProbeJS, cssTarget(c.Target), c.Kind, c.Value)
			if err != nil {
				return Observation{}, err
			}
			n = obj.Value.Get("n").Int()
			if n < 0 {
				return Observation{}, InvalidTarget
			}
		} else {
			el, n, err = lookup(page, c.Target)
			if errors.Is(err, NotReady) {
				return Observation{false, "missing shadow host"}, nil
			}
			if err != nil {
				return Observation{}, err
			}
			if el != nil {
				defer engine.ReleaseElement(el)
			}
		}
		if c.Kind == "count" {
			return Observation{strconv.Itoa(n) == c.Value, strconv.Itoa(n)}, nil
		}
		if n > 1 {
			return Observation{false, strconv.Itoa(n) + " matches"}, Ambiguous
		}
		if n == 0 {
			return Observation{c.Kind == "hidden", "absent"}, nil
		}
		if el != nil {
			obj, err = el.Eval(probeJS, c.Kind, c.Value)
		}
	}
	if err != nil {
		return Observation{}, err
	}
	return Observation{Match: obj.Value.Get("match").Bool(), Actual: obj.Value.Get("actual").Str()}, nil
}

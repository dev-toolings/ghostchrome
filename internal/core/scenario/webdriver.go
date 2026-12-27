package scenario

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/dev-toolings/ghostchrome/internal/core/engine"
)

const elementID = "element-6066-11e4-a52e-4f735466cecf"

type webElement map[string]string

type wdPage struct {
	client   *http.Client
	endpoint string
	opener   string
	stop     func()
}

func loopback(raw, scheme string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != scheme || u.User != nil || u.Port() == "" || u.RawQuery != "" || u.Fragment != "" || (!net.ParseIP(u.Hostname()).IsLoopback() && u.Hostname() != "localhost") {
		return nil, errors.New("expected a loopback driver URL with an explicit port")
	}
	return u, nil
}

// WebDriver connects to an operator-supplied local service. A test owns only
// the newly created session. The driver service itself always stays running.
func WebDriver(name, endpoint string) (Executor, error) {
	u, err := loopback(endpoint, "http")
	if err != nil {
		return nil, err
	}
	if u.Path != "" && u.Path != "/" {
		return nil, errors.New("expected the WebDriver service root")
	}
	browser := ""
	switch name {
	case "firefox":
		browser = "firefox"
	case "webkit":
		browser = "MiniBrowser"
	default:
		return nil, Unsupported
	}
	return func(ctx context.Context, c Case) Report {
		return Run(ctx, c, func(ctx context.Context, e *Events) (Page, error) {
			var session struct {
				ID   string `json:"sessionId"`
				Caps struct {
					Browser string `json:"browserName"`
					WS      string `json:"webSocketUrl"`
				} `json:"capabilities"`
			}
			capabilities := map[string]any{"browserName": browser}
			if e.Network || e.Console {
				// Negotiate this instead of assuming every version has BiDi.
				capabilities["webSocketUrl"] = true
			}
			p := &wdPage{endpoint: strings.TrimRight(endpoint, "/") + "/session", client: &http.Client{
				Transport:     &http.Transport{MaxIdleConnsPerHost: 2, IdleConnTimeout: 5 * time.Second},
				CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
			}}
			// Collect the new ID even when cancellation races session creation.
			setup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 25*time.Second)
			defer cancel()
			payload := map[string]any{"capabilities": map[string]any{"alwaysMatch": capabilities}}
			if err := p.call(setup, "POST", "", payload, &session); err != nil || session.ID == "" {
				p.client.CloseIdleConnections()
				if errors.Is(err, Unsupported) {
					return nil, Unsupported
				}
				return nil, errors.New("could not start a dedicated WebDriver session")
			}
			p.endpoint += "/" + url.PathEscape(session.ID)
			if session.Caps.Browser != browser {
				return nil, errors.Join(Unsupported, p.Close())
			}
			if err := ctx.Err(); err != nil {
				return nil, errors.Join(err, p.Close())
			}
			if e.Network || e.Console {
				stop, err := subscribeBiDi(ctx, session.Caps.WS, e)
				if err != nil {
					return nil, errors.Join(err, p.Close())
				}
				p.stop = stop
			}
			return p, nil
		})
	}, nil
}

func (p *wdPage) Close() error {
	if p.stop != nil {
		p.stop()
	}
	defer p.client.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return p.call(ctx, "DELETE", "", nil, nil)
}

func (p *wdPage) call(ctx context.Context, method, path string, payload, out any) error {
	var body io.Reader
	if payload != nil {
		b, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, p.endpoint+path, body)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := p.client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	var envelope struct {
		Value json.RawMessage `json:"value"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 2<<20)).Decode(&envelope); err != nil {
		return err
	}
	if res.StatusCode != http.StatusOK {
		var failure struct {
			Error   string `json:"error"`
			Message string `json:"message"`
		}
		_ = json.Unmarshal(envelope.Value, &failure)
		switch failure.Error {
		case "invalid selector":
			return InvalidTarget
		case "unknown command", "unsupported operation":
			return Unsupported
		case "session not created":
			if strings.Contains(strings.ToLower(failure.Message), "match capabilities") {
				return Unsupported
			}
		}
		return errors.New("WebDriver command failed")
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(envelope.Value, out)
}
func (p *wdPage) script(ctx context.Context, js string, out any, args ...any) error {
	return p.call(ctx, "POST", "/execute/sync", map[string]any{"script": js, "args": args}, out)
}
func elementPath(el webElement) string { return "/element/" + url.PathEscape(el[elementID]) }

func (p *wdPage) find(ctx context.Context, t string) ([]webElement, error) {
	if host, child, ok := shadowTarget(t); ok {
		els, err := p.find(ctx, host)
		if err != nil {
			return nil, err
		}
		if len(els) > 1 {
			return nil, Ambiguous
		}
		if len(els) == 0 {
			return nil, NotReady
		}
		var nested []webElement
		err = p.script(ctx, `const root=arguments[0].shadowRoot;return root ? Array.from(root.querySelectorAll(arguments[1])) : null`, &nested, els[0], cssTarget(child))
		if err == nil && nested == nil {
			return nil, NotReady
		}
		return nested, err
	}
	strategy, selector := "css selector", cssTarget(t)
	loc, matched, err := engine.ParseLocator(t)
	if err != nil || semantic(t) && !matched {
		return nil, InvalidTarget
	}
	if matched {
		if loc.Text != "" {
			strategy, selector = "xpath", engine.TextLocatorXPath(loc.Text)
		} else {
			selector = "button,input,textarea,select,option,a[href],summary,[role],[contenteditable],h1,h2,h3,h4,h5,h6,dialog,progress,meter"
		}
	}
	var els []webElement
	if err := p.call(ctx, "POST", "/elements", map[string]string{"using": strategy, "value": selector}, &els); err != nil {
		return nil, err
	}
	if !matched {
		return els, nil
	}
	var filtered []webElement
	for _, el := range els {
		var visible bool
		if err := p.script(ctx, "return ("+probeJS+").call(arguments[0],'visible','').match", &visible, el); err != nil {
			return nil, err
		}
		if !visible {
			continue
		}
		if loc.Text == "" {
			var role, label string
			if err := p.call(ctx, "GET", elementPath(el)+"/computedrole", nil, &role); err != nil {
				return nil, err
			}
			if loc.Role != "" && !strings.EqualFold(loc.Role, role) {
				continue
			}
			if loc.Label != "" && !isField(role) {
				continue
			}
			if err := p.call(ctx, "GET", elementPath(el)+"/computedlabel", nil, &label); err != nil {
				return nil, err
			}
			if !strings.Contains(strings.ToLower(label), strings.ToLower(loc.Name+loc.Label)) {
				continue
			}
		}
		filtered = append(filtered, el)
	}
	return filtered, nil
}

func isField(role string) bool {
	switch role {
	case "textbox", "combobox", "checkbox", "radio", "switch", "spinbutton", "slider", "searchbox", "listbox", "button":
		return true
	}
	return false
}

func (p *wdPage) Act(ctx context.Context, s Step) error {
	switch s.Op {
	case "top":
		return p.call(ctx, "POST", "/frame", map[string]any{"id": nil}, nil)
	case "popup", "opener":
		return p.switchWindow(ctx, s.Op)
	case "navigate":
		if err := engine.ActivePolicy.AllowURL(s.URL); err != nil {
			return Denied
		}
		return p.call(ctx, "POST", "/url", map[string]string{"url": s.URL}, nil)
	case "press":
		key := map[string]string{"Enter": "\ue007", "Tab": "\ue004", "Escape": "\ue00c", "Space": "\ue00d", "ArrowLeft": "\ue012", "ArrowRight": "\ue014", "ArrowUp": "\ue013", "ArrowDown": "\ue015"}[s.Value]
		return p.actions(ctx, "key", []any{map[string]string{"type": "keyDown", "value": key}, map[string]string{"type": "keyUp", "value": key}})
	}
	var target webElement
	if err := poll(ctx, func() (bool, error) {
		els, err := p.find(ctx, s.Target)
		if errors.Is(err, NotReady) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if len(els) > 1 {
			return false, Ambiguous
		}
		if len(els) == 0 {
			return false, nil
		}
		target = els[0]
		var state string
		err = p.script(ctx, "return ("+inputStateJS+").call(arguments[0],arguments[1])", &state, target, s.Op)
		if err != nil {
			return false, err
		}
		if state == "invalid" {
			return false, InvalidTarget
		}
		return state == "ready", nil
	}); err != nil {
		if ctx.Err() != nil {
			return NotReady
		}
		return err
	}
	path := elementPath(target)
	switch s.Op {
	case "frame":
		return p.call(ctx, "POST", "/frame", map[string]any{"id": target}, nil)
	case "upload":
		if err := engine.ActivePolicy.AllowAction("upload"); err != nil {
			return Denied
		}
		return p.call(ctx, "POST", path+"/value", map[string]string{"text": s.Value}, nil)
	case "click":
		return p.call(ctx, "POST", path+"/click", struct{}{}, nil)
	case "fill":
		if err := p.call(ctx, "POST", path+"/clear", struct{}{}, nil); err != nil {
			return err
		}
		if s.Value == "" {
			return nil
		}
		return p.call(ctx, "POST", path+"/value", map[string]string{"text": s.Value}, nil)
	case "hover":
		return p.actions(ctx, "pointer", []any{map[string]any{"type": "pointerMove", "origin": target, "x": 0, "y": 0, "duration": 0}})
	case "select":
		var options []webElement
		if err := p.script(ctx, `return Array.from(arguments[0].options||[]).filter(o=>o.value===arguments[1])`, &options, target, s.Value); err != nil {
			return err
		}
		if len(options) > 1 {
			return Ambiguous
		}
		if len(options) == 0 {
			return NotReady
		}
		return p.call(ctx, "POST", elementPath(options[0])+"/click", struct{}{}, nil)
	}
	return Unsupported
}

func (p *wdPage) actions(ctx context.Context, kind string, actions []any) error {
	return p.call(ctx, "POST", "/actions", map[string]any{"actions": []any{map[string]any{"type": kind, "id": "scenario", "actions": actions}}}, nil)
}

func (p *wdPage) Observe(ctx context.Context, c Check) (Observation, error) {
	var target webElement
	if c.Target != "" {
		els, err := p.find(ctx, c.Target)
		if errors.Is(err, NotReady) {
			return Observation{false, "missing shadow host"}, nil
		}
		if err != nil {
			return Observation{}, err
		}
		n := len(els)
		if c.Kind == "count" {
			return Observation{strconv.Itoa(n) == c.Value, strconv.Itoa(n)}, nil
		}
		if n == 0 {
			return Observation{c.Kind == "hidden", "absent"}, nil
		}
		if n > 1 {
			return Observation{false, fmt.Sprint(n, " matches")}, Ambiguous
		}
		target = els[0]
	}
	var obs Observation
	err := p.script(ctx, "return ("+probeJS+").call(arguments[0],arguments[1],arguments[2])", &obs, target, c.Kind, c.Value)
	return obs, err
}

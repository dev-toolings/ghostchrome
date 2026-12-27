// Package scenario runs bounded, verified browser actions. Drivers dispatch an
// action once. Only read-only checks may be retried after that boundary.
package scenario

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
	MaxSteps     = 64
	MaxCaseBytes = 256 << 10
)

type Case struct {
	Name      string `json:"name,omitempty"`
	Steps     []Step `json:"steps"`
	TimeoutMS int    `json:"timeout_ms,omitempty"`
	Current   bool   `json:"current,omitempty"`
}

type Step struct {
	Op        string `json:"op"`
	URL       string `json:"url,omitempty"`
	Target    string `json:"target,omitempty"`
	Value     string `json:"value,omitempty"`
	Expect    *Check `json:"expect,omitempty"`
	TimeoutMS int    `json:"timeout_ms,omitempty"`
}

type Check struct {
	Kind   string `json:"kind"`
	Target string `json:"target,omitempty"`
	Value  string `json:"value,omitempty"`
	Method string `json:"method,omitempty"`
	Path   string `json:"path,omitempty"`
	Status int    `json:"status,omitempty"`
}

type Report struct {
	Passed        bool      `json:"passed"`
	Code          string    `json:"code,omitempty"`
	Hint          string    `json:"hint,omitempty"`
	Steps         []Outcome `json:"steps"`
	DurationMS    int64     `json:"duration_ms"`
	Evidence      []Event   `json:"evidence,omitempty"`
	DOM           []Element `json:"dom,omitempty"`
	CleanupFailed bool      `json:"cleanup_failed,omitempty"`
}
type Outcome struct {
	Op         string `json:"op"`
	State      string `json:"state"`
	Check      string `json:"check,omitempty"`
	Expected   string `json:"expected,omitempty"`
	Observed   string `json:"observed,omitempty"`
	DurationMS int64  `json:"duration_ms"`
}
type Observation struct {
	Match  bool
	Actual string
}

// A driver only returns a code explicitly classified as safe to expose.
// Arbitrary CDP errors can contain page text, input values or full URLs.
type Failure string

func (e Failure) Error() string { return string(e) }

const (
	Ambiguous     Failure = "ambiguous_target"
	InvalidTarget Failure = "invalid_target"
	NotReady      Failure = "target_not_ready"
	Denied        Failure = "policy_denied"
	Unsupported   Failure = "unsupported"
	Mismatch      Failure = "mismatch"
	Lost          Failure = "connection_lost"
	Overflow      Failure = "event_overflow"
)

type Page interface {
	Act(context.Context, Step) error
	Observe(context.Context, Check) (Observation, error)
	Close() error
}
type Open func(context.Context, *Events) (Page, error)

func Decode(raw []byte) (Case, error) {
	return decode(raw, nil)
}

func decode(raw []byte, data map[string]string) (Case, error) {
	var c Case
	if len(raw) > MaxCaseBytes {
		return c, errors.New("scenario exceeds 256 KiB")
	}
	// Only the wire representation needs presence information. An explicit
	// empty string clears a field. Omission or null must never authorize it.
	var input struct {
		Case
		Steps []struct {
			Step
			Value  *string `json:"value"`
			Expect *struct {
				Check
				Value *string `json:"value"`
			} `json:"expect"`
		} `json:"steps"`
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if d.Decode(&input) != nil || d.Decode(new(any)) != io.EOF {
		return c, errors.New("invalid scenario JSON or unknown field")
	}
	if len(input.Steps) > MaxSteps {
		return c, errors.New("expected 1 to 64 steps")
	}
	c = input.Case
	c.Steps = make([]Step, len(input.Steps))
	for i := range input.Steps {
		wire := &input.Steps[i]
		s := &c.Steps[i]
		*s = wire.Step
		if wire.Value != nil {
			s.Value = *wire.Value
		} else if s.Op == "fill" || s.Op == "select" {
			return c, fmt.Errorf("step %d: missing string value", i+1)
		}
		fields := []*string{&s.URL, &s.Value, &s.Target}
		if check := wire.Expect; check != nil {
			s.Expect = &check.Check
			if check.Value != nil {
				s.Expect.Value = *check.Value
			} else if s.Expect.Kind == "value" {
				return c, fmt.Errorf("step %d: missing expected string value", i+1)
			}
			fields = append(fields, &s.Expect.Target, &s.Expect.Value)
		}
		for _, field := range fields {
			if key, ok := strings.CutPrefix(*field, "{{"); ok && strings.HasSuffix(key, "}}") {
				value, exists := data[strings.TrimSuffix(key, "}}")]
				if !exists || len(value) > 65536 {
					return c, fmt.Errorf("step %d: missing or oversized test parameter", i+1)
				}
				*field = value
			}
		}
	}
	return c, c.Validate()
}

func (c Case) Validate() error {
	if len(c.Steps) < 1 || len(c.Steps) > MaxSteps {
		return errors.New("expected 1 to 64 steps")
	}
	if len(c.Name) > 128 || c.TimeoutMS < 0 || c.TimeoutMS > 120000 {
		return errors.New("invalid scenario name or timeout_ms")
	}
	if !c.Current && c.Steps[0].Op != "navigate" {
		return errors.New("isolated scenarios must start with navigate")
	}
	for i, s := range c.Steps {
		if c.Current && (s.Op == "popup" || s.Op == "opener") {
			return errors.New("popup switching requires an isolated scenario")
		}
		if err := s.validate(); err != nil {
			return fmt.Errorf("step %d: %w", i+1, err)
		}
	}
	if c.Steps[len(c.Steps)-1].Expect == nil {
		return errors.New("last step must prove an expectation")
	}
	return nil
}

func validTarget(t string) bool {
	if strings.TrimSpace(t) != t {
		return false
	}
	if t == "" || len(t) > 2048 || strings.HasPrefix(t, "@") || strings.HasPrefix(t, "testid=") && len(t) == 7 {
		return false
	}
	if _, err := strconv.Atoi(t); err == nil {
		return false
	}
	if semantic(t) && !validLocator(t) {
		return false
	}
	if strings.HasPrefix(t, "e") {
		if _, err := strconv.Atoi(t[1:]); err == nil {
			return false
		}
	}
	if strings.HasPrefix(t, "shadow=") {
		host, child, ok := shadowTarget(t)
		return ok && host != "" && child != "" && !strings.Contains(child, " >> ") &&
			!strings.HasPrefix(host, "shadow=") && !strings.HasPrefix(child, "shadow=") &&
			!semantic(host) && !semantic(child) && validTarget(host) && validTarget(child)
	}
	return true
}

func shadowTarget(t string) (string, string, bool) {
	rest, ok := strings.CutPrefix(t, "shadow=")
	if !ok {
		return "", "", false
	}
	return strings.Cut(rest, " >> ")
}

func (s Step) validate() error {
	if s.TimeoutMS < 0 || s.TimeoutMS > 30000 || len(s.Value) > 65536 {
		return errors.New("invalid timeout_ms or oversized value")
	}
	if s.Op != "navigate" && s.URL != "" || s.Op != "fill" && s.Op != "select" && s.Op != "press" && s.Op != "upload" && s.Value != "" {
		return errors.New("unexpected url or value")
	}
	switch s.Op {
	case "navigate":
		u, err := url.Parse(s.URL)
		if err != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || len(s.URL) > 8192 || s.Target != "" {
			return errors.New("expected an absolute HTTP(S) URL without credentials")
		}
	case "click", "fill", "select", "hover", "frame", "upload":
		if !validTarget(s.Target) {
			return errors.New("expected a durable, unique target")
		}
		if s.Op == "upload" && (!filepath.IsAbs(s.Value) || strings.ContainsAny(s.Value, "\r\n\x00")) {
			return errors.New("upload requires one absolute file path")
		}
	case "popup", "opener", "top":
		if s.Target != "" {
			return errors.New("unexpected target")
		}
	case "press":
		if s.Target != "" || !ValidKey(s.Value) {
			return errors.New("expected Enter, Tab, Escape, Space or an arrow key on the focused element")
		}
	case "expect":
		if s.Expect == nil || s.Target != "" {
			return errors.New("expected a nested expect object")
		}
	default:
		return errors.New("unsupported op")
	}
	if s.Expect != nil {
		return s.Expect.validate()
	}
	return nil
}

// ValidKey restricts recordings and direct input to the cross-driver set.
func ValidKey(k string) bool {
	switch k {
	case "Enter", "Tab", "Escape", "Space", "ArrowLeft", "ArrowRight", "ArrowUp", "ArrowDown":
		return true
	}
	return false
}

func (c Check) validate() error {
	if c.Target != "" && !validTarget(c.Target) || len(c.Value) > 65536 {
		return errors.New("invalid assertion target or value")
	}
	if c.Kind == "response" || c.Kind == "requests" {
		if !strings.HasPrefix(c.Path, "/") || len(c.Path) > 2048 || strings.ContainsAny(c.Path, "?#") || c.Method == "" || c.Method != strings.ToUpper(c.Method) || len(c.Method) > 16 || c.Target != "" {
			return errors.New("network check needs uppercase method and exact path")
		}
	} else if c.Method != "" || c.Path != "" || c.Status != 0 {
		return errors.New("network fields require response or requests")
	}
	switch c.Kind {
	case "response":
		if c.Status < 100 || c.Status > 599 || c.Value != "" {
			return errors.New("response needs method, exact path and status")
		}
	case "count", "requests":
		n, err := strconv.Atoi(c.Value)
		if (c.Kind == "count" && !validTarget(c.Target)) || c.Status != 0 || err != nil || n < 0 || strconv.Itoa(n) != c.Value {
			return errors.New("count needs a nonnegative integer string and a matching target or request")
		}
	case "visible", "hidden", "enabled", "checked":
		if !validTarget(c.Target) || c.Value != "" {
			return errors.New("state needs a target only")
		}
	case "value":
		if !validTarget(c.Target) {
			return errors.New("value needs a target")
		}
	case "text", "exact_text":
		if strings.TrimSpace(c.Value) == "" {
			return errors.New("expected non-empty text")
		}
	case "title", "url":
		if c.Target != "" || c.Value == "" {
			return errors.New("expected a non-empty page value")
		}
	case "no_console_errors":
		if c.Target != "" || c.Value != "" {
			return errors.New("no_console_errors takes no arguments")
		}
	default:
		return errors.New("unsupported expectation")
	}
	return nil
}

func budget(ms, fallback int) time.Duration {
	if ms == 0 {
		ms = fallback
	}
	return time.Duration(ms) * time.Millisecond
}
func code(err error) string {
	var f Failure
	switch {
	case errors.As(err, &f):
		return string(f)
	case errors.Is(err, context.Canceled):
		return "cancelled"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	default:
		return "driver_error"
	}
}

// Run validates the entire program before opening a page. A close failure
// invalidates a pass. The caller never needs to own an individual test tab.
func Run(parent context.Context, c Case, open Open) (report Report) {
	start := time.Now()
	report.Steps = make([]Outcome, 0, len(c.Steps))
	defer func() {
		report.DurationMS = time.Since(start).Milliseconds()
		if !report.Passed {
			report.Hint = recovery(report)
		}
	}()
	if c.Validate() != nil {
		report.Code = "invalid_scenario"
		return
	}
	ctx, cancel := context.WithTimeout(parent, budget(c.TimeoutMS, 30000))
	defer cancel()
	if ctx.Err() != nil {
		report.Code = code(ctx.Err())
		return
	}
	events := newEvents(c)
	page, err := open(ctx, events)
	if err != nil {
		report.Code = code(err)
		return
	}
	defer func() {
		if err := page.Close(); err != nil {
			report.Passed = false
			report.CleanupFailed = true
			if report.Code == "" {
				report.Code = "cleanup_failed"
			}
		}
		if !report.Passed {
			report.Evidence = events.evidence()
		}
	}()
	for i, s := range c.Steps {
		stepCtx, stop := context.WithTimeout(ctx, budget(s.TimeoutMS, 5000))
		events.begin(i)
		out, err := execute(stepCtx, page, s, events)
		stop()
		report.Steps = append(report.Steps, out)
		if err != nil {
			report.Code = code(err)
			target := s.Target
			if out.Check != "" && s.Expect != nil && s.Expect.Target != "" {
				target = s.Expect.Target
			}
			report.DOM = inspectFailure(ctx, page, target)
			return
		}
	}
	report.Passed = true
	return
}

func recovery(r Report) string {
	if n := len(r.Steps); n > 0 && r.Steps[n-1].State == "unknown" {
		return "Inspect persisted state before another action. Delivery is uncertain."
	}
	switch r.Code {
	case string(Ambiguous):
		return "Narrow the selector to one visible target using role, label or test ID."
	case string(InvalidTarget), string(NotReady):
		return "Check the selector, frame and current document."
	case string(Unsupported):
		return "Check the requested driver's capabilities."
	case "timeout", string(Mismatch):
		return "Check the last observation and server state before repeating an action."
	case "cleanup_failed":
		return "Check the dedicated session for resources that could not be released."
	}
	return ""
}

func execute(ctx context.Context, p Page, s Step, events *Events) (out Outcome, err error) {
	start := time.Now()
	defer func() { out.DurationMS = time.Since(start).Milliseconds() }()
	out.Op = s.Op
	out.State = "not_sent"
	if ctx.Err() != nil {
		return out, ctx.Err()
	}
	if s.Op != "expect" {
		err = p.Act(ctx, s)
		if err != nil {
			var f Failure
			if !errors.As(err, &f) {
				out.State = "unknown"
			}
			if ctx.Err() != nil {
				return out, ctx.Err()
			}
			return out, err
		}
		out.State = "sent"
		if ctx.Err() != nil {
			out.State = "unknown"
			return out, ctx.Err()
		}
	}
	if s.Expect == nil {
		return out, nil
	}
	check := *s.Expect
	out.Check = check.Kind
	out.State = "failed"
	var obs Observation
	err = poll(ctx, func() (bool, error) {
		var next Observation
		var readErr error
		if check.Kind == "response" || check.Kind == "requests" || check.Kind == "no_console_errors" {
			next, readErr = events.observe(check)
		} else {
			next, readErr = p.Observe(ctx, check)
		}
		if next.Actual != "" {
			obs = next
		}
		return next.Match, readErr
	})
	if err == nil {
		out.State = "verified"
		switch check.Kind {
		case "response", "requests", "count", "no_console_errors":
			out.Observed = obs.Actual
		}
		return out, nil
	}
	out.Expected = check.expected()
	out.Observed = obs.Actual
	if s.Op != "expect" && !errors.Is(err, Mismatch) {
		out.State = "unknown"
	}
	return out, err
}

// poll is only used for predicate reads and pre-dispatch target resolution.
func poll(ctx context.Context, test func() (bool, error)) error {
	var ticker *time.Ticker
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		ok, err := test()
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil || ok {
			return err
		}
		if ticker == nil {
			ticker = time.NewTicker(20 * time.Millisecond)
			defer ticker.Stop()
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

func (c Check) expected() string {
	switch c.Kind {
	case "response":
		return strconv.Itoa(c.Status)
	case "count", "requests":
		return c.Value
	case "no_console_errors":
		return "0"
	case "visible", "enabled", "hidden", "checked":
		return c.Kind
	default:
		return fmt.Sprintf("%s (%d characters)", c.Kind, len([]rune(c.Value)))
	}
}

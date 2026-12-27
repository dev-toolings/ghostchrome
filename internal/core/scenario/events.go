package scenario

import (
	"net"
	"net/url"
	"strconv"
	"strings"
	"sync"
)

// Event deliberately omits URLs, headers, request bodies and console text.
type Event struct {
	Kind   string `json:"kind"`
	Status int    `json:"status,omitempty"`
	Step   int    `json:"step"`
}

type request struct {
	step         int
	method, path string
}

type Events struct {
	Network, Console bool
	mu               sync.Mutex
	steps            []Step
	step             int
	pending          map[string]request
	statuses         [MaxSteps]int
	counts           [MaxSteps]int
	origin           string
	consoleErrors    int
	recent           []Event
	overflow         bool
	disconnected     bool
}

func newEvents(c Case) *Events {
	e := &Events{steps: c.Steps}
	for _, s := range c.Steps {
		if s.Expect == nil {
			continue
		}
		switch s.Expect.Kind {
		case "response", "requests":
			e.Network = true
		case "no_console_errors":
			e.Console = true
		}
	}
	return e
}

func (e *Events) begin(i int) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.step = i
	if e.Network && e.steps[i].Op == "navigate" {
		e.origin = origin(e.steps[i].URL)
	}
}

func origin(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" {
		return ""
	}
	host := strings.ToLower(u.Hostname())
	if port := u.Port(); port != "" && !(u.Scheme == "http" && port == "80" || u.Scheme == "https" && port == "443") {
		host = net.JoinHostPort(host, port)
	}
	return u.Scheme + "://" + host
}

func (e *Events) keep(kind string, status int) {
	if len(e.recent) == 8 {
		copy(e.recent, e.recent[1:])
		e.recent = e.recent[:7]
	}
	e.recent = append(e.recent, Event{kind, status, e.step + 1})
}

func (e *Events) ConsoleError() {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.consoleErrors++
	e.keep("console_error", 0)
}

func (e *Events) Request(id, method, rawURL string) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return
	}
	path := u.EscapedPath()
	if path == "" {
		path = "/"
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	delete(e.pending, id)
	if e.origin == "" || e.origin != origin(rawURL) {
		return
	}
	wantResponse := false
	for i := e.step; i < len(e.steps); i++ {
		s := e.steps[i]
		c := s.Expect
		if c == nil || c.Method != method || c.Path != path || (s.Op != "expect" && i != e.step) {
			continue
		}
		if c.Kind == "requests" {
			e.counts[i]++
		} else if c.Kind == "response" {
			wantResponse = true
		}
	}
	if !wantResponse {
		return
	}
	if len(e.pending) >= 128 {
		e.overflow = true
		return
	}
	if e.pending == nil {
		e.pending = make(map[string]request)
	}
	e.pending[id] = request{e.step, method, path}
}

func (e *Events) Response(id string, status int) {
	e.mu.Lock()
	defer e.mu.Unlock()
	req, ok := e.pending[id]
	if !ok {
		return
	}
	delete(e.pending, id)
	e.keep("response", status)
	for i, s := range e.steps {
		c := s.Expect
		if c == nil || c.Kind != "response" || req.method != c.Method || req.path != c.Path {
			continue
		}
		// A check attached to an action can only match its own request.
		if s.Op != "expect" && req.step != i {
			continue
		}
		if e.statuses[i] == 0 {
			e.statuses[i] = status
		}
	}
}

func (e *Events) observe(c Check) (Observation, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.disconnected {
		return Observation{false, "event stream closed"}, Lost
	}
	if c.Kind == "no_console_errors" {
		if e.consoleErrors > 0 {
			return Observation{false, strconv.Itoa(e.consoleErrors)}, Mismatch
		}
		return Observation{true, "0"}, nil
	}
	if e.overflow {
		return Observation{false, "event capacity exceeded"}, Overflow
	}
	if e.origin == "" {
		return Observation{false, "missing document origin"}, Unsupported
	}
	if c.Kind == "requests" {
		n, _ := strconv.Atoi(c.Value)
		got := e.counts[e.step]
		if got > n {
			return Observation{false, strconv.Itoa(got)}, Mismatch
		}
		return Observation{got == n, strconv.Itoa(got)}, nil
	}
	got := e.statuses[e.step]
	if got == 0 {
		return Observation{false, "no matching response"}, nil
	}
	if got < 0 {
		return Observation{false, "request failed"}, Lost
	}
	if got != c.Status {
		return Observation{false, strconv.Itoa(got)}, Mismatch
	}
	return Observation{true, strconv.Itoa(got)}, nil
}

func (e *Events) evidence() []Event {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]Event(nil), e.recent...)
}

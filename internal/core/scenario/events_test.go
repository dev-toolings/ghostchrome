package scenario

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"testing"
)

func networkCase() Case {
	return Case{Steps: []Step{
		{Op: "navigate", URL: "https://fixture.test:443/order"},
		{Op: "click", Target: "button", Expect: &Check{Kind: "response", Method: "POST", Path: "/save", Status: 201}},
		{Op: "expect", Expect: &Check{Kind: "requests", Method: "POST", Path: "/save", Value: "1"}},
	}}
}

func TestEventsBoundToActionAndOrigin(t *testing.T) {
	c := networkCase()
	e := newEvents(c)
	e.begin(0)
	e.Request("old", "POST", "https://fixture.test/save")
	e.begin(1)
	e.Response("old", 201)
	e.Request("sibling", "POST", "https://other.test/save")
	e.Response("sibling", 201)
	check := *c.Steps[1].Expect
	if got, err := e.observe(check); err != nil || got.Match {
		t.Fatal("unrelated response proved an action")
	}
	e.Request("new", "POST", "https://fixture.test/save?ignored=private")
	e.Response("new", 503)
	e.Request("retry", "POST", "https://fixture.test/save")
	e.Response("retry", 201)
	if got, err := e.observe(check); !errors.Is(err, Mismatch) || got.Actual != "503" {
		t.Fatal("late success hid failure")
	}
	e.begin(2)
	if got, err := e.observe(*c.Steps[2].Expect); !errors.Is(err, Mismatch) || got.Actual != "3" {
		t.Fatal("duplicate count lost")
	}
	b, _ := json.Marshal(e.evidence())
	if strings.Contains(string(b), "private") || strings.Contains(string(b), "/save") {
		t.Fatal("retained request URL")
	}
}

func TestEvidenceBoundsAndIndeterminateOutcome(t *testing.T) {
	c := networkCase()
	e := newEvents(c)
	e.begin(0)
	e.begin(1)
	check := *c.Steps[1].Expect
	for i := range 129 {
		e.Request(strconv.Itoa(i), "POST", "https://fixture.test/save")
		e.ConsoleError()
	}
	if got, err := e.observe(check); got.Match || !errors.Is(err, Overflow) || len(e.pending) != 128 || len(e.evidence()) != 8 {
		t.Fatal("unbounded evidence or false success")
	}
	e = newEvents(c)
	e.begin(0)
	e.begin(1)
	e.Request("lost", "POST", "https://fixture.test/save")
	e.Response("lost", -1)
	page := new(fakePage)
	out, err := execute(t.Context(), page, c.Steps[1], e)
	if !errors.Is(err, Lost) || out.State != "unknown" || page.calls != 1 {
		t.Fatal("lost response should not resend")
	}
	e.disconnected = true
	if got, err := e.observe(Check{Kind: "no_console_errors"}); got.Match || !errors.Is(err, Lost) {
		t.Fatal("broken stream passed as quiet")
	}
}

func TestCancelledSuitePreservesInputOrder(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	cases := []Case{{Name: "B"}, {Name: "A"}}
	s := ExecuteSuite(ctx, "chromium", cases, 4, func(context.Context, Case) Report { panic("cancelled job started") })
	if s.Passed != 0 || s.Failed != 2 || s.Results[0].Name != "B" || s.Results[1].Code != "cancelled" {
		t.Fatal("lost cancelled tests")
	}
}

func TestRejectMalformedAssertionsBeforeExecution(t *testing.T) {
	for _, check := range []Check{
		{Kind: "requests", Method: "POST", Path: "/a?secret", Value: "1"},
		{Kind: "requests", Method: "POST", Path: "/a", Value: "01"},
		{Kind: "response", Method: "post", Path: "/a", Status: 202},
		{Kind: "visible", Target: "@2"},
		{Kind: "visible", Target: "e2"},
		{Kind: "visible", Target: `getByLabel("")`},
		{Kind: "visible", Target: `getByRole()`},
		{Kind: "visible", Target: "shadow= >> button"},
		{Kind: "no_console_errors", Target: "#fake"},
	} {
		if check.validate() == nil {
			t.Errorf("accepted invalid %s check", check.Kind)
		}
	}
}

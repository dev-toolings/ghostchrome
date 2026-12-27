package mcp

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
)

func TestScenarioNeedsExplicitOpenPage(t *testing.T) {
	s := New(Options{Headless: true})
	defer s.Close()
	args := map[string]any{"current": true, "steps": []any{map[string]any{"op": "expect", "expect": map[string]any{"kind": "hidden", "target": "#missing"}}}}
	if failed, _ := callTool(t, s.handleScenario, args); !failed || s.browser != nil {
		t.Fatal("negative assertion opened a blank page")
	}
	args["steps"] = []any{map[string]any{"op": "fill", "target": "#name", "value": "synthetic-private-input"}}
	redacted, _ := json.Marshal(redactTraceArgs("scenario", args))
	if strings.Contains(string(redacted), "synthetic-private-input") || strings.Contains(string(redacted), "#name") {
		t.Fatal("scenario arguments retained in trace")
	}
}

func TestNavigationDiscardsSameNamedRef(t *testing.T) {
	if testing.Short() {
		t.Skip("requires isolated Chrome")
	}
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<button onclick="this.textContent='Sent'">Send</button>`)
	}))
	defer site.Close()
	s := New(Options{Headless: true})
	defer s.Close()
	for _, dest := range []string{"/second", "/first"} {
		failed, body := callTool(t, s.handleSnapshot, map[string]any{"url": site.URL + "/first"})
		if failed {
			t.Fatal("snapshot")
		}
		ref := refNamed(t, body, "Send")
		if failed, _ := callTool(t, s.handleNavigate, map[string]any{"url": site.URL + dest}); failed {
			t.Fatal("navigate")
		}
		if failed, _ := callTool(t, s.handleClick, map[string]any{"ref": ref}); !failed {
			t.Fatal("old ref clicked same-named control after navigation")
		}
	}
}

func TestBoundRefsCannotChangeTargets(t *testing.T) {
	if testing.Short() {
		t.Skip("requires isolated Chrome")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<!DOCTYPE html><title>Clean</title>
<button onclick="document.title='first'">First</button>
<section><button onclick="document.title='second'">Second</button></section>`)
	}))
	defer srv.Close()
	s := New(Options{Headless: true})
	defer s.Close()
	snapshot := func(args map[string]any) string {
		t.Helper()
		args["bound_refs"] = true
		failed, body := callTool(t, s.handleSnapshot, args)
		m := regexp.MustCompile(`"ref":"([^"]+)"`).FindStringSubmatch(body)
		if failed || m == nil {
			t.Fatal("missing snapshot ref")
		}
		return m[1]
	}
	first := snapshot(map[string]any{"url": srv.URL})
	second := snapshot(map[string]any{"selector": "section", "compact": true})
	if failed, _ := callTool(t, s.handleClick, map[string]any{"ref": first}); !failed {
		t.Fatal("old ref clicked a different element after a scoped snapshot")
	}
	if first == second {
		t.Fatal("ref reused across snapshots")
	}
	if failed, _ := callTool(t, s.handleClick, map[string]any{"ref": second, "snapshot": "none"}); failed {
		t.Fatal("current ref failed")
	}
	_, err := s.page.Eval(`() => document.querySelector('section button').outerHTML='<button>Second</button>'`)
	if err != nil {
		t.Fatal(err)
	}
	if failed, _ := callTool(t, s.handleClick, map[string]any{"ref": second}); !failed {
		t.Fatal("replaced backend node resolved to a lookalike")
	}
	ref := snapshot(map[string]any{"compact": true})
	current := map[string]any{"current": true, "steps": []any{map[string]any{"op": "expect", "expect": map[string]any{"kind": "title", "value": "second"}}}}
	if failed, _ := callTool(t, s.handleScenario, current); failed {
		t.Fatal("current assertion failed")
	}
	if failed, _ := callTool(t, s.handleClick, map[string]any{"ref": ref}); !failed {
		t.Fatal("scenario kept the old ref")
	}
}

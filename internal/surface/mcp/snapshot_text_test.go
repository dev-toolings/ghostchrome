package mcp

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/dev-toolings/ghostchrome/internal/core/engine"
	mcpgo "github.com/mark3labs/mcp-go/mcp"
)

func TestSnapshotTextBudget(t *testing.T) {
	const origin = "https://snapshot.test"
	checked := false
	pv := &engine.PreviewResult{
		PageInfo: &engine.PageInfo{URL: origin + "/catalog", Title: "Catalog", Status: 200},
		Network: []engine.NetworkEntry{
			{URL: "/ok.js", Status: 200}, {URL: "/bad.js", Status: 404}, {URL: "/lost", Error: "offline"},
		},
		Errors:  []engine.ErrorEntry{{Type: "console", Level: "error", Message: "broken", Source: "app.js"}},
		Summary: engine.PreviewSummary{TotalRequests: 3, FailedRequests: 2, ErrorCount: 1, InteractiveCount: 100},
		DOM:     &engine.ExtractionResult{Warnings: []string{"scope fallback"}},
	}
	for i := 1; i <= 100; i++ {
		pv.DOM.Nodes = append(pv.DOM.Nodes, engine.ExtractedNode{
			Ref: fmt.Sprintf("@%d~bound", i), Role: "link", Name: "Details", Href: fmt.Sprintf("%s/item/%d", origin, i),
			Children: []engine.ExtractedNode{{Role: "StaticText", Name: "Details"}},
		})
	}
	pv.DOM.Nodes = append(pv.DOM.Nodes,
		engine.ExtractedNode{Role: "checkbox", Name: "A\n@101 button", Value: "B", Checked: &checked, Disabled: true},
		engine.ExtractedNode{Role: "heading", Name: "Group", Level: 2, Children: []engine.ExtractedNode{{Role: "StaticText", Name: "Different"}}},
		engine.ExtractedNode{Role: "link", Href: origin + ".other/a"},
		engine.ExtractedNode{Role: "link", Href: origin + "//other/a"},
	)
	text := snapshotText(pv)
	for _, want := range []string{
		`@100~bound link "Details" href="/item/100"`, `console error "broken" "app.js"`,
		`"A\n@101 button" value="B" checked=false disabled`, `heading "Group" level=2`, `"Different"`,
		"scope fallback", "/bad.js", "offline", origin + ".other/a", origin + "//other/a",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %s", want)
		}
	}
	if strings.Count(text, "Details") != 100 || strings.Contains(text, "/ok.js") {
		t.Fatal("lost a repeated control or kept a duplicate label or successful request")
	}
	result, err := previewResult(pv, true)
	if err != nil {
		t.Fatal(err)
	}
	compact := result.Content[0].(mcpgo.TextContent).Text
	if len(text)*2 >= len(compact) {
		t.Fatalf("expected less than half the compact bytes, got %d vs %d", len(text), len(compact))
	}
	t.Logf("text=%d compact=%d", len(text), len(compact))
}

func TestSnapshotTextRefs(t *testing.T) {
	if testing.Short() {
		t.Skip("requires Chrome")
	}
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `<!doctype html><button>Outside</button><section><button onclick="this.textContent='Saved'">Save</button></section>`)
	}))
	defer site.Close()
	s := New(Options{Headless: true})
	defer s.Close()
	failed, text := callTool(t, s.handleSnapshot, map[string]any{"url": site.URL, "format": "text"})
	if failed || !strings.Contains(text, `@2 button "Save"`) {
		t.Fatal(text)
	}
	failed, text = callTool(t, s.handleSnapshot, map[string]any{"format": "text", "selector": "section", "bound_refs": true})
	match := regexp.MustCompile(`(@1~[[:alnum:]]+) button "Save"`).FindStringSubmatch(text)
	if failed || len(match) != 2 || strings.Contains(text, "Outside") {
		t.Fatal(text)
	}
	if failed, text = callTool(t, s.handleSnapshot, map[string]any{"source": "html", "url": site.URL + "/other"}); failed {
		t.Fatal(text)
	}
	if failed, text = callTool(t, s.handleClick, map[string]any{"ref": match[1]}); failed || !strings.Contains(text, "Saved") {
		t.Fatal(text)
	}
	for _, args := range []map[string]any{{}, {"format": "json"}} {
		failed, text = callTool(t, s.handleSnapshot, args)
		if failed || !strings.Contains(text, `"refs":`) || !strings.Contains(text, "Saved") {
			t.Fatal("expected the original JSON snapshot")
		}
	}
}

func TestInvalidSnapshotFormatBeforeNavigation(t *testing.T) {
	s := New(Options{Headless: true})
	defer s.Close()
	failed, text := callTool(t, s.handleSnapshot, map[string]any{"format": "other", "url": "about:blank"})
	if !failed || !strings.Contains(text, "format") || s.Diagnostics().BrowserHeld {
		t.Fatal("invalid format should fail before opening a page")
	}
}

func TestHTMLSnapshotWithoutBrowser(t *testing.T) {
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `<!doctype html><title>Catalog</title><button>Details</button>`)
	}))
	defer site.Close()
	s := New(Options{Headless: true})
	defer s.Close()
	for _, format := range []string{"json", "text"} {
		failed, text := callTool(t, s.handleSnapshot, map[string]any{"source": "html", "url": site.URL, "format": format})
		if failed || s.Diagnostics().BrowserHeld || !strings.Contains(text, "Details") ||
			strings.Contains(text, "@1") || strings.Contains(text, `"page":`) != (format == "json") {
			t.Fatalf("unexpected HTML response %q", text)
		}
	}
	for _, args := range []map[string]any{
		{"source": "html"}, {"source": "other", "url": site.URL},
		{"source": "html", "url": site.URL, "bound_refs": true},
		{"source": "html", "url": site.URL, "selector": "button"},
	} {
		if failed, _ := callTool(t, s.handleSnapshot, args); !failed || s.Diagnostics().BrowserHeld {
			t.Fatal("invalid source or arguments should fail before launching Chrome")
		}
	}
}

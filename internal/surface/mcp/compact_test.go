package mcp

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/dev-toolings/ghostchrome/internal/core/engine"
	mcpgo "github.com/mark3labs/mcp-go/mcp"
)

func TestCompactSnapshotBudget(t *testing.T) {
	dom := &engine.ExtractionResult{
		Refs:     make(map[string]engine.ExtractedNode),
		Warnings: []string{"fixture warning"},
		Stats:    engine.ExtractionStats{InteractiveCount: 100},
	}
	for i := 1; i <= 100; i++ {
		ref := fmt.Sprintf("@%d", i)
		node := engine.ExtractedNode{Ref: ref, Role: "button", Name: "Action " + ref}
		dom.Nodes = append(dom.Nodes, node)
		dom.Refs[ref] = node
	}
	pv := &engine.PreviewResult{
		PageInfo: &engine.PageInfo{URL: "https://snapshot.test/", Status: 200},
		DOM:      dom,
		Errors:   []engine.ErrorEntry{{Level: "warning", Message: "console warning"}},
		Network:  []engine.NetworkEntry{{URL: "/ok", Status: 200}, {URL: "/missing", Status: 404}, {URL: "/failed", Error: "offline"}},
		Summary:  engine.PreviewSummary{TotalRequests: 3, FailedRequests: 2, WarningCount: 1, InteractiveCount: 100},
	}
	render := func(compact bool) (string, string) {
		t.Helper()
		result, err := previewResult(pv, compact)
		if err != nil || result.IsError {
			t.Fatalf("snapshot: %v", err)
		}
		header, body, _ := strings.Cut(result.Content[0].(mcpgo.TextContent).Text, "\n")
		return header, body
	}
	want, err := json.Marshal(pv)
	if err != nil {
		t.Fatal(err)
	}
	h1, compact := render(true)
	h2, normal := render(false)
	if normal != string(want) || h1 != h2 || !strings.Contains(h1, "fixture warning") {
		t.Fatal("compact rendering changed the default response or header")
	}
	if len(compact)*10 > len(normal)*7 || strings.Contains(compact, `"refs":`) {
		t.Fatalf("expected at least 30%% fewer bytes and no duplicate refs: %d vs %d", len(compact), len(normal))
	}
	var got engine.PreviewResult
	if err := json.Unmarshal([]byte(compact), &got); err != nil {
		t.Fatal(err)
	}
	if got.DOM == nil || !reflect.DeepEqual(got.DOM.Nodes, dom.Nodes) || got.DOM.Stats != dom.Stats ||
		!reflect.DeepEqual(got.DOM.Warnings, dom.Warnings) || !reflect.DeepEqual(got.PageInfo, pv.PageInfo) ||
		!reflect.DeepEqual(got.Errors, pv.Errors) || !reflect.DeepEqual(got.Network, pv.Network[1:]) || got.Summary != pv.Summary {
		t.Fatal("compact snapshot lost nodes, warnings, failures or summary data")
	}
	t.Logf("snapshot bytes: standard=%d compact=%d", len(normal), len(compact))
}

func TestCompactSnapshotRefs(t *testing.T) {
	if testing.Short() {
		t.Skip("requires Chrome")
	}
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<!doctype html><link rel="icon" href="data:,"><button>Outside</button><section><button onclick="this.textContent += '!'">Inside</button></section>`)
	}))
	defer site.Close()
	s := New(Options{Headless: true})
	defer s.Close()
	for _, args := range []map[string]any{
		{"url": site.URL, "wait": "load", "compact": true},
		{"selector": "section", "compact": true},
	} {
		failed, text := callTool(t, s.handleSnapshot, args)
		if failed || strings.Contains(text, `"refs":`) {
			t.Fatal("unexpected compact snapshot")
		}
		name := "Inside"
		if args["selector"] != nil {
			name += "!"
			if strings.Contains(text, "Outside") {
				t.Fatal("scoped compact snapshot escaped its section")
			}
		}
		ref := refNamed(t, text, name)
		failed, text = callTool(t, s.handleClick, map[string]any{"ref": ref})
		if failed || !strings.Contains(text, name+"!") {
			t.Fatal("inline ref did not click the matching button")
		}
	}
	failed, text := callTool(t, s.handleSnapshot, map[string]any{})
	if failed || !strings.Contains(text, `"refs":`) || !strings.Contains(text, "Inside!!") {
		t.Fatal("default snapshot lost refs or click results")
	}
}

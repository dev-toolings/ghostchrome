package mcp

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/dev-toolings/ghostchrome/internal/core/engine"
	"github.com/go-rod/rod/lib/cdp"
	"github.com/go-rod/rod/lib/defaults"
	mcpgo "github.com/mark3labs/mcp-go/mcp"
)

type snapshotInfoCount struct{ calls, trees atomic.Int32 }

func (counter *snapshotInfoCount) Println(args ...any) {
	for _, arg := range args {
		if request, ok := arg.(*cdp.Request); ok && request.Method == "Target.getTargetInfo" {
			counter.calls.Add(1)
		}
		if request, ok := arg.(*cdp.Request); ok && request.Method == "Accessibility.getFullAXTree" {
			counter.trees.Add(1)
		}
	}
}

func TestFormDiffTreeBudget(t *testing.T) {
	if testing.Short() {
		t.Skip("requires Chrome")
	}
	old := defaults.CDP
	defer func() { defaults.CDP = old }()
	counter := &snapshotInfoCount{}
	defaults.CDP = counter
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `<!doctype html><input aria-label="Code"><select aria-label="Size">
		<option>Small</option><option>Large</option></select>`)
	}))
	defer site.Close()
	s := New(Options{Headless: true})
	defer s.Close()
	failed, text := callTool(t, s.handleSnapshot, map[string]any{"url": site.URL, "compact": true})
	if failed {
		t.Fatal(text)
	}
	input, size := refNamed(t, text, "Code"), refNamed(t, text, "Size")
	counter.trees.Store(0)
	if failed, text := callTool(t, s.handleType, map[string]any{"ref": input, "text": "ABC"}); failed {
		t.Fatal(text)
	}
	if n := counter.trees.Swap(0); n != 1 {
		t.Errorf("type AX reads: %d, want one", n)
	}
	if failed, text := callTool(t, s.handleSelect, map[string]any{"ref": size, "value": "Large"}); failed {
		t.Fatal(text)
	}
	if n := counter.trees.Load(); n != 1 {
		t.Errorf("select AX reads: %d, want one", n)
	}
}

func TestSnapshotMetadataBudget(t *testing.T) {
	if testing.Short() {
		t.Skip("requires Chrome")
	}
	old := defaults.CDP
	defer func() { defaults.CDP = old }()
	counter := &snapshotInfoCount{}
	defaults.CDP = counter
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprintf(w, `<!doctype html><title>Fixture %s</title><section><button>Send</button></section>`, r.URL.Path)
	}))
	defer site.Close()
	s := New(Options{Headless: true})
	defer s.Close()
	check := func(path string, args map[string]any) {
		t.Helper()
		counter.calls.Store(0)
		failed, text := callTool(t, s.handleSnapshot, args)
		if failed || !strings.Contains(text, site.URL+path) || !strings.Contains(text, "Fixture "+path) || !strings.Contains(text, "Send") {
			t.Fatal("missing snapshot metadata or control")
		}
		if refs := s.refs(); refs == nil || refs.Title != "Fixture "+path || refs.URL != site.URL+path {
			t.Fatal("saved refs are bound to different metadata")
		}
		if n := counter.calls.Load(); n != 1 {
			t.Errorf("snapshot read page metadata %d times, want one read for response and refs", n)
		}
	}
	for i, args := range []map[string]any{{}, {"selector": "section", "compact": true, "bound_refs": true}} {
		path := fmt.Sprintf("/page%d", i)
		if failed, _ := callTool(t, s.handleNavigate, map[string]any{"url": site.URL + path, "wait": "load"}); failed {
			t.Fatal("fixture navigation failed")
		}
		check(path, args)
	}
	if failed, _ := callTool(t, s.handleTabs, map[string]any{"action": "new", "url": site.URL + "/other"}); failed {
		t.Fatal("fixture tab creation failed")
	}
	check("/other", map[string]any{})
	index := tabIndex(t, listedTabs(t, s), "Fixture /page1")
	if failed, _ := callTool(t, s.handleTabs, map[string]any{"action": "switch", "index": index}); failed {
		t.Fatal("fixture tab switch failed")
	}
	check("/page1", map[string]any{"compact": true})
}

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

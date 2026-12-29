package runtime

import (
	"context"
	"encoding/json"
	"net/url"
	"testing"
	"time"

	"github.com/dev-toolings/ghostchrome/internal/core/engine"
)

// localChromeConfig uses a Rod-owned temporary profile. Browser.Close waits
// for Chrome to exit before deleting it, so test cleanup cannot race profile writes.
func localChromeConfig() Config {
	return Config{
		BrowserOpts: func() engine.BrowserOpts {
			return engine.BrowserOpts{Headless: true, TimeoutSec: 15}
		},
		TimeoutSec: 15,
	}
}

func TestAgentRejectsMalformedArgsBeforeOpeningBrowser(t *testing.T) {
	for op, raw := range map[string]string{"scroll_to": `{"y":"bad"}`, "screenshot": `{"full_page":"bad"}`, "wait": `{"ms":"bad"}`} {
		t.Run(op, func(t *testing.T) {
			s := New(Config{})
			if _, err := s.Dispatch(op, json.RawMessage(raw)); err == nil {
				t.Fatal("expected argument error")
			}
			if s.browser != nil {
				s.Shutdown()
				t.Fatal("invalid arguments opened a browser")
			}
		})
	}
}

// TestDispatchRejectsUnknownOp locks the closed-world behaviour of the dispatch
// table: an op absent from Ops() must fail, never silently no-op.
func TestDispatchRejectsUnknownOp(t *testing.T) {
	if Handles("teleport") {
		t.Fatal("teleport should not be a JSONL op")
	}
	if _, err := New(Config{}).Dispatch("teleport", nil); err == nil {
		t.Fatal("expected an error for an unknown op")
	}
	for _, op := range Ops() {
		if !Handles(op) {
			t.Errorf("Ops() lists %q but Handles reports it unhandled", op)
		}
	}
}

func TestAgentRetainsDialogPolicyAndErrors(t *testing.T) {
	if testing.Short() {
		t.Skip("requires Chrome")
	}
	t.Setenv("HOME", t.TempDir())
	s := New(localChromeConfig())
	t.Cleanup(s.Shutdown)
	if _, err := s.Dispatch("dialog", json.RawMessage(`{"action":"dismiss"}`)); err != nil {
		t.Fatal(err)
	}
	_, page, err := s.EnsurePage()
	if err != nil {
		t.Fatal(err)
	}
	if accept, _ := s.dialogPolicy.Snapshot(); accept {
		t.Fatal("initialization replaced dismiss policy")
	}
	if _, err := engine.Navigate(page, "data:text/html,"+url.PathEscape(`<script>document.title=String(confirm('test'))</script>`), "load"); err != nil {
		t.Fatal(err)
	}
	titleDeadline := time.Now().Add(2 * time.Second)
	for {
		info, err := page.Info()
		if err == nil && info.Title == "false" {
			break
		}
		if time.Now().After(titleDeadline) {
			t.Fatalf("dialog was not dismissed: %+v, %v", info, err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := page.Eval(`() => console.error("retained-error")`); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(time.Second)
	for {
		result, err := s.opErrors(nil)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, entry := range result.([]engine.ErrorEntry) {
			if entry.Message == "retained-error" {
				found = true
			}
		}
		if found {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("errors lost previous console event")
		}
		time.Sleep(10 * time.Millisecond)
	}
	// An observation timeout after a completed action must never advise retry.
	ctx, cancel := context.WithCancel(page.GetContext())
	cancel()
	for _, mode := range []engine.SnapshotMode{engine.SnapshotModeFull, engine.SnapshotModeDiff} {
		result, err := s.mutationResult(s.browser, page.Context(ctx), nil, mode)
		if err == nil || result != nil {
			t.Fatalf("observation failure became success: %v, %v", result, err)
		}
		if _, retry := engine.ClassifyError(err); retry {
			t.Fatal("completed action is retryable")
		}
	}
}

// A mutation must advance the ref table to the state it just observed.
// Browser.Snapshot is only populated in connected mode, so with an embedded
// Chrome it returns nil and the table used to stay pinned to whatever the last
// "extract" left behind. Every following mutation then diffed the fresh
// skeleton against that stale content-level table and re-reported the same
// difference forever.
func TestMutationAdvancesRefsWithEmbeddedChrome(t *testing.T) {
	if testing.Short() {
		t.Skip("requires Chrome")
	}
	t.Setenv("HOME", t.TempDir())
	s := New(localChromeConfig())
	t.Cleanup(s.Shutdown)

	page := "data:text/html," + url.PathEscape(`<input id=i type=text><button id=b>Go</button>`)
	args, err := json.Marshal(map[string]string{"url": page})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Dispatch("navigate", args); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Dispatch("extract", nil); err != nil {
		t.Fatal(err)
	}
	if s.browser.Snapshot(s.page) != nil {
		t.Skip("browser is in connected mode; this regression only affects embedded Chrome")
	}
	afterExtract := s.Refs()
	if afterExtract == nil {
		t.Fatal("extract left no ref table")
	}
	if afterExtract.CachedExtraction != nil {
		t.Fatal("extract retained its entire result")
	}
	if _, err := s.Dispatch("click", json.RawMessage(`{"ref":"@2"}`)); err != nil {
		t.Fatal(err)
	}
	if s.Refs() == afterExtract {
		t.Fatal("the ref table still points at the extract; later diffs would keep comparing against it")
	}
	if s.Refs() == nil || s.Refs().CachedExtraction != nil {
		t.Fatal("diff should keep only the new ref table and metadata")
	}
}

// Refs printed by a selector-scoped extract restart at @1 inside the subtree.
// They must resolve against that scoped table: clicking @1 used to hit the
// first ref of the previous full-page extract instead.
func TestScopedExtractRefsResolveToTheScopedElements(t *testing.T) {
	if testing.Short() {
		t.Skip("requires Chrome")
	}
	t.Setenv("HOME", t.TempDir())
	s := New(localChromeConfig())
	t.Cleanup(s.Shutdown)

	page := "data:text/html," + url.PathEscape(`<title>start</title><button onclick="document.title='outside'">Outside</button><main><button onclick="document.title='inside'">Inside</button></main>`)
	dispatch := func(op string, args map[string]string) {
		t.Helper()
		raw, err := json.Marshal(args)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.Dispatch(op, raw); err != nil {
			t.Fatalf("%s: %v", op, err)
		}
	}
	dispatch("navigate", map[string]string{"url": page})
	dispatch("extract", map[string]string{"level": "skeleton"})
	dispatch("extract", map[string]string{"level": "skeleton", "selector": "main"})
	dispatch("click", map[string]string{"ref": "@1", "snapshot": "none"})
	if title := s.page.MustEval("() => document.title").Str(); title != "inside" {
		t.Fatalf("@1 from the scoped extract clicked the wrong element: title %q", title)
	}
}

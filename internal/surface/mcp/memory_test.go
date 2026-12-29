package mcp

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dev-toolings/ghostchrome/internal/core/engine"
	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/proto"
	mcpgo "github.com/mark3labs/mcp-go/mcp"
)

// Check what survives, independent of the Go allocator and Chrome's RSS.
func TestSnapshotNetworkRetention(t *testing.T) {
	if testing.Short() {
		t.Skip("requires Chrome")
	}
	css := "/*" + strings.Repeat("x", 128<<10) + "*/"
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if r.URL.Path == "/style.css" {
			w.Header().Set("Content-Type", "text/css")
			_, _ = w.Write([]byte(css))
			return
		}
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<title>sample</title><link rel="icon" href="data:,"><link rel="stylesheet" href="/style.css"><button>Go</button>`))
	}))
	defer site.Close()
	s := New(Options{Headless: true})
	defer s.Close()
	if failed, _ := callTool(t, s.handleNavigate, map[string]any{"url": "data:text/html,<title>control</title>"}); failed {
		t.Fatal("control page failed")
	}
	for range 2 {
		if failed, _ := callTool(t, s.handleTabs, map[string]any{"action": "new"}); failed {
			t.Fatal("opening sample tab failed")
		}
		for range 10 {
			if failed, _ := callTool(t, s.handleNavigate, map[string]any{"url": site.URL, "wait": "load"}); failed {
				t.Fatal("navigation failed")
			}
			failed, text := callTool(t, s.handleSnapshot, map[string]any{"level": "content"})
			_, raw, _ := strings.Cut(text, "\n")
			var snap engine.PreviewResult
			if failed || json.Unmarshal([]byte(raw), &snap) != nil || snap.Summary.InteractiveCount != 1 {
				t.Fatal("snapshot missing its button")
			}
			if s.refs() == nil || len(s.refs().Refs) != 1 {
				t.Fatal("the current snapshot must remain usable")
			}
			if s.refs().CachedExtraction != nil {
				t.Fatal("MCP retained a full extraction alongside its action refs")
			}
			for _, e := range s.rt.EventHub().Drain(0) {
				if e.Body != "" || e.BodyError != "" || e.PostData != "" || e.ReqHeaders != nil || e.ResHeaders != nil {
					t.Fatal("MCP retained a network payload")
				}
			}
			found := false
			for _, entry := range snap.Network {
				if entry.URL == site.URL+"/style.css" && entry.Status == 200 {
					found = true
				}
			}
			if !found {
				t.Fatal("snapshot missing the current tab's request metadata")
			}
		}
		sample := s.page
		index := tabIndex(t, listedTabs(t, s), "sample")
		if failed, _ := callTool(t, s.handleTabs, map[string]any{"action": "close", "index": index}); failed {
			t.Fatal("closing sample tab failed")
		}
		if s.refs() != nil || len(s.observer.ObservedPreview(nil, nil).Network) != 0 {
			t.Fatal("closed tab retained its refs or network history")
		}
		if sample.LoadState(&proto.PageNavigate{}) || sample.LoadState(&proto.AccessibilityGetFullAXTree{}) {
			t.Fatal("closed tab retained its Rod session state")
		}
	}
}

func TestAttachedServerReleasesOnlyItsTabs(t *testing.T) {
	if testing.Short() {
		t.Skip("requires Chrome")
	}
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Setenv("LocalAppData", t.TempDir())
	cache, err := os.UserCacheDir()
	if err != nil {
		t.Fatal(err)
	}
	l := engine.NewLauncher(engine.LauncherOpts{Headless: true})
	ws, err := l.Launch()
	if err != nil {
		t.Fatal("launch test Chrome")
	}
	if engine.LauncherOwnsRodTempProfile(l, "", nil) {
		defer l.Cleanup()
	}
	control := rod.New().ControlURL(ws).MustConnect()
	defer control.Close()
	untouched := control.MustPage("data:text/html,<title>control</title>")
	untouched.MustWaitLoad()
	for _, mode := range []string{"snapshot", "extra", "failure", "cancel", "last", "switch", "background"} {
		t.Run(mode, func(t *testing.T) {
			s := New(Options{Headless: true, Connect: ws})
			defer s.Close()
			if failed, _ := callTool(t, s.handleSnapshot, map[string]any{"url": "data:text/html,<title>sample</title><button>OK</button>"}); failed {
				t.Fatal("snapshot failed")
			}
			held, own := s.browser, s.page
			if mode == "snapshot" {
				if snap := held.Snapshot(own); snap == nil || len(snap.Refs) != 1 || snap.CachedExtraction != nil {
					t.Fatal("attached server should keep only the tab's refs and metadata")
				}
				files, err := os.ReadDir(filepath.Join(cache, "ghostchrome", "sessions"))
				if (err != nil && !os.IsNotExist(err)) || len(files) != 0 {
					t.Fatalf("private MCP tab used the CLI session cache: %d files, error %v", len(files), err)
				}
			}
			rb := held.RodBrowser()
			if mode == "last" {
				index := tabIndex(t, listedTabs(t, s), "sample")
				if failed, _ := callTool(t, s.handleTabs, map[string]any{"action": "close", "index": index}); failed {
					t.Fatal("close failed")
				}
				if s.page != nil && s.page.TargetID == untouched.TargetID {
					t.Error("selected another client's tab after closing our own")
				}
			} else if mode == "switch" {
				index := tabIndex(t, listedTabs(t, s), "control")
				if failed, _ := callTool(t, s.handleTabs, map[string]any{"action": "switch", "index": index}); failed {
					t.Fatal("switch failed")
				}
			} else if mode != "snapshot" {
				if failed, _ := callTool(t, s.handleTabs, map[string]any{"action": "new"}); failed {
					t.Fatal("new tab failed")
				}
			}
			switch mode {
			case "background":
				if held.Snapshot(own) == nil || s.page.TargetID == own.TargetID {
					t.Fatal("expected an inactive tab with saved refs")
				}
				if _, err := (proto.TargetCloseTarget{TargetID: own.TargetID}).Call(control); err != nil {
					t.Fatal("external close failed")
				}
				deadline := time.Now().Add(2 * time.Second)
				for held.Snapshot(own) != nil {
					if time.Now().After(deadline) {
						t.Fatal("retained snapshot of a background tab closed outside MCP")
					}
					listedTabs(t, s)
					time.Sleep(10 * time.Millisecond)
				}
			case "failure":
				if failed, _ := callTool(t, s.handleNavigate, map[string]any{"url": "http://127.0.0.1:1/"}); !failed {
					t.Fatal("expected navigation failure")
				}
			case "cancel":
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				res, err := s.withPage(ctx, func(p *rod.Page) (*mcpgo.CallToolResult, error) {
					cancel()
					<-p.GetContext().Done()
					return errResult(p.GetContext().Err())
				})
				if err != nil || res == nil || !res.IsError {
					t.Fatal("expected a cancelled request")
				}
			}
			s.Close()
			if s.refs() != nil || s.ops != nil {
				t.Error("released server still holds its runtime binding")
			}
			if held.Snapshot(own) != nil {
				t.Error("closed target still has cached snapshot refs")
			}
			if rb.GetContext().Err() == nil {
				t.Error("attached CDP connection still active")
			}
			deadline := time.Now().Add(2 * time.Second)
			for {
				all, err := (proto.TargetGetTargets{}).Call(control)
				if err != nil {
					t.Fatal("test Chrome ended while the control was attached")
				}
				count, kept := 0, false
				for _, target := range all.TargetInfos {
					if target.Type == proto.TargetTargetInfoTypePage {
						count++
						kept = kept || target.TargetID == untouched.TargetID
					}
				}
				if kept && count == 1 {
					break
				}
				if !kept || time.Now().After(deadline) {
					t.Fatalf("after detach, control present=%v, pages=%d", kept, count)
				}
				time.Sleep(10 * time.Millisecond)
			}
		})
	}
}

package runtime

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/dev-toolings/ghostchrome/internal/core/engine"
)

// The JSONL loop owns its page, so it must leave a popup that closed itself:
// during the click, and between two ops.
func TestSessionReturnsToPopupOpener(t *testing.T) {
	if testing.Short() {
		t.Skip("requires Chrome")
	}
	for name, delay := range map[string]int{"during the click": 0, "between two ops": 700} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				if r.URL.Path == "/auth" {
					fmt.Fprintf(w, `<!doctype html><title>consent</title><button type=button onclick="setTimeout(() => window.close(), %d)">Allow</button>`, delay)
					return
				}
				fmt.Fprint(w, `<!doctype html><title>app</title><button type=button onclick="open('/auth', 'oauth', 'width=400,height=400')">Login</button>`)
			}))
			defer srv.Close()
			s := New(Config{BrowserOpts: func() engine.BrowserOpts {
				return engine.BrowserOpts{Headless: true, TimeoutSec: 30}
			}})
			defer s.Shutdown()
			run := func(op, args string) any {
				t.Helper()
				out, err := s.Dispatch(op, json.RawMessage(args))
				if err != nil {
					t.Fatalf("%s: %v", op, err)
				}
				return out
			}
			run("navigate", fmt.Sprintf(`{"url":%q,"wait":"load"}`, srv.URL))
			run("extract", `{}`)
			opener := s.Page().TargetID
			run("click", `{"ref":"@1"}`)
			if s.Page().TargetID == opener {
				t.Fatal("popup not adopted")
			}
			run("extract", `{}`)
			run("click", `{"ref":"@1"}`)
			time.Sleep(1200 * time.Millisecond)
			run("extract", `{}`)
			if got := s.Page().TargetID; got != opener {
				t.Fatalf("target = %s, want the opener %s", got, opener)
			}
		})
	}
}

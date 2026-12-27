package scenario

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"sync/atomic"
	"testing"
	"time"
)

// TestScenarioDuration keeps the same pool alive. Each pair gets two new
// contexts and distinct cookies. One side alternates between a reply,
// a rejected write and cancellation after server acknowledgement.
func TestScenarioDuration(t *testing.T) {
	if os.Getenv("GHOSTCHROME_SOAK") != "1" {
		t.Skip("set GHOSTCHROME_SOAK=1 for the timed scenario loop")
	}
	duration := 8 * time.Hour
	if raw := os.Getenv("GHOSTCHROME_SOAK_DURATION"); raw != "" {
		d, err := time.ParseDuration(raw)
		if err != nil || d <= 0 {
			t.Fatal("invalid GHOSTCHROME_SOAK_DURATION")
		}
		duration = d
	}
	p := chromePool(t)
	var crossed, committed atomic.Int64
	ack := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			if r.Header.Get("Cookie") != "test="+r.URL.Path[1:] {
				crossed.Add(1)
			}
			committed.Add(1)
			if r.URL.Path == "/hold" {
				select {
				case ack <- struct{}{}:
				default:
				}
			}
			if r.URL.Path == "/reject" {
				w.WriteHeader(409)
				return
			}
			w.WriteHeader(201)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<!doctype html><title>Clean</title><link rel="icon" href="data:,">
			<button onclick="fetch(location.pathname,{method:'POST'}).then(()=>this.textContent='Done')">Send</button>
			<script>
			if (localStorage.test || document.cookie) document.title = 'Crossed'
			document.cookie = 'test=' + location.pathname.slice(1)
			localStorage.test = 'set'
			</script>`)
	}))
	defer srv.Close()
	run := func(ctx context.Context, path string) Report {
		condition := &Check{Kind: "response", Method: "POST", Path: path, Status: 201}
		if path == "/hold" {
			condition = &Check{Kind: "text", Value: "Never"}
		}
		return p.Run(ctx, Case{Steps: []Step{
			{Op: "navigate", URL: srv.URL + path, Expect: &Check{Kind: "title", Value: "Clean"}},
			{Op: "click", Target: "button", Expect: condition},
			{Op: "expect", Expect: &Check{Kind: "exact_text", Target: "button", Value: "Done"}},
			{Op: "expect", Expect: &Check{Kind: "requests", Method: "POST", Path: path, Value: "1"}},
			{Op: "expect", Expect: &Check{Kind: "no_console_errors"}},
		}})
	}
	start := time.Now()
	next := start
	n, rejected, cancelled := 0, 0, 0
	sample := func() {
		runtime.GC()
		var stats runtime.MemStats
		runtime.ReadMemStats(&stats)
		t.Logf("elapsed=%s cases=%d writes=%d crossed=%d rejected=%d cancelled=%d contexts=0 heap=%d objects=%d goroutines=%d",
			time.Since(start).Round(time.Second), n*2, committed.Load(), crossed.Load(), rejected, cancelled,
			stats.HeapAlloc, stats.HeapObjects, runtime.NumGoroutine())
	}
	ctx, stop := context.WithTimeout(t.Context(), duration)
	defer stop()
	tick := time.NewTicker(5 * time.Second)
	defer tick.Stop()
	for {
		path := []string{"/ok", "/reject", "/hold"}[n%3]
		r, peer := runPair(t, run, path, ack)
		if !peer.Passed || r.CleanupFailed || peer.CleanupFailed {
			t.Fatalf("round %d peer=%+v case=%+v", n, peer, r)
		}
		switch path {
		case "/ok":
			if !r.Passed {
				t.Fatalf("expected a successful order: %+v", r)
			}
		case "/reject":
			if r.Passed || r.Code != "mismatch" || len(r.Steps) != 2 || r.Steps[1].Observed != "409" {
				t.Fatalf("unexpected rejected order result: %+v", r)
			}
			rejected++
		case "/hold":
			if r.Passed || r.Code != "cancelled" || len(r.Steps) != 2 || r.Steps[1].State != "unknown" {
				t.Fatalf("unexpected interrupted order result: %+v", r)
			}
			cancelled++
		}
		n++
		if crossed.Load() != 0 || committed.Load() != int64(2*n) {
			t.Fatalf("round %d writes=%d crossed=%d", n, committed.Load(), crossed.Load())
		}
		assertClean(t, p)
		if time.Now().After(next) {
			sample()
			next = next.Add(5 * time.Minute)
		}
		select {
		case <-ctx.Done():
			sample()
			return
		case <-tick.C:
		}
	}
}

// The duration bounds new work. In-flight cases retain their ordinary
// deadlines so the final pair gets a complete verdict and release check.
func runPair(t *testing.T, run func(context.Context, string) Report, path string, ack <-chan struct{}) (Report, Report) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	first, peer := make(chan Report, 1), make(chan Report, 1)
	go func() { first <- run(ctx, path) }()
	go func() { peer <- run(t.Context(), "/peer") }()
	if path == "/hold" {
		select {
		case <-ack:
			cancel()
		case early := <-first:
			t.Fatalf("no server acknowledgement: %+v", early)
		}
	}
	return <-first, <-peer
}

package scenario

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func TestWebDriverRefusesNonLocalOrForeignSession(t *testing.T) {
	for _, raw := range []string{"http://example.test:4444", "http://127.0.0.1:4444/session/other", "https://127.0.0.1:4444", "http://localhost", "http://127.0.0.1:4444?a=1"} {
		if _, err := WebDriver("firefox", raw); err == nil {
			t.Errorf("accepted driver %s", raw)
		}
	}
	if _, err := WebDriver("unknown", "http://[::1]:4444"); err == nil {
		t.Fatal("unexpected fallback")
	}
}

func TestWebDriverDisposesSessionAcrossSetupRaces(t *testing.T) {
	for _, tc := range []struct {
		name, browser, code  string
		cancel, cleanupError bool
	}{
		{"wrong-browser", "different", "unsupported", false, false},
		{"cancelled-start", "firefox", "cancelled", true, false},
		{"pass", "firefox", "", false, false},
		{"failed-cleanup", "firefox", "cleanup_failed", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var deletes, navigations atomic.Int32
			service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.Method + " " + r.URL.Path {
				case "POST /session":
					if tc.cancel {
						cancel()
					}
					fmt.Fprintf(w, `{"value":{"sessionId":"own","capabilities":{"browserName":%q}}}`, tc.browser)
				case "POST /session/own/url":
					navigations.Add(1)
					fmt.Fprint(w, `{"value":null}`)
				case "POST /session/own/execute/sync":
					fmt.Fprint(w, `{"value":{"match":true,"actual":"title"}}`)
				case "DELETE /session/own":
					deletes.Add(1)
					if tc.cleanupError {
						w.WriteHeader(http.StatusInternalServerError)
					}
					fmt.Fprint(w, `{"value":null}`)
				default:
					t.Errorf("foreign request %s %s", r.Method, r.URL.Path)
				}
			}))
			defer service.Close()
			run, err := WebDriver("firefox", service.URL)
			if err != nil {
				t.Fatal(err)
			}
			c := Case{Steps: []Step{{Op: "navigate", URL: "https://fixture.test/", Expect: &Check{Kind: "title", Value: "Ready"}}}}
			report := run(ctx, c)
			if report.Passed != (tc.code == "") || report.Code != tc.code || deletes.Load() != 1 || report.CleanupFailed != tc.cleanupError {
				t.Fatalf("report %+v, deleted=%d", report, deletes.Load())
			}
			if (tc.cancel || tc.code == "unsupported") && navigations.Load() != 0 {
				t.Fatal("unexpected navigation after cancellation or mismatch")
			}
		})
	}
}

func TestMissingBiDiDoesNotPretendToVerify(t *testing.T) {
	var commands atomic.Int32
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		commands.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
		fmt.Fprint(w, `{"value":{"error":"session not created","message":"Failed to match capabilities"}}`)
	}))
	defer service.Close()
	run, err := WebDriver("webkit", service.URL)
	if err != nil {
		t.Fatal(err)
	}
	report := run(t.Context(), networkCase())
	if report.Passed || report.Code != "unsupported" || commands.Load() != 1 {
		t.Fatalf("no silent fallback: %+v", report)
	}
}

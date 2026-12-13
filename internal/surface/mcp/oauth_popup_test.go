package mcp

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"
)

// oauthSites serves an application and an identity provider on two sites. The
// provider reports to its opener, then closes itself, as OAuth popups do.
func oauthSites(t *testing.T) string {
	t.Helper()
	page := func(html string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprint(w, "<!doctype html>"+html)
		}
	}
	idp := http.NewServeMux()
	idp.HandleFunc("/auth", page(`<title>consent</title>
<script>const done = () => { opener.postMessage('signed in', '*'); close(); };</script>
<button type=button onclick="done()">Allow</button>
<button type=button onclick="setTimeout(done, 700)">Allow later</button>
<input aria-label=Password onkeydown="if (event.key === 'Enter') done()">`))
	idp.HandleFunc("/button", page(`<button type=button onclick="open('/auth', 'oauth', 'width=500,height=600')">Framed login</button>
<script>addEventListener('message', e => parent.postMessage(e.data, '*'));</script>`))
	provider := httptest.NewServer(idp)
	t.Cleanup(provider.Close)
	app := httptest.NewServer(page(fmt.Sprintf(`<title>app</title><p id=state>signed out</p>
<script>
const login = () => open('%[1]s/auth', 'oauth', 'width=500,height=600');
addEventListener('message', e => { if (e.origin === '%[1]s') state.textContent = e.data; });
</script>
<button type=button onclick="login()">Login</button>
<button type=button onclick="setTimeout(login, 700)">Late login</button>
<iframe src="%[1]s/button"></iframe>`, provider.URL)))
	t.Cleanup(app.Close)
	return strings.Replace(app.URL, "127.0.0.1", "localhost", 1)
}

func refNamed(t *testing.T, snapshot, name string) string {
	t.Helper()
	m := regexp.MustCompile(`"ref":"(@\d+)","role":"[a-z]+","name":"` + regexp.QuoteMeta(name) + `"`).FindStringSubmatch(snapshot)
	if m == nil {
		t.Fatalf("no ref named %q in %s", name, snapshot)
	}
	return m[1]
}

func TestOAuthPopupReturnsToOpener(t *testing.T) {
	if testing.Short() {
		t.Skip("requires Chrome")
	}
	for _, stealth := range []bool{false, true} {
		for _, tc := range []struct{ login, consent string }{
			{"Login", "Allow"},
			{"Login", "Allow later"},
			{"Login", "Password"},
			{"Login", "Password by press"},
			{"Framed login", "Allow"},
			{"Late login", "Allow"},
		} {
			t.Run(fmt.Sprintf("stealth=%v/%s/%s", stealth, tc.login, tc.consent), func(t *testing.T) {
				url := oauthSites(t)
				s := New(Options{Headless: true, Stealth: stealth})
				defer s.Close()
				snapshot := func(args map[string]any) string {
					t.Helper()
					failed, text := callTool(t, s.handleSnapshot, args)
					if failed {
						t.Fatal(text)
					}
					return text
				}
				first := snapshot(map[string]any{"url": url, "wait": "load"})
				opener := s.Diagnostics().TargetID
				failed, text := callTool(t, s.handleClick, map[string]any{"ref": refNamed(t, first, tc.login)})
				if failed {
					t.Fatal(text)
				}
				if tc.login == "Late login" {
					// The click is over before the popup opens: the snapshot must
					// say where it is, and must not move the agent by itself.
					time.Sleep(1200 * time.Millisecond)
					warned := snapshot(nil)
					m := regexp.MustCompile(`opened a popup in tab (\d+)`).FindStringSubmatch(warned)
					if m == nil {
						t.Fatalf("late popup not reported: %s", warned)
					}
					var index int
					if err := json.Unmarshal([]byte(m[1]), &index); err != nil {
						t.Fatal(err)
					}
					if failed, text := callTool(t, s.handleTabs, map[string]any{"action": "switch", "index": index}); failed {
						t.Fatal(text)
					}
				} else if !strings.Contains(text, "popup opened") {
					t.Fatalf("click did not report the popup: %s", text)
				}
				if s.Diagnostics().TargetID == opener {
					t.Fatal("still on the opener, want the popup")
				}

				control, byPress := strings.CutSuffix(tc.consent, " by press")
				ref := refNamed(t, snapshot(nil), control)
				switch {
				case byPress:
					failed, text = callTool(t, s.handlePress, map[string]any{"key": "Enter", "ref": ref})
				case control == "Password":
					failed, text = callTool(t, s.handleType, map[string]any{"ref": ref, "text": "x", "submit": true})
				default:
					failed, text = callTool(t, s.handleClick, map[string]any{"ref": ref})
				}
				if failed {
					t.Fatalf("an action that closes its popup must not fail: %s", text)
				}
				time.Sleep(1200 * time.Millisecond)
				final := snapshot(nil)
				if !strings.Contains(final, "signed in") {
					t.Fatalf("opener did not receive the sign-in: %s", final)
				}
				if got := s.Diagnostics().TargetID; got != opener {
					t.Fatalf("target = %s, want the opener %s", got, opener)
				}
				if tabs := listedTabs(t, s); len(tabs) != 1 {
					t.Fatalf("want only the opener left, got %+v", tabs)
				}
			})
		}
	}
}

// A tab that is not a popup keeps the previous recovery: a fresh page.
func TestClosedPlainTabDoesNotReturnToAnotherTab(t *testing.T) {
	if testing.Short() {
		t.Skip("requires Chrome")
	}
	s := New(Options{Headless: true})
	defer s.Close()
	if failed, text := callTool(t, s.handleNavigate, map[string]any{"url": "data:text/html,<title>one</title>"}); failed {
		t.Fatal(text)
	}
	first := s.Diagnostics().TargetID
	if failed, text := callTool(t, s.handleTabs, map[string]any{"action": "new", "url": "data:text/html,<title>two</title>"}); failed {
		t.Fatal(text)
	}
	if err := s.page.Close(); err != nil {
		t.Fatal(err)
	}
	if failed, text := callTool(t, s.handleSnapshot, nil); failed {
		t.Fatal(text)
	}
	if got := s.Diagnostics().TargetID; got == first {
		t.Fatal("recovery took over a tab that did not open the closed one")
	}
}

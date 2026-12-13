package engine

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

func TestLanguageListDropsWeights(t *testing.T) {
	if got := languageList(defaultAcceptLanguage); got != "fr-FR,fr,en-US,en" {
		t.Fatalf("languageList = %q", got)
	}
}

func TestInstallsDefaultProfile(t *testing.T) {
	for _, tc := range []struct {
		name string
		opts BrowserOpts
		want bool
	}{
		{"launched headless", BrowserOpts{Headless: true}, true},
		{"launched invisible", BrowserOpts{Invisible: true}, true},
		{"launched visible", BrowserOpts{}, false},
		{"connected", BrowserOpts{ConnectURL: "ws://x", Headless: true}, false},
		{"connected on request", BrowserOpts{ConnectURL: "ws://x", ApplyProfile: true}, true},
	} {
		if got := installsDefaultProfile(tc.opts); got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}

// A visible Chrome must describe itself consistently: the version it runs, in
// the UA and in Client Hints, and no header a normal window would not send.
func TestVisibleChromeKeepsItsIdentity(t *testing.T) {
	if testing.Short() || os.Getenv("GHOSTCHROME_TEST_HEADED") != "1" {
		t.Skip("opens a window: set GHOSTCHROME_TEST_HEADED=1")
	}
	headers := make(chan http.Header, 8)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		headers <- r.Header.Clone()
		fmt.Fprint(w, "<!doctype html><title>identity</title>")
	}))
	defer srv.Close()
	dir, err := os.MkdirTemp("", "gc-identity-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	b, err := NewBrowserWith(BrowserOpts{TimeoutSec: 30, UserDataDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	page, err := b.Page()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Navigate(page, srv.URL, "load"); err != nil {
		t.Fatal(err)
	}
	major, _ := detectChromeVersion(page)
	h := <-headers
	if !strings.Contains(h.Get("User-Agent"), "Chrome/"+major+".") || !strings.Contains(h.Get("Sec-Ch-Ua"), `v="`+major+`"`) {
		t.Fatalf("Chrome %s describes itself as UA %q, hints %q", major, h.Get("User-Agent"), h.Get("Sec-Ch-Ua"))
	}
	if h.Get("DNT") != "" {
		t.Fatalf("unexpected DNT header %q", h.Get("DNT"))
	}

	// An adopted sign-in popup must be the same browser as its opener, also for
	// a second session working in this Chrome.
	const identity = `navigator.userAgent + navigator.languages + screen.width + 'x' + devicePixelRatio`
	want, err := EvalJS(page, identity, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	mark := PopupMark(page)
	if _, err := EvalJS(page, `void window.open(location.href, 'popup', 'width=500,height=600')`, "", nil); err != nil {
		t.Fatal(err)
	}
	popup := TakePopup(page, mark, 3*time.Second)
	if popup == nil {
		t.Fatal("no popup")
	}
	if got, err := EvalJS(popup, identity, "", nil); err != nil || got != want {
		t.Fatalf("popup identity %q, opener %q, err %v", got, want, err)
	}
	ws, err := ProfileOwnerEndpoint(dir, 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	guest, err := NewBrowserWith(BrowserOpts{ConnectURL: ws, AttachFresh: true, VisibleOwner: true, TimeoutSec: 30})
	if err != nil {
		t.Fatal(err)
	}
	defer guest.Close()
	joined, err := guest.Page()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Navigate(joined, srv.URL, "load"); err != nil {
		t.Fatal(err)
	}
	if got, err := EvalJS(joined, identity, "", nil); err != nil || got != want {
		t.Fatalf("guest identity %q, owner %q, err %v", got, want, err)
	}
}

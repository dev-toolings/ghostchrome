package engine

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/dev-toolings/ghostchrome/internal/core/policy"
)

func TestReadHTMLText(t *testing.T) {
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Cookie") != "" {
			t.Error("stateless read sent cookies")
		}
		if r.URL.Path == "/" {
			// A Secure cookie would be ignored on this HTTP loopback fixture
			// even if a future regression installed a cookie jar.
			w.Header().Set("Set-Cookie", "test=unused; HttpOnly; SameSite=Strict")
			http.Redirect(w, r, "/article", http.StatusFound)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, `<!doctype html><title>Articles</title><style>hidden</style>
		<h1>Café &amp; thé</h1><p hidden>hidden</p><div aria-hidden="true"><div>hidden</div>hidden</div>
		<input hidden value="hidden"><img hidden alt="hidden">
		<template>hidden</template><script>hidden</script><button>Lire</button>`)
	}))
	defer site.Close()
	got, err := ReadHTMLText(t.Context(), site.URL, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if got.Text != "Café & thé\nLire" || got.Page.Title != "Articles" || got.Page.Status != 200 || got.Page.URL != site.URL+"/article" {
		t.Fatalf("unexpected source text: %+v", got)
	}
}

func TestReadHTMLTextPolicy(t *testing.T) {
	var requests atomic.Int32
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		http.Redirect(w, r, "/next", http.StatusFound)
	}))
	defer site.Close()
	for _, limit := range []*policy.Policy{
		{BlockedDomains: []string{"127.0.0.1"}},
		{MaxNavigations: 1},
	} {
		if _, err := ReadHTMLText(t.Context(), site.URL, "", limit); !errors.Is(err, policy.ErrPolicyDenied) {
			t.Fatalf("expected navigation policy denial, got %v", err)
		}
	}
	if requests.Load() != 1 {
		t.Fatalf("blocked initial URL or redirect was fetched, requests=%d", requests.Load())
	}
	for _, raw := range []string{"", "file:///test", "http://user@localhost/"} {
		if _, err := ReadHTMLText(t.Context(), raw, "", nil); err == nil {
			t.Error("accepted unsupported URL")
		}
	}
}

func TestReadHTMLTextRejectsNonHTMLAndOversize(t *testing.T) {
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/large" {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprint(w, strings.Repeat("x", 4<<20+1))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, "{}")
	}))
	defer site.Close()
	for _, suffix := range []string{"/large", "/json"} {
		if _, err := ReadHTMLText(t.Context(), site.URL+suffix, "", nil); err == nil {
			t.Errorf("expected %s to be rejected", suffix)
		}
	}
}

func BenchmarkReadHTMLText(b *testing.B) {
	body := "<!doctype html><title>Catalog</title>" + strings.Repeat(
		`<article><a href="/detail">Details</a><p>In stock</p></article>`, 10000)
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = fmt.Fprint(w, body)
	}))
	defer site.Close()
	b.ReportAllocs()
	b.SetBytes(int64(len(body)))
	for b.Loop() {
		got, err := ReadHTMLText(b.Context(), site.URL, "", nil)
		if err != nil || strings.Count(got.Text, "In stock") != 10000 {
			b.Fatalf("incomplete document: %v", err)
		}
	}
}

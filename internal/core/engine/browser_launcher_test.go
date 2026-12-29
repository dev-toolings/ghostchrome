package engine

import (
	"runtime"
	"strings"
	"testing"

	"github.com/go-rod/rod/lib/launcher"
	"github.com/go-rod/rod/lib/launcher/flags"
)

func TestNewLauncherProxyDoesNotIgnoreCertErrors(t *testing.T) {
	const proxy = "http://127.0.0.1:8080"

	t.Run("proxy alone keeps TLS verification", func(t *testing.T) {
		l := NewLauncher(LauncherOpts{Proxy: proxy})
		if !l.Has(flags.ProxyServer) {
			t.Fatal("expected --proxy-server to be set")
		}
		if got := l.Get(flags.ProxyServer); got != proxy {
			t.Fatalf("proxy-server = %q, want %q", got, proxy)
		}
		assertNoIgnoreCertificateErrors(t, l)
	})

	t.Run("proxy plus IgnoreCertErrors sets the Chromium flag", func(t *testing.T) {
		l := NewLauncher(LauncherOpts{Proxy: proxy, IgnoreCertErrors: true})
		if !l.Has("ignore-certificate-errors") {
			t.Fatal("expected --ignore-certificate-errors when IgnoreCertErrors is true")
		}
	})

	t.Run("IgnoreCertErrors without proxy still works", func(t *testing.T) {
		l := NewLauncher(LauncherOpts{IgnoreCertErrors: true})
		if l.Has(flags.ProxyServer) {
			t.Fatal("did not expect --proxy-server")
		}
		if !l.Has("ignore-certificate-errors") {
			t.Fatal("expected --ignore-certificate-errors when IgnoreCertErrors is true")
		}
	})

	t.Run("empty opts do not skip TLS", func(t *testing.T) {
		l := NewLauncher(LauncherOpts{})
		assertNoIgnoreCertificateErrors(t, l)
	})
}

func assertNoIgnoreCertificateErrors(t *testing.T, l *launcher.Launcher) {
	t.Helper()
	if l.Has("ignore-certificate-errors") {
		t.Fatal("proxy must not set --ignore-certificate-errors unless IgnoreCertErrors is true")
	}
	for _, arg := range l.FormatArgs() {
		name, _, ok := splitChromiumArg(arg)
		if ok && name == "ignore-certificate-errors" {
			t.Fatalf("FormatArgs included %q", arg)
		}
		if strings.Contains(arg, "ignore-certificate-errors") {
			t.Fatalf("FormatArgs included %q", arg)
		}
	}
}

// HeadlessNew(false) deletes rod's --headless flag; calling it after
// Headless(true) left every macOS "headless" Chrome visible.
func TestNewLauncherHeadlessFlag(t *testing.T) {
	cases := []struct {
		name string
		opts LauncherOpts
		want string // "" = absent, "set" = legacy flag, "new" = --headless=new
	}{
		{"headed", LauncherOpts{}, ""},
		{"headless", LauncherOpts{Headless: true}, map[bool]string{true: "set", false: "new"}[runtime.GOOS == "darwin"]},
		{"invisible", LauncherOpts{Invisible: true}, map[bool]string{true: "set", false: ""}[runtime.GOOS == "darwin"]},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			l := NewLauncher(tc.opts)
			if l.Has("site-per-process") != (tc.name == "headless") {
				t.Fatal("only headless launches must explicitly request site isolation")
			}
			values, has := l.GetFlags(flags.Headless)
			isNew := has && len(values) == 1 && values[0] == "new"
			switch {
			case tc.want == "" && has:
				t.Fatalf("--headless%v set, want headed", values)
			case tc.want == "set" && (!has || isNew):
				t.Fatalf("want legacy --headless, has=%v values=%v", has, values)
			case tc.want == "new" && !isNew:
				t.Fatalf("--headless%v, want --headless=new", values)
			}
		})
	}
}

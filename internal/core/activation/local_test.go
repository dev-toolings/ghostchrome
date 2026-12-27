package activation

import (
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func privateHome(t *testing.T) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("user socket activation is Unix-only")
	}
	home, err := os.MkdirTemp("/tmp", "gc-control-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	if err = os.MkdirAll(Dir(home), 0700); err != nil {
		t.Fatal(err)
	}
	return home
}

func TestConnectionValidatesPrivateLoopback(t *testing.T) {
	home := privateHome(t)
	dir := Dir(home)
	meta := filepath.Join(dir, "connection.json")
	token := filepath.Join(dir, "token")
	key := strings.Repeat("x", 52)
	if err := os.WriteFile(token, []byte(key), 0600); err != nil {
		t.Fatal(err)
	}
	c := Connection{Binary: "/bin/ghostchrome-mcp", Label: "org.ghostchrome." + strings.Repeat("e", 26)}
	write := func() {
		raw, _ := json.Marshal(c)
		if err := os.WriteFile(meta, raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, url := range []string{"http://0.0.0.0:9090/mcp", "http://127.0.0.1:0/mcp", "http://localhost:1234/mcp", "http://127.0.0.1:9090/mcp?q", "http://127.0.0.1:60000/mcp"} {
		c.URL = url
		write()
		_, value, err := Load(home)
		if strings.Contains(url, ":60000/") {
			if err != nil || value != key {
				t.Fatal("valid endpoint rejected")
			}
		} else if err == nil || value != "" {
			t.Fatal("unsafe endpoint accepted")
		}
	}
	if err := os.Chmod(token, 0644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Load(home); err == nil {
		t.Fatal("exposed credential accepted")
	}
	if err := os.Remove(token); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(meta, token); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Load(home); err == nil {
		t.Fatal("symlink accepted")
	}
}

func TestControlDiagnosticsDoNotWakeTCPOrTrustStalePID(t *testing.T) {
	home := privateHome(t)
	path := filepath.Join(Dir(home), "status.json")
	if err := os.WriteFile(path, []byte(`{"pid":1}`), 0600); err != nil {
		t.Fatal(err)
	}
	for _, gc := range []bool{false, true} {
		if s, err := Inspect(home, gc); err != nil || s.Reason != "dormant" || s.PID != 0 {
			t.Fatal("stale PID used as a live server")
		}
	}
	socket := filepath.Join(Dir(home), "control.sock")
	stale, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	stale.SetUnlinkOnClose(false)
	_ = stale.Close()
	ln, cleanup, err := Control(home)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	if _, _, err := Control(home); err == nil {
		t.Fatal("second worker took over control")
	}
	srv := &http.Server{ReadHeaderTimeout: time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(Status{PID: os.Getpid(), Reason: r.Method + r.URL.Path})
	})}
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ln) }()
	defer func() {
		_ = srv.Close()
		if err := <-done; err != http.ErrServerClosed {
			t.Error(err)
		}
	}()
	for gc, want := range map[bool]string{false: "GET/ps", true: "POST/gc"} {
		s, err := Inspect(home, gc)
		if err != nil || s.PID != os.Getpid() || s.Reason != want {
			t.Fatalf("inspect: %+v %v", s, err)
		}
	}
}

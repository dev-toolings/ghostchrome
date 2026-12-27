package engine

import (
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

func writeActivePort(t *testing.T, dir, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, devToolsActivePort), []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", devToolsActivePort, err)
	}
}

// listeningPort returns a loopback port that accepts connections until the
// test ends.
func listeningPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	return ln.Addr().(*net.TCPAddr).Port
}

// closedPort returns a loopback port nothing listens on.
func closedPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port
}

func TestProfileOwnerEndpoint(t *testing.T) {
	port := listeningPort(t)
	dir := t.TempDir()
	writeActivePort(t, dir, fmt.Sprintf("%d\n/devtools/browser/abc-123\n", port))

	got, err := ProfileOwnerEndpoint(dir, 0)
	want := fmt.Sprintf("ws://127.0.0.1:%d/devtools/browser/abc-123", port)
	if err != nil || got != want {
		t.Fatalf("endpoint = %q, %v; want %q", got, err, want)
	}
}

func TestProfileOwnerEndpointRejectsUnusableFiles(t *testing.T) {
	live := strconv.Itoa(listeningPort(t))
	cases := map[string]string{
		"missing file":   "",
		"port only":      live + "\n",
		"not a port":     "chrome\n/devtools/browser/abc\n",
		"port too large": "70000\n/devtools/browser/abc\n",
		"foreign path":   live + "\n/json/version\n",
		// A Chrome started without remote debugging leaves the file of an
		// earlier run behind: its port no longer answers.
		"stale port": strconv.Itoa(closedPort(t)) + "\n/devtools/browser/abc\n",
	}
	for name, content := range cases {
		dir := t.TempDir()
		if content != "" {
			writeActivePort(t, dir, content)
		}
		if got, err := ProfileOwnerEndpoint(dir, 0); err == nil {
			t.Errorf("%s: endpoint = %q, want an error", name, got)
		}
	}
	if _, err := ProfileOwnerEndpoint("", 0); err == nil {
		t.Error("empty profile dir: want an error")
	}
}

// The Chrome that just took the profile lock writes its endpoint a moment
// later: a guest arriving in between must wait for it instead of failing.
func TestProfileOwnerEndpointWaitsForTheFile(t *testing.T) {
	port := listeningPort(t)
	dir := t.TempDir()
	go func() {
		time.Sleep(200 * time.Millisecond)
		_ = os.WriteFile(filepath.Join(dir, devToolsActivePort), []byte(fmt.Sprintf("%d\n/devtools/browser/late\n", port)), 0o600)
	}()

	got, err := ProfileOwnerEndpoint(dir, 5*time.Second)
	if err != nil {
		t.Fatalf("endpoint: %v", err)
	}
	if want := fmt.Sprintf("ws://127.0.0.1:%d/devtools/browser/late", port); got != want {
		t.Fatalf("endpoint = %q, want %q", got, want)
	}
}

func TestProfileTenants(t *testing.T) {
	dir := t.TempDir()
	if n := ProfileTenants(dir); n != 0 {
		t.Fatalf("profile nobody shared: %d tenants, want 0", n)
	}
	if n := ProfileTenants(""); n != 0 {
		t.Fatalf("no profile: %d tenants, want 0", n)
	}

	first, err := RegisterProfileTenant(dir)
	if err != nil {
		t.Fatalf("register: %v", err)
	}
	second, err := RegisterProfileTenant(dir)
	if err != nil {
		t.Fatalf("register: %v", err)
	}
	// Two servers of one process hold two leases, not one.
	if n := ProfileTenants(dir); n != 2 {
		t.Fatalf("after two registrations: %d tenants, want 2", n)
	}

	first()
	first() // releasing twice is harmless
	if n := ProfileTenants(dir); n != 1 {
		t.Fatalf("after one release: %d tenants, want 1", n)
	}
	second()
	if n := ProfileTenants(dir); n != 0 {
		t.Fatalf("after both releases: %d tenants, want 0", n)
	}

	if _, err := RegisterProfileTenant(""); err == nil {
		t.Fatal("register without a profile: want an error")
	}
}

func TestProfileTenantsRequiresReadableDirectory(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, profileTenantsDir), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if n := ProfileTenants(dir); n != -1 {
		t.Fatalf("unreadable leases: %d tenants, want -1 to prevent shutdown", n)
	}
}

// A guest that was killed cannot drop its lease: it must stop counting as soon
// as its process is gone, or the owner would keep Chrome forever.
func TestProfileTenantsDropsDeadLeases(t *testing.T) {
	dir := t.TempDir()
	cmd := exec.Command("sh", "-c", "exit 0")
	if err := cmd.Run(); err != nil {
		t.Skipf("no probe process: %v", err)
	}
	leases := filepath.Join(dir, profileTenantsDir)
	if err := os.MkdirAll(leases, 0o700); err != nil {
		t.Fatal(err)
	}
	dead := filepath.Join(leases, fmt.Sprintf("%d-1", cmd.Process.Pid))
	stray := filepath.Join(leases, "README")
	for _, path := range []string{dead, stray} {
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	live, err := RegisterProfileTenant(dir)
	if err != nil {
		t.Fatalf("register: %v", err)
	}
	defer live()

	if n := ProfileTenants(dir); n != 1 {
		t.Fatalf("tenants = %d, want only the live one", n)
	}
	if _, err := os.Stat(dead); !os.IsNotExist(err) {
		t.Fatalf("dead lease still present (stat err = %v)", err)
	}
	if _, err := os.Stat(stray); err != nil {
		t.Fatalf("a file that is not a lease was removed: %v", err)
	}
}

func TestProfileStartupLock(t *testing.T) {
	dir := t.TempDir()
	entered := make(chan struct{})
	release := make(chan struct{})
	done := make(chan error, 2)
	go func() {
		done <- WithProfileStartup(dir, func() error {
			close(entered)
			<-release
			return os.ErrInvalid
		})
	}()
	select {
	case <-entered:
	case err := <-done:
		t.Fatalf("first launch did not run: %v", err)
	}
	second := make(chan struct{})
	go func() {
		done <- WithProfileStartup(dir, func() error {
			close(second)
			return nil
		})
	}()
	select {
	case <-second:
		t.Error("overlapping launches on a single profile")
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	e1, e2 := <-done, <-done
	if (e1 != os.ErrInvalid || e2 != nil) && (e2 != os.ErrInvalid || e1 != nil) {
		t.Fatalf("expected one failed and one successful launch, got %v, %v", e1, e2)
	}
	if ProfileTenants(dir) != 0 {
		t.Fatal("startup lock counted as a guest")
	}
}

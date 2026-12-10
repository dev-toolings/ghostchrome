package engine

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func writeSingletonLock(t *testing.T, dir, target string) string {
	t.Helper()
	lock := filepath.Join(dir, "SingletonLock")
	if err := os.Symlink(target, lock); err != nil {
		t.Fatalf("write lock: %v", err)
	}
	return lock
}

func TestClearStaleProfileLockRemovesDeadOwner(t *testing.T) {
	dir := t.TempDir()
	// A reaped child is a PID that is guaranteed gone, unlike a guessed number.
	cmd := exec.Command("sh", "-c", "exit 0")
	if err := cmd.Run(); err != nil {
		t.Fatalf("run probe process: %v", err)
	}
	deadPID := cmd.Process.Pid

	host, err := os.Hostname()
	if err != nil {
		t.Fatalf("hostname: %v", err)
	}
	lock := writeSingletonLock(t, dir, fmt.Sprintf("%s-%d", host, deadPID))

	clearStaleProfileLock(dir)

	if _, err := os.Lstat(lock); !os.IsNotExist(err) {
		t.Fatalf("stale lock still present (lstat err = %v)", err)
	}
}

func TestClearStaleProfileLockKeepsLiveOwner(t *testing.T) {
	dir := t.TempDir()
	host, err := os.Hostname()
	if err != nil {
		t.Fatalf("hostname: %v", err)
	}
	lock := writeSingletonLock(t, dir, fmt.Sprintf("%s-%d", host, os.Getpid()))

	clearProfileLockWithin(dir, 0)

	if _, err := os.Lstat(lock); err != nil {
		t.Fatalf("live owner's lock was removed: %v", err)
	}
}

// A session that was just stopped still has a Chrome winding down, so the
// cleanup must wait for the owner instead of giving up on the first check.
func TestClearProfileLockWaitsForOwnerToExit(t *testing.T) {
	if os.Getenv("GHOSTCHROME_TEST_PROFILE_LOCK_OWNER") == "1" {
		// Stay alive until the parent explicitly releases stdin.
		if _, err := io.Copy(io.Discard, os.Stdin); err != nil {
			t.Fatal(err)
		}
		return
	}
	dir := t.TempDir()
	host, err := os.Hostname()
	if err != nil {
		t.Fatalf("hostname: %v", err)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(executable, "-test.run=^TestClearProfileLockWaitsForOwnerToExit$")
	cmd.Env = append(os.Environ(), "GHOSTCHROME_TEST_PROFILE_LOCK_OWNER=1")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = stdin.Close() })
	if err := cmd.Start(); err != nil {
		t.Fatalf("start probe process: %v", err)
	}
	// Reap the child so its PID really disappears from the process table.
	exited := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(exited)
	}()
	t.Cleanup(func() {
		_ = stdin.Close()
		_ = cmd.Process.Kill()
		<-exited
	})
	lock := writeSingletonLock(t, dir, fmt.Sprintf("%s-%d", host, cmd.Process.Pid))

	clearProfileLockWithin(dir, 0)
	if _, err := os.Lstat(lock); err != nil {
		t.Fatalf("lock of a still-running owner was removed: %v", err)
	}

	cleared := make(chan struct{})
	go func() {
		clearProfileLockWithin(dir, 3*time.Second)
		close(cleared)
	}()
	t.Cleanup(func() { <-cleared })
	select {
	case <-cleared:
		t.Fatal("cleanup returned before the live owner was released")
	case <-time.After(100 * time.Millisecond):
	}
	if err := stdin.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-cleared:
	case <-time.After(5 * time.Second):
		t.Fatal("cleanup did not finish after releasing the owner")
	}
	if _, err := os.Lstat(lock); !os.IsNotExist(err) {
		t.Fatalf("lock still present after the owner exited (lstat err = %v)", err)
	}
}

func TestClearStaleProfileLockKeepsForeignHostAndGarbage(t *testing.T) {
	// A foreign host only means another machine on a shared (network) home.
	stubNetworkFS(t, true)
	for _, target := range []string{"some-other-machine-1", "not-a-lock", "host-"} {
		dir := t.TempDir()
		lock := writeSingletonLock(t, dir, target)

		clearProfileLockWithin(dir, 0)

		if _, err := os.Lstat(lock); err != nil {
			t.Fatalf("lock %q was removed: %v", target, err)
		}
	}
}

func TestClearStaleProfileLockIgnoresMissingProfile(t *testing.T) {
	clearStaleProfileLock("")
	clearStaleProfileLock(filepath.Join(t.TempDir(), "does-not-exist"))
}

func TestParseSingletonLock(t *testing.T) {
	tests := []struct {
		target   string
		wantHost string
		wantPID  int
		wantOK   bool
	}{
		{"kev-MS-7B85-2133384", "kev-MS-7B85", 2133384, true},
		{"host-1", "host", 1, true},
		{"host-", "", 0, false},
		{"-42", "", 0, false},
		{"nodash", "", 0, false},
		{"host-abc", "", 0, false},
		// A hostname may itself end with a dash; only the trailing field is a PID.
		{"host--1", "host-", 1, true},
	}
	for _, tc := range tests {
		host, pid, ok := parseSingletonLock(tc.target)
		if ok != tc.wantOK || host != tc.wantHost || pid != tc.wantPID {
			t.Errorf("parseSingletonLock(%q) = (%q, %d, %t), want (%q, %d, %t)",
				tc.target, host, pid, ok, tc.wantHost, tc.wantPID, tc.wantOK)
		}
	}
}

func TestCheckProfileAvailable(t *testing.T) {
	host, err := os.Hostname()
	if err != nil {
		t.Skip("no hostname")
	}

	free := t.TempDir()
	if err := CheckProfileAvailable(free); err != nil {
		t.Fatalf("unlocked profile: %v", err)
	}

	live := t.TempDir()
	if err := os.Symlink(fmt.Sprintf("%s-%d", host, os.Getpid()), filepath.Join(live, "SingletonLock")); err != nil {
		t.Fatal(err)
	}
	if err := CheckProfileAvailable(live); !errors.Is(err, ErrProfileInUse) {
		t.Fatalf("live owner: err = %v, want ErrProfileInUse", err)
	}

	stubNetworkFS(t, true) // a shared home: another machine can hold the lock
	foreign := t.TempDir()
	if err := os.Symlink("some-other-host-123", filepath.Join(foreign, "SingletonLock")); err != nil {
		t.Fatal(err)
	}
	err = CheckProfileAvailable(foreign)
	if !errors.Is(err, ErrProfileInUse) || !errors.Is(err, ErrProfileOtherHost) {
		t.Fatalf("foreign host: err = %v, want ErrProfileInUse and ErrProfileOtherHost", err)
	}
	// A Chrome of this host can be joined; only the other host's cannot.
	if err := CheckProfileAvailable(live); errors.Is(err, ErrProfileOtherHost) {
		t.Fatalf("live local owner: err = %v, must not report another host", err)
	}
}

func stubNetworkFS(t *testing.T, network bool) {
	t.Helper()
	prev := profileOnNetworkFS
	profileOnNetworkFS = func(string) bool { return network }
	t.Cleanup(func() { profileOnNetworkFS = prev })
}

func deadPID(t *testing.T) int {
	t.Helper()
	cmd := exec.Command("sh", "-c", "exit 0")
	if err := cmd.Run(); err != nil {
		t.Fatalf("run probe process: %v", err)
	}
	return cmd.Process.Pid
}

// A laptop's hostname follows its network: a lock written by this machine as
// "macbook-pro.home" is read back while os.Hostname() says "mac1.home". On a
// local disk that lock is this machine's, so a dead owner is cleared and a
// live one is joined, instead of the profile being refused for good.
func TestProfileLockSurvivesHostnameChange(t *testing.T) {
	stubNetworkFS(t, false)
	const oldName = "macbook-pro-de-kevin.home"

	t.Run("dead owner is cleared", func(t *testing.T) {
		dir := t.TempDir()
		lock := writeSingletonLock(t, dir, fmt.Sprintf("%s-%d", oldName, deadPID(t)))
		if err := CheckProfileAvailableNow(dir); err != nil {
			t.Fatalf("CheckProfileAvailableNow = %v, want the stale lock cleared", err)
		}
		if _, err := os.Lstat(lock); !os.IsNotExist(err) {
			t.Fatalf("stale lock still present (lstat err = %v)", err)
		}
	})

	t.Run("live owner is joinable, not another host", func(t *testing.T) {
		dir := t.TempDir()
		writeSingletonLock(t, dir, fmt.Sprintf("%s-%d", oldName, os.Getpid()))
		err := CheckProfileAvailableNow(dir)
		if !errors.Is(err, ErrProfileInUse) || errors.Is(err, ErrProfileOtherHost) {
			t.Fatalf("err = %v, want ErrProfileInUse without ErrProfileOtherHost", err)
		}
	})
}

// On a network filesystem a foreign lock stays foreign, unless the PID is a
// live local process running on that very profile.
func TestLockHostIsLocalOnNetworkFS(t *testing.T) {
	stubNetworkFS(t, true)
	dir := t.TempDir()
	if lockHostIsLocal("other-machine", deadPID(t), dir) {
		t.Fatal("dead PID under another host on a network home must stay foreign")
	}
	// A compound command keeps sh alive with its argv: dash (Debian/Ubuntu
	// /bin/sh) execs a lone "sleep 5" in place, and the profile path vanishes
	// from the command line the check reads.
	cmd := exec.Command("sh", "-c", "sleep 5; true", "--user-data-dir="+dir)
	if err := cmd.Start(); err != nil {
		t.Fatalf("start holder: %v", err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	// Between fork and exec, Linux still reports the test binary's command
	// line: wait for sh to show its own before checking.
	deadline := time.Now().Add(3 * time.Second)
	for {
		if cmdline, _ := processCmdline(cmd.Process.Pid); strings.Contains(cmdline, dir) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("holder never showed the profile path in its command line")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !lockHostIsLocal("other-machine", cmd.Process.Pid, dir) {
		t.Fatal("a live local process on the profile must make the lock local")
	}
}

// The real detection must see a temporary directory as local.
func TestOnNetworkFSLocalTempDir(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("filesystem detection only on darwin and linux")
	}
	if onNetworkFS(t.TempDir()) {
		t.Fatal("a temporary directory was reported as a network filesystem")
	}
}

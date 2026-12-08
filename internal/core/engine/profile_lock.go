package engine

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// clearStaleProfileLock removes a Chrome SingletonLock left behind by a Chrome
// that was killed instead of closed.
//
// Chrome refuses to start on a profile whose SingletonLock exists ("Failed to
// create SingletonLock: File exists" then "Aborting now to avoid profile
// corruption"), and it only cleans the lock up on a graceful exit. A killed
// daemon — `sessions stop`, a crash, a reboot leaving the file behind — would
// therefore break every later command on that session until someone deleted
// the file by hand.
//
// The lock is a symlink named "<hostname>-<pid>". It is only removed when that
// PID is gone: a live owner keeps its lock, and a lock written by another
// machine (shared home directory) is never touched, because a PID number means
// nothing there. See lockHostIsLocal for how "another machine" is decided.
//
// The owner is given a grace period to disappear. A session that was just
// stopped is the common case here: the previous Chrome got its SIGTERM
// milliseconds ago and is still winding down, so a single liveness check would
// see it alive, keep the lock, and the replacement Chrome would abort on it.
const profileLockGrace = 3 * time.Second

func clearStaleProfileLock(profileDir string) {
	clearProfileLockWithin(profileDir, profileLockGrace)
}

func clearProfileLockWithin(profileDir string, grace time.Duration) {
	if profileDir == "" {
		return
	}
	lock := filepath.Join(profileDir, "SingletonLock")
	deadline := time.Now().Add(grace)
	for {
		target, err := os.Readlink(lock)
		if err != nil {
			return // no lock, or not a symlink we understand
		}
		host, pid, ok := parseSingletonLock(target)
		if !ok {
			return
		}
		if !lockHostIsLocal(host, pid, profileDir) {
			return // another machine owns this profile
		}
		if _, alive := processCmdline(pid); !alive {
			_ = os.Remove(lock)
			return
		}
		if time.Now().After(deadline) {
			return // still owned by a live process — not ours to remove
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// lockHostIsLocal reports whether a SingletonLock written under host by pid
// belongs to this machine, so its PID can be checked here.
//
// The hostname alone cannot decide it: a laptop's hostname follows its network
// (DHCP, mDNS; "macbook-pro.home" yesterday, "mac1.home" today), so a lock left
// by a Chrome of this very machine looked foreign, was never cleared, and the
// profile stayed refused for good. A lock is local when its host matches, when
// a live local process with that PID runs on this profile, or when the profile
// sits on a local disk: only a network filesystem can be shared with another
// machine.
func lockHostIsLocal(host string, pid int, profileDir string) bool {
	if host == "" {
		return true
	}
	if local, err := os.Hostname(); err == nil && host == local {
		return true
	}
	if cmdline, alive := processCmdline(pid); alive && strings.Contains(cmdline, profileDir) {
		return true
	}
	return !profileOnNetworkFS(profileDir)
}

// profileOnNetworkFS is replaced in tests to exercise the shared-home path.
var profileOnNetworkFS = onNetworkFS

// parseSingletonLock splits Chrome's "<hostname>-<pid>" lock target. The
// hostname itself may contain dashes, so the PID is taken after the last one.
func parseSingletonLock(target string) (host string, pid int, ok bool) {
	idx := strings.LastIndexByte(target, '-')
	if idx <= 0 || idx == len(target)-1 {
		return "", 0, false
	}
	pid, err := strconv.Atoi(target[idx+1:])
	if err != nil || pid <= 0 {
		return "", 0, false
	}
	return target[:idx], pid, true
}

// ErrProfileInUse reports a persistent profile already opened by a live
// Chrome. Two Chromes cannot share a user-data-dir: the second one hands its
// window to the first and exits, which surfaces as an opaque launch failure.
// A caller that wants the profile anyway joins the Chrome holding it
// (ProfileOwnerEndpoint) unless the error also is ErrProfileOtherHost.
var ErrProfileInUse = errors.New("profile is already in use")

// CheckProfileAvailable clears a stale SingletonLock, then fails with
// ErrProfileInUse when the profile is still owned by a live process on this
// host or locked by another host. A missing or unreadable lock means free.
func CheckProfileAvailable(profileDir string) error {
	return checkProfileAvailableWithin(profileDir, profileLockGrace)
}

// CheckProfileAvailableNow is CheckProfileAvailable without the grace period:
// a holder that is still alive is reported at once. It suits a caller that
// would rather join a live holder than wait for it to leave.
func CheckProfileAvailableNow(profileDir string) error {
	return checkProfileAvailableWithin(profileDir, 0)
}

func checkProfileAvailableWithin(profileDir string, grace time.Duration) error {
	if profileDir == "" {
		return nil
	}
	clearProfileLockWithin(profileDir, grace)
	target, err := os.Readlink(filepath.Join(profileDir, "SingletonLock"))
	if err != nil {
		return nil
	}
	host, pid, ok := parseSingletonLock(target)
	if !ok {
		return nil
	}
	if !lockHostIsLocal(host, pid, profileDir) {
		return fmt.Errorf("%w: %s: %w %s", ErrProfileInUse, profileDir, ErrProfileOtherHost, host)
	}
	return fmt.Errorf("%w: %s is open in Chrome pid %d", ErrProfileInUse, profileDir, pid)
}

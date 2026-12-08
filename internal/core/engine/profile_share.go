package engine

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

// Sharing one persistent profile between several long-lived servers.
//
// Two Chromes cannot open the same user-data-dir, so the first server to need
// the profile launches Chrome and owns the process; every later server attaches
// to that Chrome over CDP and works in a tab of its own. Cookies and logins are
// common to all of them, pages are not.
//
// The owner finds out about its guests through lease files: it must not close
// their tabs or release Chrome while one of them is still at work.

// ErrProfileOtherHost reports a profile locked from another machine (shared
// home directory). Its Chrome listens on that machine's loopback, so it cannot
// be joined from here.
var ErrProfileOtherHost = errors.New("profile is locked by another host")

// devToolsActivePort is the file Chrome writes in its user-data-dir when it is
// started with --remote-debugging-port: the port, then the browser endpoint
// path, one per line.
const devToolsActivePort = "DevToolsActivePort"

// ProfileOwnerEndpoint returns the CDP endpoint of the Chrome that holds
// profileDir. It retries until wait has elapsed, because a Chrome that just
// took the profile lock writes the file a moment later. An endpoint is only
// returned once its port accepts connections: a Chrome started without remote
// debugging leaves the file of an earlier run behind.
func ProfileOwnerEndpoint(profileDir string, wait time.Duration) (string, error) {
	if profileDir == "" {
		return "", errors.New("no profile directory")
	}
	deadline := time.Now().Add(wait)
	for {
		ws, err := readProfileOwnerEndpoint(profileDir)
		if err == nil {
			return ws, nil
		}
		if !time.Now().Before(deadline) {
			return "", fmt.Errorf("the Chrome holding %s exposes no DevTools endpoint: %w", profileDir, err)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func readProfileOwnerEndpoint(profileDir string) (string, error) {
	data, err := os.ReadFile(filepath.Join(profileDir, devToolsActivePort))
	if err != nil {
		return "", err
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) < 2 {
		return "", fmt.Errorf("%s is incomplete", devToolsActivePort)
	}
	port, err := strconv.Atoi(strings.TrimSpace(lines[0]))
	if err != nil || port <= 0 || port > 65535 {
		return "", fmt.Errorf("%s holds no valid port", devToolsActivePort)
	}
	path := strings.TrimSpace(lines[1])
	if !strings.HasPrefix(path, "/devtools/browser/") {
		return "", fmt.Errorf("%s holds no browser endpoint", devToolsActivePort)
	}
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	conn, err := net.DialTimeout("tcp", addr, 500*time.Millisecond)
	if err != nil {
		return "", err
	}
	_ = conn.Close()
	return "ws://" + addr + path, nil
}

// profileTenantsDir sits inside the profile so that it follows the profile it
// describes. Chrome ignores entries it does not know.
const profileTenantsDir = ".ghostchrome-tenants"

var profileTenantSeq atomic.Uint64

// RegisterProfileTenant records that this process works in a Chrome another
// server launched on profileDir. The returned function drops the lease; it is
// safe to call more than once. A lease left behind by a killed process stops
// counting as soon as its PID is gone.
func RegisterProfileTenant(profileDir string) (release func(), err error) {
	if profileDir == "" {
		return nil, errors.New("no profile directory")
	}
	dir := filepath.Join(profileDir, profileTenantsDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	// The sequence keeps two servers of one process apart.
	name := fmt.Sprintf("%d-%d", os.Getpid(), profileTenantSeq.Add(1))
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(time.Now().UTC().Format(time.RFC3339)+"\n"), 0o600); err != nil {
		return nil, err
	}
	return func() { _ = os.Remove(path) }, nil
}

// ProfileTenants counts the live leases on profileDir and removes those whose
// process is gone. A profile nobody ever shared counts zero.
func ProfileTenants(profileDir string) int {
	if profileDir == "" {
		return 0
	}
	dir := filepath.Join(profileDir, profileTenantsDir)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	alive := map[int]bool{}
	count := 0
	for _, e := range entries {
		pidText, _, _ := strings.Cut(e.Name(), "-")
		pid, err := strconv.Atoi(pidText)
		if err != nil || pid <= 0 {
			continue // not a lease
		}
		live, known := alive[pid]
		if !known {
			_, live = processCmdline(pid)
			alive[pid] = live
		}
		if !live {
			_ = os.Remove(filepath.Join(dir, e.Name()))
			continue
		}
		count++
	}
	return count
}

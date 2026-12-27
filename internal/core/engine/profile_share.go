package engine

import (
	"crypto/sha256"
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

// WithProfileStartup serializes the availability check and cold launch across
// MCP processes. A separate lock lets an existing browser release its leases
// while another caller waits for Chrome's profile lock to disappear.
func WithProfileStartup(profileDir string, start func() error) error {
	if profileDir == "" {
		return errors.New("no profile directory")
	}
	dir := filepath.Join(profileDir, profileTenantsDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return lockContinuousLog(filepath.Join(dir, "startup"), start)
}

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
	if err := lockContinuousLog(filepath.Join(dir, "leases"), func() error {
		return os.WriteFile(path, []byte(time.Now().UTC().Format(time.RFC3339)+"\n"), 0o600)
	}); err != nil {
		return nil, err
	}
	return func() { _ = os.Remove(path) }, nil
}

// A transient handoff belongs to exactly one Chrome lifetime. Never store
// the endpoint itself or let a stale file authorize closing a new browser.
func profileHandoffName(endpoint string) string {
	return fmt.Sprintf("handoff-%x", sha256.Sum256([]byte(filepath.Base(endpoint))))
}

func (b *Browser) leaveProfile(profileDir string, release func()) {
	dir := filepath.Join(profileDir, profileTenantsDir)
	marker := filepath.Join(dir, b.profileHandoff)
	owner := b.ownership == OwnershipEphemeral
	err := os.MkdirAll(dir, 0o700)
	if err == nil {
		err = lockContinuousLog(filepath.Join(dir, "leases"), func() error {
			if release != nil {
				release()
			}
			if _, err := os.Stat(marker); !owner && err != nil {
				// A guest cannot take ownership of an arbitrary Chrome.
				b.closeCreatedTabs()
				return nil
			}
			if ProfileTenants(profileDir) != 0 {
				if owner {
					if err := os.WriteFile(marker, nil, 0o600); err != nil {
						return err
					}
				}
				b.closeCreatedTabs()
				return nil
			}
			_ = os.Remove(marker)
			if safe, err := b.canReleaseTabs(false); err != nil || !safe {
				b.closeCreatedTabs()
				return nil
			}
			// A final guest can still have persisted refs in the session.
			for id := range b.createdTabs {
				_ = b.deleteSnapshot(id)
			}
			probe := b.browser.Timeout(5 * time.Second)
			defer probe.CancelTimeout()
			return probe.Close()
		})
	}
	if err != nil {
		// Unknown ownership or an unreachable Chrome: never force termination.
		b.closeCreatedTabs()
	}
}

// ProfileTenants counts the live leases on profileDir and removes those whose
// process is gone. A profile nobody ever shared counts zero. An unreadable
// lease directory returns -1 so only a confirmed zero permits shutdown.
func ProfileTenants(profileDir string) int {
	if profileDir == "" {
		return 0
	}
	dir := filepath.Join(profileDir, profileTenantsDir)
	// On Windows a directory read on a regular file can look like a
	// missing path. Only an absent lease directory means nobody joined.
	info, err := os.Lstat(dir)
	if os.IsNotExist(err) {
		return 0
	}
	if err != nil || !info.IsDir() {
		return -1
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return -1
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

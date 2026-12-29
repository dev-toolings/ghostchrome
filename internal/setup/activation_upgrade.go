package setup

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/dev-toolings/ghostchrome/internal/core/activation"
)

// An upgrade may replace the executable behind a managed socket. Changing
// the endpoint, its owner or its clients still requires explicit deactivation.
func prepareMCPUpgrade(paths Paths, clients []string) (*activation.Connection, []string, error) {
	if _, err := os.Lstat(activation.Dir(paths.Home)); errors.Is(err, os.ErrNotExist) {
		return nil, clients, nil
	} else if err != nil {
		return nil, nil, err
	}
	info, _, err := activation.Load(paths.Home)
	if err != nil {
		return nil, nil, err
	}
	m, err := ReadManifest(paths)
	if err != nil {
		return nil, nil, err
	}
	if m == nil || m.Mode != setupModeMCP || m.Binary != paths.MCP || info.Binary != paths.MCP ||
		!setupManagedMap(m)[paths.MCP] || len(m.Clients) == 0 {
		return nil, nil, errors.New("on-demand MCP upgrade requires the managed server at its original path")
	}
	installed, err := ParseClients(strings.Join(m.Clients, ","))
	if err != nil {
		return nil, nil, err
	}
	slices.Sort(m.Clients)
	if !slices.Equal(installed, m.Clients) {
		return nil, nil, errors.New("invalid installed MCP client set")
	}
	if clients != nil && !slices.Equal(clients, m.Clients) {
		return nil, nil, errors.New("deactivate on-demand MCP before changing the installed clients")
	}
	// Validate the transport fields without ever applying the reverse edit.
	if _, err = registrations(paths, &info, false); err != nil {
		return nil, nil, err
	}
	return &info, m.Clients, nil
}

// Keep the socket and its credentials in place. A dormant service will
// already use the replacement on its next call. A live one must prove it
// has switched versions before setup reports success.
func reloadMCPWorker(home string, info activation.Connection, version string) error {
	old, err := activation.Inspect(home, false)
	if err != nil || old.Reason == "dormant" || old.Version == version {
		return err
	}
	if old.PID <= 0 {
		return errors.New("missing on-demand worker identity")
	}
	deadline := time.Now().Add(2 * time.Minute)
	if _, err = activation.Drain(home); errors.Is(err, activation.ErrReloadUnsupported) {
		err = stopLegacyWorker(home, info, old.PID, deadline)
	}
	if err != nil {
		return err
	}
	var wake net.Conn
	for time.Now().Before(deadline) {
		current, err := activation.Inspect(home, false)
		if err != nil {
			return err
		}
		if current.PID > 0 && current.PID != old.PID && current.Reason != "stopping" {
			if current.Version != version {
				return fmt.Errorf("worker reports %s, expected %s", current.Version, version)
			}
			return nil
		}
		if current.Reason == "dormant" && wake == nil {
			// A connection alone wakes the OS listener without creating an
			// MCP session, launching Chrome or replaying a client's request.
			endpoint, err := url.Parse(info.URL)
			if err != nil {
				return err
			}
			wake, err = net.DialTimeout("tcp4", endpoint.Host, 5*time.Second)
			if err != nil {
				return err
			}
			defer wake.Close()
		}
		time.Sleep(100 * time.Millisecond)
	}
	return errors.New("timed out waiting for the replacement MCP worker")
}

// Older workers have no private drain route. Stop only the validated user
// service after its active calls finish. Never signal a PID from a file.
func stopLegacyWorker(home string, info activation.Connection, pid int, deadline time.Time) error {
	for time.Now().Before(deadline) {
		state, err := activation.Inspect(home, false)
		if err != nil || state.PID != pid || state.Reason == "stopping" {
			return err
		}
		if state.Active == 0 {
			switch runtime.GOOS {
			case "linux":
				return serviceCommand("/usr/bin/systemctl", "--user", "stop", info.Label+".service")
			case "darwin":
				return serviceCommand("/bin/launchctl", "kill", "SIGTERM", "gui/"+strconv.Itoa(os.Getuid())+"/"+info.Label)
			default:
				return errors.New("unsupported socket manager")
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	return errors.New("previous MCP worker still has calls in progress")
}

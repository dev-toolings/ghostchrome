// Package activation handles the private, per-user sockets of the on-demand
// MCP transport. The system owns the public listener between invocations.
package activation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Connection is public metadata. The bearer credential is stored separately.
type Connection struct {
	URL     string   `json:"url"`
	Label   string   `json:"label"`
	Binary  string   `json:"binary"`
	Clients []string `json:"clients,omitempty"`
	Stealth bool     `json:"stealth,omitempty"`
}

// Status deliberately excludes credentials, session handles and page content.
type Status struct {
	PID       int        `json:"pid"`
	Version   string     `json:"version,omitempty"`
	RSSKiB    int        `json:"rss_kib"`
	Reason    string     `json:"reason"`
	Sessions  int        `json:"sessions"`
	Active    int        `json:"active_calls"`
	LastTool  *time.Time `json:"last_tool_at,omitempty"`
	Collected int        `json:"collected"`
}

func Dir(home string) string { return filepath.Join(home, ".ghostchrome", "on-demand") }

var labelPattern = regexp.MustCompile(`^org\.ghostchrome\.[a-z2-7]{26}$`)

func Load(home string) (Connection, string, error) {
	var c Connection
	dir := Dir(home)
	if err := private(dir, true); err != nil {
		return c, "", err
	}
	read := func(name string) ([]byte, error) {
		path := filepath.Join(dir, name)
		if err := private(path, false); err != nil {
			return nil, err
		}
		return os.ReadFile(path)
	}
	raw, err := read("connection.json")
	if err != nil {
		return c, "", err
	}
	if err = json.Unmarshal(raw, &c); err != nil {
		return c, "", errors.New("invalid on-demand metadata")
	}
	addr := strings.TrimSuffix(strings.TrimPrefix(c.URL, "http://127.0.0.1:"), "/mcp")
	port, err := strconv.ParseUint(addr, 10, 16)
	if err != nil || port == 0 || c.URL != fmt.Sprintf("http://127.0.0.1:%d/mcp", port) || !filepath.IsAbs(c.Binary) ||
		!labelPattern.MatchString(c.Label) {
		return c, "", errors.New("invalid on-demand endpoint")
	}
	key, err := read("token")
	if err != nil {
		return c, "", err
	}
	if len(key) < 32 || len(key) > 128 || strings.ContainsAny(string(key), " \t\r\n") {
		return c, "", errors.New("invalid on-demand credential")
	}
	return c, string(key), nil
}

func private(path string, dir bool) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if info.Mode().Perm()&0077 != 0 || info.IsDir() != dir || (!dir && !info.Mode().IsRegular()) {
		return fmt.Errorf("expected a private %s", filepath.Base(path))
	}
	return nil
}

// Listener accepts exactly one pre-bound loopback socket. launchd's wait
// service passes it on standard input. systemd starts its descriptors at 3.
func Listener(url string) (net.Listener, error) {
	var f *os.File
	switch runtime.GOOS {
	case "darwin":
		f = os.Stdin
	case "linux":
		if os.Getenv("LISTEN_PID") != strconv.Itoa(os.Getpid()) || os.Getenv("LISTEN_FDS") != "1" {
			return nil, errors.New("expected one socket from systemd")
		}
		f = os.NewFile(3, "systemd")
		if f == nil {
			return nil, errors.New("missing activation socket")
		}
		defer f.Close()
	default:
		return nil, errors.New("on-demand activation requires macOS or Linux")
	}
	ln, err := net.FileListener(f)
	if err != nil {
		return nil, fmt.Errorf("read activation listener: %w", err)
	}
	addr, ok := ln.Addr().(*net.TCPAddr)
	if !ok || !addr.IP.Equal(net.IPv4(127, 0, 0, 1)) || "http://"+ln.Addr().String()+"/mcp" != url {
		ln.Close()
		return nil, errors.New("unexpected activation listener")
	}
	return ln, nil
}

// Control uses a separate owner-only local socket. Diagnostics must never
// connect to the activation port, even when a previous process crashed.
func Control(home string) (net.Listener, func(), error) {
	dir := Dir(home)
	if err := private(dir, true); err != nil {
		return nil, nil, err
	}
	path := filepath.Join(dir, "control.sock")
	if st, err := os.Lstat(path); err == nil {
		if st.Mode()&os.ModeSocket == 0 {
			return nil, nil, errors.New("unsafe control socket path")
		}
		conn, err := net.DialTimeout("unix", path, time.Second)
		if err == nil {
			conn.Close()
			return nil, nil, errors.New("on-demand worker already running")
		}
		if !errors.Is(err, syscall.ECONNREFUSED) {
			return nil, nil, err
		}
		if err = os.Remove(path); err != nil {
			return nil, nil, err
		}
	}
	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, nil, err
	}
	status := filepath.Join(dir, "status.json")
	tmp, err := os.CreateTemp(dir, ".status-*")
	if err == nil {
		defer os.Remove(tmp.Name())
		err = json.NewEncoder(tmp).Encode(struct {
			PID int `json:"pid"`
		}{os.Getpid()})
		closeErr := tmp.Close()
		if err == nil {
			err = closeErr
		}
		if err == nil {
			err = os.Rename(tmp.Name(), status)
		}
	}
	if err != nil {
		ln.Close()
		return nil, nil, err
	}
	return ln, func() { _ = os.Remove(status); _ = ln.Close() }, nil
}

// Inspect does not signal a PID, enumerate Chrome targets, or touch stdio clients.
func Inspect(home string, collect bool) (Status, error) {
	if collect {
		return controlRequest(home, http.MethodPost, "/gc")
	}
	return controlRequest(home, http.MethodGet, "/ps")
}

// ErrReloadUnsupported identifies workers predating the private reload route.
var ErrReloadUnsupported = errors.New("worker does not support graceful reload")

// Drain stops admission on the current worker without waking a dormant socket.
func Drain(home string) (Status, error) {
	return controlRequest(home, http.MethodPost, "/reload")
}

func controlRequest(home, method, route string) (Status, error) {
	d := Dir(home)
	dormant := Status{Reason: "dormant"}
	if err := private(d, true); errors.Is(err, os.ErrNotExist) {
		return Status{Reason: "not-configured"}, nil
	} else if err != nil {
		return Status{}, err
	}
	path := filepath.Join(d, "control.sock")
	tr := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", path)
	}}
	defer tr.CloseIdleConnections()
	c := http.Client{Transport: tr, Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, err := http.NewRequestWithContext(context.Background(), method, "http://localhost"+route, nil)
	if err != nil {
		return Status{}, err
	}
	resp, err := c.Do(req)
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ECONNREFUSED) {
		return dormant, nil
	}
	if err != nil {
		return Status{}, err
	}
	defer resp.Body.Close()
	if route == "/reload" && resp.StatusCode == http.StatusNotFound {
		return Status{}, ErrReloadUnsupported
	}
	if resp.StatusCode != http.StatusOK {
		return Status{}, fmt.Errorf("control returned %d", resp.StatusCode)
	}
	var s Status
	if err = json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&s); err != nil {
		return Status{}, err
	}
	return s, nil
}

func ResidentKiB() int {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	raw, err := exec.CommandContext(ctx, "/bin/ps", "-o", "rss=", "-p", strconv.Itoa(os.Getpid())).Output()
	if err != nil {
		return 0
	}
	rss, _ := strconv.Atoi(strings.TrimSpace(string(raw)))
	return rss
}

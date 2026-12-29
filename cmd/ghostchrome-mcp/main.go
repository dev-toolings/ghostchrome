// ghostchrome-mcp is a standalone MCP server binary that exposes the
// ghostchrome browser automation engine over JSON-RPC stdio.
//
// Configuration is via environment variables:
//
//	GHOSTCHROME_CONNECT     — ws:// URL or "auto"
//	GHOSTCHROME_HEADLESS    — "true" to hide Chrome (default: visible when a display exists)
//	GHOSTCHROME_HEADLESS_SHELL  Absolute path to a local Chrome Headless Shell for isolated interactive pages
//	GHOSTCHROME_STEALTH     — "true" to enable stealth
//	GHOSTCHROME_PROXY       — upstream proxy URL
//	GHOSTCHROME_PROFILE     — persistent profile name (default "mcp"); servers on one profile share its Chrome
//	GHOSTCHROME_ISOLATED    — "true" for a throwaway profile instead
//	GHOSTCHROME_TIMEOUT     — timeout in seconds (default 30)
//	GHOSTCHROME_VAULT_KEY   — encryption key for state vault
//	GHOSTCHROME_MCP_PREWARM — "1" to launch Chrome at startup (default: first tool call)
//	GHOSTCHROME_IDLE_TIMEOUT — idle Chrome reap window (default 5m; 0/off disables)
//	GHOSTCHROME_POLICY      — path to a JSON policy file (fail closed if unreadable)
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"strconv"
	"strings"
	"time"

	"github.com/dev-toolings/ghostchrome/internal/core/engine"
	"github.com/dev-toolings/ghostchrome/internal/core/policy"
	mcpsurface "github.com/dev-toolings/ghostchrome/internal/surface/mcp"
	mcpsrv "github.com/mark3labs/mcp-go/server"
)

var version = "dev"

const defaultMCPIdleTimeout = 5 * time.Minute

func main() {
	if hasArg("--help") || hasArg("-h") {
		fmt.Println("Usage: ghostchrome-mcp [--stealth] | activate [--clients claude,codex,grok] | deactivate | ps | gc | --version")
		fmt.Println("Without a command, serve MCP on stdio. Activation uses a user socket on macOS or Linux.")
		return
	}
	if hasArg("--version") || hasArg("-v") {
		fmt.Println(version)
		return
	}
	if len(os.Args) > 1 && !strings.HasPrefix(os.Args[1], "-") {
		if err := manage(os.Args[1:]); err != nil {
			fmt.Fprintln(os.Stderr, "ghostchrome-mcp:", err)
			os.Exit(1)
		}
		return
	}
	opts, err := optionsFromEnv()
	if err != nil {
		fmt.Fprintf(os.Stderr, "ghostchrome-mcp: %v\n", err)
		os.Exit(1)
	}

	s := mcpsurface.New(opts)
	defer s.Close()
	s.StartIdleReaper()
	// Reclaim /tmp from Rod profiles whose owner was SIGKILLed earlier.
	go engine.SweepDeadRodProfiles()

	if mcpsurface.PrewarmFromEnv() {
		s.PrewarmAsync()
	}

	fmt.Fprintln(os.Stderr, "[ghostchrome-mcp] ready on stdio")
	// SIGTERM/SIGINT surface as context.Canceled from ServeStdio: that is a
	// normal shutdown, not an error. Close Chrome gracefully in both cases —
	// os.Exit would skip the defer and leave the kill to leakless.
	if err := mcpsrv.ServeStdio(s.Build("ghostchrome", version)); err != nil && !errors.Is(err, context.Canceled) {
		s.Close()
		fmt.Fprintf(os.Stderr, "mcp server: %v\n", err)
		os.Exit(1)
	}
}

// optionsFromEnv reads the server configuration. A policy that cannot be read
// fails the process instead of starting unrestricted: the whole point of
// GHOSTCHROME_POLICY is to deny, so silently ignoring it would be the worst
// possible default.
func optionsFromEnv() (mcpsurface.Options, error) {
	p, err := policyFromEnv()
	if err != nil {
		return mcpsurface.Options{}, err
	}
	shell := strings.TrimSpace(os.Getenv("GHOSTCHROME_HEADLESS_SHELL"))
	profile, err := profileFromEnv(shell != "")
	if err != nil {
		return mcpsurface.Options{}, err
	}
	connect := os.Getenv("GHOSTCHROME_CONNECT")
	headless := envBool("GHOSTCHROME_HEADLESS", shell != "" || !displayAvailable())
	if shell != "" {
		if connect != "" || !headless {
			return mcpsurface.Options{}, errors.New("GHOSTCHROME_HEADLESS_SHELL requires a local headless launch, unset GHOSTCHROME_CONNECT and GHOSTCHROME_HEADLESS=false")
		}
		if !filepath.IsAbs(shell) {
			return mcpsurface.Options{}, errors.New("GHOSTCHROME_HEADLESS_SHELL requires an absolute executable path")
		}
		if shell, err = exec.LookPath(shell); err != nil {
			return mcpsurface.Options{}, fmt.Errorf("GHOSTCHROME_HEADLESS_SHELL: %w", err)
		}
	}
	return mcpsurface.Options{
		Connect:       connect,
		Headless:      headless,
		HeadlessShell: shell,
		Stealth:       envBool("GHOSTCHROME_STEALTH", false) || hasArg("--stealth"),
		Proxy:         os.Getenv("GHOSTCHROME_PROXY"),
		UserProfile:   profile,
		TimeoutSec:    envInt("GHOSTCHROME_TIMEOUT", 30),
		IdleTimeout:   mcpIdleTimeout(),
		Policy:        p,
	}, nil
}

// defaultMCPProfile is the persistent profile used when none is configured.
// Like Playwright MCP, the default keeps cookies and logins across restarts;
// GHOSTCHROME_ISOLATED opts back into a throwaway profile.
const defaultMCPProfile = "mcp"

// profileFromEnv resolves the Chrome profile name; "" means a throwaway
// profile. GHOSTCHROME_PROFILE=agent|human selects the engine's output
// profile (engine.DetectAgent), not a directory, so it keeps the default.
func profileFromEnv(shell bool) (string, error) {
	name := strings.TrimSpace(os.Getenv("GHOSTCHROME_PROFILE"))
	if isOutputProfile(name) {
		name = ""
	}
	isolated := envBool("GHOSTCHROME_ISOLATED", shell)
	if shell && (!isolated || name != "") {
		return "", errors.New("GHOSTCHROME_HEADLESS_SHELL requires a throwaway profile, unset GHOSTCHROME_PROFILE and GHOSTCHROME_ISOLATED=false")
	}
	if isolated {
		if name != "" {
			return "", fmt.Errorf("GHOSTCHROME_ISOLATED=true conflicts with GHOSTCHROME_PROFILE=%q: unset one of them", name)
		}
		return "", nil
	}
	if name == "" {
		return defaultMCPProfile, nil
	}
	return name, nil
}

func isOutputProfile(name string) bool {
	return strings.EqualFold(name, "agent") || strings.EqualFold(name, "human")
}

// displayAvailable decides the default visibility: headed like Playwright MCP
// where a window can open, headless on a display-less Linux host where a
// headed Chrome would fail to start.
func displayAvailable() bool {
	switch goruntime.GOOS {
	case "darwin", "windows":
		return true
	}
	return os.Getenv("DISPLAY") != "" || os.Getenv("WAYLAND_DISPLAY") != ""
}

func policyFromEnv() (*policy.Policy, error) {
	path := strings.TrimSpace(os.Getenv("GHOSTCHROME_POLICY"))
	if path == "" {
		return nil, nil
	}
	p, err := policy.Load(path)
	if err != nil {
		return nil, fmt.Errorf("GHOSTCHROME_POLICY: %w", err)
	}
	return p, nil
}

func hasArg(want string) bool {
	for _, arg := range os.Args[1:] {
		if arg == want {
			return true
		}
	}
	return false
}

// mcpIdleTimeout mirrors the `ghostchrome mcp` command. The MCP process stays
// alive for its stdio client, but releasing an idle browser bounds memory when
// an agent leaves a session open. A Go duration (30m) or bare seconds (900)
// is accepted; zero, off, or an invalid value disables reaping.
func mcpIdleTimeout() time.Duration {
	v := strings.TrimSpace(os.Getenv("GHOSTCHROME_IDLE_TIMEOUT"))
	if v == "" {
		return defaultMCPIdleTimeout
	}
	if strings.EqualFold(v, "off") || v == "0" {
		return 0
	}
	if d, err := time.ParseDuration(v); err == nil && d > 0 {
		return d
	}
	if n, err := strconv.Atoi(v); err == nil && n > 0 {
		return time.Duration(n) * time.Second
	}
	fmt.Fprintf(os.Stderr, "ignoring invalid GHOSTCHROME_IDLE_TIMEOUT=%q\n", v)
	return 0
}

func envBool(key string, def bool) bool {
	v := os.Getenv(key)
	if v == "" {
		return def
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return def
	}
	return b
}

func envInt(key string, def int) int {
	v := os.Getenv(key)
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return def
	}
	return n
}

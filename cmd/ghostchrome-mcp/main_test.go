package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestMCPIdleTimeoutResolution(t *testing.T) {
	tests := []struct {
		name  string
		value string
		want  time.Duration
	}{
		{name: "unset defaults to 5m", value: "", want: defaultMCPIdleTimeout},
		{name: "blank defaults to 5m", value: "   ", want: defaultMCPIdleTimeout},
		{name: "duration", value: "30m", want: 30 * time.Minute},
		{name: "bare seconds", value: "900", want: 900 * time.Second},
		{name: "zero disables", value: "0", want: 0},
		{name: "off disables", value: "off", want: 0},
		{name: "invalid disables", value: "not-a-duration", want: 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("GHOSTCHROME_IDLE_TIMEOUT", tt.value)
			if got := mcpIdleTimeout(); got != tt.want {
				t.Fatalf("mcpIdleTimeout() = %v, want %v", got, tt.want)
			}
		})
	}
}

// GHOSTCHROME_POLICY used to be read by the CLI only, so the standalone MCP
// binary started unrestricted whatever the variable said. It must now bind the
// policy, and refuse to start when the file cannot be read.
func TestOptionsFromEnvBindsPolicy(t *testing.T) {
	path := filepath.Join(t.TempDir(), "policy.json")
	if err := os.WriteFile(path, []byte(`{"allow_eval":false}`), 0o600); err != nil {
		t.Fatalf("write policy: %v", err)
	}

	t.Setenv("GHOSTCHROME_POLICY", path)
	opts, err := optionsFromEnv()
	if err != nil {
		t.Fatalf("options: %v", err)
	}
	if opts.Policy == nil {
		t.Fatal("expected the policy file to be bound to the server options")
	}
	if err := opts.Policy.AllowAction("eval"); err == nil {
		t.Fatal("expected the bound policy to deny eval")
	}
}

func TestOptionsFromEnvFailsClosedOnUnreadablePolicy(t *testing.T) {
	t.Setenv("GHOSTCHROME_POLICY", filepath.Join(t.TempDir(), "missing.json"))
	if _, err := optionsFromEnv(); err == nil {
		t.Fatal("expected an unreadable policy to fail the server startup")
	}
}

func TestOptionsFromEnvWithoutPolicy(t *testing.T) {
	t.Setenv("GHOSTCHROME_POLICY", "")
	opts, err := optionsFromEnv()
	if err != nil {
		t.Fatalf("options: %v", err)
	}
	if opts.Policy != nil {
		t.Fatalf("expected no policy when the variable is unset, got %+v", opts.Policy)
	}
}

// The standalone server mirrors Playwright MCP: a persistent profile by
// default so a login survives restarts, a throwaway one only on request.
func TestProfileFromEnv(t *testing.T) {
	tests := []struct {
		name, profile, isolated string
		want                    string
		wantErr                 bool
	}{
		{name: "default is persistent", want: defaultMCPProfile},
		{name: "explicit name", profile: "play-console", want: "play-console"},
		{name: "isolated", isolated: "true", want: ""},
		{name: "output profile is not a directory", profile: "agent", want: defaultMCPProfile},
		{name: "output profile with isolated", profile: "human", isolated: "true", want: ""},
		{name: "isolated conflicts with a name", profile: "play-console", isolated: "true", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("GHOSTCHROME_PROFILE", tt.profile)
			t.Setenv("GHOSTCHROME_ISOLATED", tt.isolated)
			got, err := profileFromEnv(false)
			if (err != nil) != tt.wantErr {
				t.Fatalf("profileFromEnv() err = %v, wantErr %v", err, tt.wantErr)
			}
			if got != tt.want {
				t.Fatalf("profileFromEnv() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestOptionsFromEnvHeadlessDefault(t *testing.T) {
	t.Setenv("GHOSTCHROME_HEADLESS_SHELL", "")
	t.Setenv("GHOSTCHROME_POLICY", "")
	t.Setenv("GHOSTCHROME_PROFILE", "")
	t.Setenv("GHOSTCHROME_ISOLATED", "")

	t.Setenv("GHOSTCHROME_HEADLESS", "")
	opts, err := optionsFromEnv()
	if err != nil {
		t.Fatalf("optionsFromEnv: %v", err)
	}
	if opts.Headless == displayAvailable() {
		t.Fatalf("Headless = %v with displayAvailable = %v: default must be headed only when a display exists", opts.Headless, displayAvailable())
	}

	t.Setenv("GHOSTCHROME_HEADLESS", "true")
	if opts, _ = optionsFromEnv(); !opts.Headless {
		t.Fatal("GHOSTCHROME_HEADLESS=true must force headless")
	}
}

func TestHeadlessShellOptions(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"CONNECT", "PROFILE", "HEADLESS", "ISOLATED", "POLICY"} {
		t.Setenv("GHOSTCHROME_"+name, "")
	}
	t.Setenv("DISPLAY", ":10")
	t.Setenv("GHOSTCHROME_HEADLESS_SHELL", exe)
	opts, err := optionsFromEnv()
	if err != nil || opts.HeadlessShell != exe || !opts.Headless || opts.UserProfile != "" {
		t.Fatalf("expected a local isolated headless shell, got path %q, headless %t, profile %q: %v",
			opts.HeadlessShell, opts.Headless, opts.UserProfile, err)
	}
	for _, tc := range []struct{ name, value string }{
		{"HEADLESS_SHELL", "relative/path"}, {"HEADLESS_SHELL", filepath.Join(t.TempDir(), "missing")},
		{"CONNECT", "auto"}, {"ISOLATED", "false"}, {"HEADLESS", "false"}, {"PROFILE", "mcp"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("GHOSTCHROME_"+tc.name, tc.value)
			if _, err := optionsFromEnv(); err == nil {
				t.Fatalf("accepted conflicting %s=%q", tc.name, tc.value)
			}
		})
	}
}

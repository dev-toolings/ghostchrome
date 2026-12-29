package setup

import (
	"bytes"
	"encoding/json"
	"encoding/xml"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/dev-toolings/ghostchrome/internal/core/activation"
)

func testConnection(binary string) activation.Connection {
	return activation.Connection{URL: "http://127.0.0.1:56000/mcp", Label: "org.ghostchrome." + strings.Repeat("e", 26), Binary: binary, Clients: []string{"claude", "codex", "grok"}}
}

func TestActivationServiceFiles(t *testing.T) {
	c := testConnection("/tmp/user & x%/ghostchrome-mcp")
	t.Setenv("GHOSTCHROME_HEADLESS_SHELL", "/opt/chrome-headless-shell")
	t.Setenv("GHOSTCHROME_VAULT_KEY", "forbidden-test-value")
	t.Setenv("GHOSTCHROME_CONNECT", "forbidden-test-value")
	for _, platform := range []string{"darwin", "linux"} {
		files, err := serviceFiles(platform, "/tmp/example", c)
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range files {
			if strings.Contains(f.body, "forbidden-test-value") || strings.Contains(f.body, "Bearer ") {
				t.Fatal("secret in unit")
			}
		}
		if !strings.Contains(files[0].body, "GHOSTCHROME_HEADLESS_SHELL") || !strings.Contains(files[0].body, "/opt/chrome-headless-shell") {
			t.Fatal("headless shell path lost at activation")
		}
		if platform == "darwin" {
			var doc struct {
				XMLName xml.Name `xml:"plist"`
			}
			if len(files) != 1 || xml.Unmarshal([]byte(files[0].body), &doc) != nil || !strings.Contains(files[0].body, "127.0.0.1") || !strings.Contains(files[0].body, "<key>Wait</key><true/>") {
				t.Fatal("invalid launch agent")
			}
		} else if len(files) != 2 || !strings.Contains(files[1].body, "ListenStream=127.0.0.1:56000\nAccept=no") || !strings.Contains(files[0].body, `ExecStart=:"/tmp/user & x%%/ghostchrome-mcp" __activated`) {
			t.Fatal("invalid socket units")
		}
	}
	if _, err := serviceFiles("windows", "", c); err == nil {
		t.Fatal("unsupported platform accepted")
	}
}

func TestManagedActivationRoundtrip(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix managed transport")
	}
	home, _ := setupTestEnvironment(t)
	paths := PathsForHome(home)
	c := testConnection(paths.MCP)
	if _, err := Install(setupModeMCP, c.Clients, false); err != nil {
		t.Fatal(err)
	}
	// Keep both the client's tool settings and unrelated TOML sections intact.
	tail := []byte("\n[mcp_servers.ghostchrome.tools.navigate]\napproval_mode = \"approve\"\n\n[other]\nvalue = 1\n")
	f, err := os.OpenFile(paths.CodexConfig, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.Write(tail)
	f.Close()
	if err != nil {
		t.Fatal(err)
	}
	changes, err := registrations(paths, &c, true)
	if err != nil {
		t.Fatal(err)
	}
	if err = applyRegistrations(changes, false); err != nil {
		t.Fatal(err)
	}
	files, err := connectionFiles(home, c, strings.Repeat("x", 52))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if err = writeSetupAtomic(f.path, []byte(f.body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, client := range c.Clients {
		path := configPathForClient(paths, client)
		data, _ := os.ReadFile(path)
		if bytes.Contains(data, []byte(strings.Repeat("x", 52))) || !bytes.Contains(data, []byte(c.URL)) {
			t.Fatal("unsafe registration")
		}
		if client == "codex" && !bytes.HasSuffix(data, tail) {
			t.Fatal("client permissions changed")
		}
		state, err := setupReadClientState(path, client)
		if err != nil || state.Command != paths.MCP || !state.Managed {
			t.Fatalf("%s not recognized", client)
		}
	}
	if _, err = Install(setupModeCLI, c.Clients, true); err == nil {
		t.Fatal("switch orphaned active socket")
	}
	changes, err = registrations(paths, &c, false)
	if err != nil {
		t.Fatal(err)
	}
	if err = applyRegistrations(changes, false); err != nil {
		t.Fatal(err)
	}
	for _, c := range changes {
		data, _ := os.ReadFile(c.path)
		if bytes.Contains(data, []byte("http://")) || !bytes.Contains(data, []byte(paths.MCP)) {
			t.Fatal("transport not restored")
		}
	}
}

func TestActivationConfigOwnership(t *testing.T) {
	c := testConnection("/tmp/ghostchrome-mcp")
	stdio := strings.Replace(tomlMCPBlock(c.Binary), "args = []", `args = ["--stealth"]`, 1)
	if _, err := registration([]byte(stdio), "codex", c, true); err == nil {
		t.Fatal("argument dropped")
	}
	c.Stealth = true
	fresh, err := registration([]byte(stdio), "codex", c, true)
	if err != nil {
		t.Fatal(err)
	}
	restored, err := registration(fresh, "codex", c, false)
	if err != nil || string(restored) != stdio {
		t.Fatal("argument not preserved")
	}
	for _, invalid := range []string{stdio + stdio, stdio + "custom = true\n", strings.Replace(stdio, "/tmp", "/different", 1)} {
		if _, err = registration([]byte(invalid), "codex", c, true); err == nil {
			t.Fatal("custom command overwritten")
		}
	}
	claude, _ := json.Marshal(map[string]any{"mcpServers": map[string]any{"ghostchrome": map[string]any{"command": c.Binary, "args": []string{"--stealth"}, "type": "stdio", "env": map[string]any{"extra": "keep"}}}})
	if _, err = registration(claude, "claude", c, true); err == nil {
		t.Fatal("custom environment overwritten")
	}
	d := t.TempDir()
	a, b := filepath.Join(d, "a"), filepath.Join(d, "b")
	old, next, other := []byte("old"), []byte("new"), []byte("user change")
	if os.WriteFile(a, old, 0600) != nil || os.WriteFile(b, other, 0600) != nil {
		t.Fatal("setup failed")
	}
	if err = applyRegistrations([]registrationChange{{a, old, next}, {b, old, next}}, false); err == nil {
		t.Fatal("concurrent edit lost")
	}
	first, _ := os.ReadFile(a)
	second, _ := os.ReadFile(b)
	if !bytes.Equal(first, old) || !bytes.Equal(second, other) {
		t.Fatal("partial configuration change")
	}
}

package setup

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/dev-toolings/ghostchrome/internal/core/activation"
)

// Limit the edit to the generated transport fields. In particular Codex's
// nested tool permissions and the other clients' server entries must survive.
func registration(data []byte, client string, c activation.Connection, enable bool) ([]byte, error) {
	helper := "'" + strings.ReplaceAll(c.Binary, "'", "'\\''") + "' __headers"
	args := []string{}
	if c.Stealth {
		args = append(args, "--stealth")
	}
	if client == "claude" {
		var root struct {
			Servers map[string]json.RawMessage `json:"mcpServers"`
		}
		if json.Unmarshal(data, &root) != nil {
			return nil, errors.New("invalid Claude configuration")
		}
		raw := root.Servers[setupSkillName]
		from := map[string]any{"type": "stdio", "command": c.Binary, "args": args, "env": map[string]string{}}
		to := map[string]any{"type": "http", "url": c.URL, "headersHelper": helper}
		if !enable {
			from, to = to, from
		}
		var current, expected map[string]any
		want, _ := json.Marshal(from)
		if len(raw) == 0 || bytes.Count(data, raw) != 1 || json.Unmarshal(raw, &current) != nil || json.Unmarshal(want, &expected) != nil || !reflect.DeepEqual(current, expected) {
			return nil, errors.New("missing or customized Claude registration")
		}
		next, _ := json.MarshalIndent(to, "    ", "  ")
		return bytes.Replace(data, raw, next, 1), nil
	}
	if client != "codex" && client != "grok" {
		return nil, errors.New("unsupported MCP client")
	}
	raw, _ := json.Marshal(args)
	from := "command = " + strconv.Quote(c.Binary) + "\nargs = " + string(raw)
	to := "url = " + strconv.Quote(c.URL) + "\nhttp_headers_helper = " + strconv.Quote(helper)
	if client == "grok" {
		to = "url = " + strconv.Quote(c.URL) + "\nbearer_token_file = \"~/.ghostchrome/on-demand/token\""
	}
	if !enable {
		from, to = to, from
	}
	const header = "[mcp_servers.ghostchrome]\n"
	str := string(data)
	if strings.Count(str, header) != 1 {
		return nil, fmt.Errorf("%s registration is missing or ambiguous", client)
	}
	prefix, body, _ := strings.Cut(str, header)
	if !strings.HasPrefix(body+"\n", from+"\n") || prefix != "" && !strings.HasSuffix(prefix, "\n") {
		return nil, fmt.Errorf("%s transport is customized", client)
	}
	tail := body[len(from):]
	for _, line := range strings.Split(tail, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "[") {
			break
		}
		if line != "" && !strings.HasPrefix(line, "#") && line != "enabled = true" {
			return nil, fmt.Errorf("%s registration has custom fields", client)
		}
	}
	return []byte(prefix + header + to + tail), nil
}

type registrationChange struct {
	path          string
	before, after []byte
}

func registrations(paths Paths, c *activation.Connection, enable bool) ([]registrationChange, error) {
	if len(c.Clients) == 0 {
		return nil, nil
	}
	manifest, err := ReadManifest(paths)
	if err != nil {
		return nil, err
	}
	if manifest == nil || manifest.Mode != setupModeMCP || manifest.Binary != c.Binary {
		return nil, errors.New("activation requires the installed MCP binary")
	}
	managed := setupManagedMap(manifest)
	var changes []registrationChange
	for _, client := range c.Clients {
		path := configPathForClient(paths, client)
		if path == "" || !managed[path] || !slices.Contains(manifest.Clients, client) {
			return nil, errors.New("client registration is not managed")
		}
		if err := setupCheckUnmanagedFile(path); err != nil {
			return nil, err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		next, err := registration(data, client, *c, enable)
		// Older managed installations can have a common --stealth argument.
		// Never change a setting for just one client in a shared process.
		if err != nil && enable && len(changes) == 0 {
			c.Stealth = true
			next, err = registration(data, client, *c, enable)
		}
		if err != nil {
			return nil, err
		}
		changes = append(changes, registrationChange{path, data, next})
	}
	return changes, nil
}

func applyRegistrations(changes []registrationChange, reverse bool) error {
	for i, c := range changes {
		before, after := c.before, c.after
		if reverse {
			before, after = after, before
		}
		now, err := os.ReadFile(c.path)
		if err == nil && !bytes.Equal(now, before) {
			err = errors.New("client configuration changed during activation")
		}
		if err == nil {
			err = writeSetupAtomic(c.path, after, 0600)
		}
		if err != nil {
			if !reverse {
				err = errors.Join(err, applyRegistrations(changes[:i], true))
			}
			return err
		}
	}
	return nil
}

func activatedRegistration(path, client string) (string, bool) {
	home := filepath.Dir(path)
	if client != "claude" {
		home = filepath.Dir(home)
	}
	c, _, err := activation.Load(home)
	if err != nil || !slices.Contains(c.Clients, client) {
		return "", false
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", false
	}
	_, err = registration(raw, client, c, false)
	return c.Binary, err == nil
}

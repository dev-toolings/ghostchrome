package setup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/dev-toolings/ghostchrome/internal/core/activation"
)

// Do not copy the launching shell or client credentials into service files.
func activationEnv(home string) []string {
	env := []string{"HOME=" + home}
	for _, name := range []string{
		"PATH", "TMPDIR", "GHOSTCHROME_HEADLESS", "GHOSTCHROME_HEADLESS_SHELL",
		"GHOSTCHROME_IDLE_TIMEOUT", "GHOSTCHROME_POLICY", "GHOSTCHROME_TIMEOUT", "GHOSTCHROME_STEALTH",
	} {
		if value := os.Getenv(name); value != "" {
			env = append(env, name+"="+value)
		}
	}
	return env
}

type serviceFile struct{ path, body string }

func serviceFiles(platform, home string, c activation.Connection) ([]serviceFile, error) {
	u, err := url.Parse(c.URL)
	if err != nil {
		return nil, err
	}
	env := activationEnv(home)
	for _, value := range append(env, c.Binary) {
		if strings.ContainsAny(value, "\r\n\x00") {
			return nil, errors.New("invalid activation environment")
		}
	}
	switch platform {
	case "darwin":
		plist := filepath.Join(home, "Library", "LaunchAgents", c.Label+".plist")
		var vars strings.Builder
		for _, kv := range env {
			key, val, _ := strings.Cut(kv, "=")
			fmt.Fprintf(&vars, "<key>%s</key><string>%s</string>\n", key, html.EscapeString(val))
		}
		return []serviceFile{{plist, fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
<key>Label</key><string>%s</string>
<key>ProgramArguments</key><array><string>%s</string><string>__activated</string></array>
<key>EnvironmentVariables</key><dict>%s</dict>
<key>inetdCompatibility</key><dict><key>Wait</key><true/></dict>
<key>ThrottleInterval</key><integer>1</integer>
<key>Sockets</key><dict><key>Local</key><dict>
<key>SockFamily</key><string>IPv4</string>
<key>SockType</key><string>stream</string>
<key>SockNodeName</key><string>127.0.0.1</string>
<key>SockServiceName</key><string>%s</string>
</dict></dict>
</dict></plist>
`, c.Label, html.EscapeString(c.Binary), vars.String(), u.Port())}}, nil
	case "linux":
		base := filepath.Join(activation.Dir(home), c.Label)
		quote := func(value string) string { return strconv.Quote(strings.ReplaceAll(value, "%", "%%")) }
		var vars strings.Builder
		for _, kv := range env {
			fmt.Fprintf(&vars, "Environment=%s\n", quote(kv))
		}
		return []serviceFile{
			{base + ".service", fmt.Sprintf(`[Unit]
Description=Ghostchrome on-demand MCP

[Service]
Type=exec
ExecStart=:%s __activated
UMask=0077
KillMode=mixed
StandardOutput=null
StandardError=null
%s`, quote(c.Binary), vars.String())},
			{base + ".socket", fmt.Sprintf(`[Unit]
Description=Ghostchrome local MCP socket

[Socket]
ListenStream=%s
Accept=no

[Install]
WantedBy=sockets.target
`, u.Host)},
		}, nil
	default:
		return nil, errors.New("on-demand MCP requires launchd on macOS or user systemd on Linux")
	}
}

func serviceCommand(bin string, args ...string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := exec.CommandContext(ctx, bin, args...).Run(); err != nil {
		return fmt.Errorf("%s %s: %w", filepath.Base(bin), args[0], err)
	}
	return nil
}

func setSocket(label string, files []serviceFile, enable bool) error {
	if runtime.GOOS == "darwin" {
		domain := "gui/" + strconv.Itoa(os.Getuid())
		if enable {
			return serviceCommand("/bin/launchctl", "bootstrap", domain, files[0].path)
		}
		return serviceCommand("/bin/launchctl", "bootout", domain+"/"+label)
	}
	ctl := func(args ...string) error {
		return serviceCommand("/usr/bin/systemctl", append([]string{"--user"}, args...)...)
	}
	if enable {
		if err := ctl("link", files[0].path); err != nil {
			return err
		}
		if err := ctl("enable", "--now", files[1].path); err != nil {
			return errors.Join(err, ctl("disable", "--now", label+".socket"), ctl("disable", label+".service"))
		}
		return nil
	}
	if err := ctl("disable", "--now", label+".socket"); err != nil {
		return err
	}
	return ctl("disable", label+".service")
}

func connectionFiles(home string, c activation.Connection, key string) ([]serviceFile, error) {
	files, err := serviceFiles(runtime.GOOS, home, c)
	if err != nil {
		return nil, err
	}
	raw, err := json.Marshal(c)
	if err != nil {
		return nil, err
	}
	dir := activation.Dir(home)
	return append(files, serviceFile{filepath.Join(dir, "connection.json"), string(raw) + "\n"}, serviceFile{filepath.Join(dir, "token"), key}), nil
}

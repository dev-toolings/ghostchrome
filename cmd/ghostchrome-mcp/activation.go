package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/dev-toolings/ghostchrome/internal/core/activation"
	"github.com/dev-toolings/ghostchrome/internal/setup"
	mcpsurface "github.com/dev-toolings/ghostchrome/internal/surface/mcp"
)

func manage(args []string) error {
	home, err := setup.Home()
	if err != nil {
		return err
	}
	if len(args) != 1 && args[0] != "activate" {
		return errors.New("unexpected arguments")
	}
	switch args[0] {
	case "ps", "gc":
		status, err := activation.Inspect(home, args[0] == "gc")
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(status)
	case "activate":
		f := flag.NewFlagSet("activate", flag.ContinueOnError)
		f.SetOutput(io.Discard)
		selection := f.String("clients", "", "managed clients to connect")
		if f.Parse(args[1:]) != nil || f.NArg() != 0 {
			return errors.New("usage: ghostchrome-mcp activate [--clients codex,claude,grok]")
		}
		var clients []string
		if *selection != "" {
			clients, err = setup.ParseClients(*selection)
			if err != nil {
				return err
			}
		}
		binary, err := os.Executable()
		if err != nil {
			return err
		}
		if _, err = optionsFromEnv(); err != nil {
			return err
		}
		if err = setup.Activate(home, binary, clients); err != nil {
			return err
		}
		fmt.Println("On-demand MCP enabled")
		return nil
	case "deactivate":
		if err := setup.Deactivate(home); err != nil {
			return err
		}
		fmt.Println("On-demand MCP disabled")
		return nil
	case "__activated":
		opts, err := optionsFromEnv()
		if err != nil {
			return err
		}
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		return mcpsurface.ServeActivated(ctx, home, version, opts)
	case "__headers":
		// Only release the header to a client over a pipe, never a terminal or file.
		info, err := os.Stdout.Stat()
		if err != nil || info.Mode()&(os.ModeNamedPipe|os.ModeSocket) == 0 {
			return errors.New("client pipe required")
		}
		_, key, err := activation.Load(home)
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(map[string]string{"Authorization": "Bearer " + key})
	default:
		return errors.New("expected ps, gc, activate or deactivate")
	}
}

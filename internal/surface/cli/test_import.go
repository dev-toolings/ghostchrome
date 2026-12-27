package cli

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"

	"github.com/dev-toolings/ghostchrome/internal/core/artifact"
	"github.com/dev-toolings/ghostchrome/internal/core/scenario"
	"github.com/spf13/cobra"
)

func readTestInput(path string, limit int64) ([]byte, error) {
	input := os.Stdin
	if path != "-" {
		file, err := os.Open(path)
		if err != nil {
			return nil, err
		}
		defer file.Close()
		input = file
	}
	raw, err := io.ReadAll(io.LimitReader(input, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(raw)) > limit {
		return nil, errors.New("test input exceeds the byte limit")
	}
	return raw, nil
}

func newTestImport() *cobra.Command {
	var expected string
	cmd := &cobra.Command{
		Use:   "import <recording.jsonl|->",
		Short: "Convert a recording into a parameterized test without running it",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			raw, err := readTestInput(args[0], 8<<20)
			if err != nil {
				return err
			}
			c, err := importRecording(raw, expected)
			if err != nil {
				return err
			}
			return json.NewEncoder(cmd.OutOrStdout()).Encode(c)
		},
	}
	cmd.Flags().StringVar(&expected, "expect-text", "", "Required final visible text or {{parameter}}")
	return cmd
}

// Retain only simple structural selectors. Text, arbitrary attributes and
// snapshot refs require a deliberate, durable replacement in the data file.
var structuralTarget = regexp.MustCompile(`^(?:#[a-zA-Z_][a-zA-Z0-9_-]{0,63}|[a-z]+\[(?:name|data-testid)="[a-zA-Z_][a-zA-Z0-9_-]{0,63}"\])$`)

func importRecording(raw []byte, expected string) (scenario.Case, error) {
	var c scenario.Case
	if strings.TrimSpace(expected) == "" || len(expected) > 65536 {
		return c, errors.New("provide a non-empty --expect-text")
	}
	counts := map[string]int{}
	param := func(kind string) string {
		counts[kind]++
		return fmt.Sprintf("{{%s_%d}}", kind, counts[kind])
	}
	scanner := bufio.NewScanner(bytes.NewReader(raw))
	scanner.Buffer(nil, scenario.MaxCaseBytes)
	for line := 1; scanner.Scan(); line++ {
		if len(bytes.TrimSpace(scanner.Bytes())) == 0 {
			continue
		}
		var event artifact.RecorderOp
		if json.Unmarshal(scanner.Bytes(), &event) != nil || len(c.Steps) >= scenario.MaxSteps-1 {
			return c, fmt.Errorf("invalid or oversized recording at line %d", line)
		}
		if len(c.Steps) == 0 && event.Op != "navigate" {
			return c, errors.New("a recording must begin with navigate")
		}
		s := scenario.Step{Op: event.Op}
		switch event.Op {
		case "navigate":
			if u, ok := event.Args["url"].(string); !ok || u == "" {
				return c, fmt.Errorf("missing navigation URL at line %d", line)
			}
			if len(c.Steps) == 0 {
				s.URL = param("url")
			} else {
				// The click that caused this navigation must not be replayed.
				s.Op = "expect"
				s.Expect = &scenario.Check{Kind: "url", Value: param("url")}
			}
		case "click", "type", "select", "hover":
			target, _ := event.Args["target"].(string)
			if !structuralTarget.MatchString(target) {
				target = param("target")
			}
			s.Target = target
			if event.Op == "type" {
				s.Op = "fill"
			}
			if s.Op == "fill" || s.Op == "select" {
				s.Value = param("input")
			}
		case "press":
			s.Value, _ = event.Args["key"].(string)
			if !scenario.ValidKey(s.Value) {
				return c, fmt.Errorf("unsupported key at line %d", line)
			}
		default:
			return c, fmt.Errorf("unsupported recording action at line %d", line)
		}
		c.Steps = append(c.Steps, s)
	}
	if scanner.Err() != nil || len(c.Steps) == 0 {
		return c, errors.New("empty or oversized recording")
	}
	c.Steps = append(c.Steps, scenario.Step{Op: "expect", Expect: &scenario.Check{Kind: "text", Value: expected}})
	return c, nil
}

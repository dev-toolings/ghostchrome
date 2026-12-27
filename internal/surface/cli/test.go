package cli

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"

	"github.com/dev-toolings/ghostchrome/internal/core/scenario"
	"github.com/spf13/cobra"
)

type testOptions struct {
	workers, repeat                int
	engine, endpoint, junit, shard string
	data, layout                   string
}

func init() {
	var opts testOptions
	cmd := &cobra.Command{
		Use:   "test <suite.json|->",
		Short: "Run verified scenarios in fresh browser contexts and fail on unmet expectations",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer cancel()
			suite, err := runTests(ctx, args[0], opts)
			if err != nil {
				return err
			}
			var summary strings.Builder
			for _, r := range suite.Results {
				if !r.Passed {
					fmt.Fprintf(&summary, "FAIL %s at step %d (%s)\n", r.Name, len(r.Steps), r.Code)
				}
			}
			fmt.Fprintf(&summary, "%s %d passed, %d failed (%d ms)", suite.Engine, suite.Passed, suite.Failed, suite.DurationMS)
			output(suite, summary.String())
			if suite.Failed != 0 {
				return fmt.Errorf("%d test(s) failed", suite.Failed)
			}
			return nil
		},
	}
	f := cmd.Flags()
	f.IntVar(&opts.workers, "workers", 1, "Parallel independent Chromium contexts (1 to 8)")
	f.IntVar(&opts.repeat, "repeat", 1, "Explicitly repeat every selected case in a fresh context")
	f.StringVar(&opts.shard, "shard", "", "Select one deterministic shard, for example 1/3")
	f.StringVar(&opts.engine, "engine", "chromium", "Test engine: chromium, firefox, webkit")
	f.StringVar(&opts.endpoint, "webdriver", "", "Loopback WebDriver URL for Firefox or WebKitGTK")
	f.StringVar(&opts.junit, "junit", "", "Create a new JUnit XML report file")
	f.StringVar(&opts.data, "data", "", "Read a JSON object of string parameters for {{name}} fields")
	f.StringVar(&opts.layout, "failure-layout", "", "Create a masked SVG with viewport geometry for failed steps")
	cmd.AddCommand(newTestImport())
	rootCmd.AddCommand(cmd)
}

func loadTests(path string, opts testOptions) ([]scenario.Case, error) {
	if opts.workers < 1 || opts.workers > 8 || opts.repeat < 1 || opts.repeat > 10000 {
		return nil, errors.New("expected 1 to 8 workers and 1 to 10000 repetitions")
	}
	index, total := 1, 1
	if opts.shard != "" {
		left, right, ok := strings.Cut(opts.shard, "/")
		var err1, err2 error
		index, err1 = strconv.Atoi(left)
		total, err2 = strconv.Atoi(right)
		if !ok || err1 != nil || err2 != nil || index < 1 || total < index || total > 10000 {
			return nil, errors.New("expected --shard i/n with 1 <= i <= n <= 10000")
		}
	}
	raw, err := readTestInput(path, 8<<20)
	if err != nil {
		return nil, err
	}
	var data map[string]string
	if opts.data != "" {
		if path == "-" && opts.data == "-" {
			return nil, errors.New("only one input can use stdin")
		}
		b, err := readTestInput(opts.data, scenario.MaxCaseBytes)
		if err != nil {
			return nil, err
		}
		if json.Unmarshal(b, &data) != nil || data == nil {
			return nil, errors.New("expected a JSON object of string parameters")
		}
	}
	cases, err := scenario.DecodeSuiteData(raw, data)
	if err != nil {
		return nil, err
	}
	var selected []scenario.Case
	for i, c := range cases {
		if i%total == index-1 {
			selected = append(selected, c)
		}
	}
	if len(selected) == 0 || len(selected)*opts.repeat > 10000 {
		return nil, errors.New("expected 1 to 10000 selected test runs")
	}
	if opts.repeat == 1 {
		return selected, nil
	}
	repeated := make([]scenario.Case, 0, len(selected)*opts.repeat)
	for i := range opts.repeat {
		for _, c := range selected {
			c.Name = fmt.Sprintf("%s [%d]", c.Name, i+1)
			repeated = append(repeated, c)
		}
	}
	return repeated, nil
}

func runTests(ctx context.Context, path string, opts testOptions) (scenario.Suite, error) {
	var suite scenario.Suite
	if flagConnect != "" || flagUserProfile != "" || flagUserDataDir != "" || flagSession != "" {
		return suite, errors.New("test requires fresh contexts, omit connection, session and profile flags")
	}
	if flagProxyBypass != "" || opts.engine != "chromium" && flagProxy != "" {
		return suite, errors.New("test only supports --proxy with Chromium")
	}
	cases, err := loadTests(path, opts)
	if err != nil {
		return suite, err
	}
	var execute scenario.Executor
	switch opts.engine {
	case "chromium":
		if opts.endpoint != "" {
			return suite, errors.New("--webdriver requires --engine firefox or webkit")
		}
		pool := scenario.NewPool(opts.workers, flagProxy)
		defer pool.Close()
		execute = pool.Run
	case "firefox", "webkit":
		if opts.workers != 1 {
			return suite, errors.New("use one worker per independent WebDriver endpoint")
		}
		driver, err := scenario.WebDriver(opts.engine, opts.endpoint)
		if err != nil {
			return suite, err
		}
		execute = driver
	default:
		return suite, errors.New("unsupported engine, choose chromium, firefox or webkit")
	}
	create := func(path string) (*os.File, error) {
		if path == "" {
			return nil, nil
		}
		target, err := validateOutputPath(path)
		if err != nil {
			return nil, err
		}
		return os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	}
	junit, err := create(opts.junit)
	if err != nil {
		return suite, err
	}
	layout, err := create(opts.layout)
	if err != nil {
		if junit != nil {
			_ = junit.Close()
		}
		return suite, err
	}
	suite = scenario.ExecuteSuite(ctx, opts.engine, cases, opts.workers, execute)
	if junit != nil {
		err = errors.Join(writeJUnit(junit, suite), junit.Close())
	}
	if layout != nil {
		err = errors.Join(err, writeFailureLayout(layout, suite), layout.Close())
	}
	return suite, err
}

type junitFailure struct {
	Message string `xml:"message,attr"`
	Detail  string `xml:",chardata"`
}

// Draw only typed geometry. Do not copy pixels, URLs, test names or DOM text
// into the artifact. Use the test ordinal to correlate with the JSON report.
func writeFailureLayout(w io.Writer, s scenario.Suite) error {
	var b strings.Builder
	const limit = 8
	height := 72 + min(limit, s.Failed)*350
	fmt.Fprintf(&b, `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 640 %d" font-family="system-ui,sans-serif"><rect width="100%%" height="100%%" fill="#f3f5f8"/><text x="20" y="28" fill="#162435" font-size="16" font-weight="600">Failure geometry</text><text x="20" y="50" font-size="12" fill="#41536a">%d of %d failures. Orange outlines mark selector matches.</text>`, height, min(limit, s.Failed), s.Failed)
	shown := 0
	for i, r := range s.Results {
		if r.Passed {
			continue
		}
		fmt.Fprintf(&b, `<g transform="translate(20 %d)"><text y="12" fill="#162435" font-size="13">Case %d, step %d</text><svg y="24" width="600" height="300" viewBox="0 0 1000 1000" preserveAspectRatio="none"><rect width="1000" height="1000" fill="#fff"/>`, shown*350+70, i+1, len(r.Steps))
		for _, el := range r.DOM {
			color := "#406aa1"
			if el.Matched {
				color = "#cf5109"
			}
			fmt.Fprintf(&b, `<rect x="%d" y="%d" width="%d" height="%d" fill="%s" fill-opacity=".12" stroke="%s" stroke-width="2" vector-effect="non-scaling-stroke"/>`, el.Box[0], el.Box[1], el.Box[2], el.Box[3], color, color)
		}
		b.WriteString("</svg>")
		if len(r.DOM) == 0 {
			b.WriteString(`<text x="18" y="62" fill="#41536a" font-size="13">Geometry unavailable</text>`)
		}
		b.WriteString("</g>")
		shown++
		if shown == limit {
			break
		}
	}
	b.WriteString("</svg>")
	_, err := io.WriteString(w, b.String())
	return err
}

type junitCase struct {
	Name    string        `xml:"name,attr"`
	Time    string        `xml:"time,attr"`
	Failure *junitFailure `xml:"failure,omitempty"`
}

func seconds(ms int64) string { return strconv.FormatFloat(float64(ms)/1000, 'f', 3, 64) }
func writeJUnit(w io.Writer, s scenario.Suite) error {
	suite := struct {
		XMLName  xml.Name    `xml:"testsuite"`
		Name     string      `xml:"name,attr"`
		Tests    int         `xml:"tests,attr"`
		Failures int         `xml:"failures,attr"`
		Time     string      `xml:"time,attr"`
		Cases    []junitCase `xml:"testcase"`
	}{Name: s.Engine, Tests: len(s.Results), Failures: s.Failed, Time: seconds(s.DurationMS)}
	for _, r := range s.Results {
		test := junitCase{Name: string(redactOutput([]byte(r.Name), flagOutputSecrets)), Time: seconds(r.DurationMS)}
		if !r.Passed {
			test.Failure = &junitFailure{Message: r.Code}
			if n := len(r.Steps); n > 0 {
				st := r.Steps[n-1]
				test.Failure.Detail = fmt.Sprintf("step %d %s %s, expected %s, observed %s", n, st.Op, st.State, st.Expected, st.Observed)
			}
		}
		suite.Cases = append(suite.Cases, test)
	}
	return xml.NewEncoder(w).Encode(suite)
}

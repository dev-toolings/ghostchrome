package scenario

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"
)

// DecodeSuite validates the entire file before a browser can be launched.
func DecodeSuite(raw []byte) ([]Case, error) {
	return DecodeSuiteData(raw, nil)
}

// DecodeSuiteData substitutes only entire string fields. Data can never
// introduce operations, change timeouts or enable the interactive context.
func DecodeSuiteData(raw []byte, data map[string]string) ([]Case, error) {
	raw = bytes.TrimSpace(raw)
	batch := []json.RawMessage{raw}
	if len(raw) > 0 && raw[0] == '[' {
		if err := json.Unmarshal(raw, &batch); err != nil {
			return nil, errors.New("invalid test array")
		}
	}
	if len(batch) == 0 || len(batch) > 10000 {
		return nil, errors.New("expected 1 to 10000 tests")
	}
	cases := make([]Case, len(batch))
	total := 0
	for i, x := range batch {
		c, err := decode(x, data)
		if err != nil {
			return nil, fmt.Errorf("test %d: %w", i+1, err)
		}
		if c.Current {
			return nil, fmt.Errorf("test %d: current is forbidden in a suite", i+1)
		}
		if c.Name == "" {
			c.Name = fmt.Sprintf("case-%d", i+1)
		}
		if len(data) != 0 {
			expanded, err := json.Marshal(c)
			total += len(expanded)
			if err != nil || len(expanded) > MaxCaseBytes || total > 8<<20 {
				return nil, errors.New("expanded suite exceeds case or suite byte limit")
			}
		}
		cases[i] = c
	}
	return cases, nil
}

type TestResult struct {
	Name string `json:"name"`
	Report
}
type Suite struct {
	Engine     string       `json:"engine"`
	Results    []TestResult `json:"results"`
	Passed     int          `json:"passed"`
	Failed     int          `json:"failed"`
	DurationMS int64        `json:"duration_ms"`
}
type Executor func(context.Context, Case) Report

// ExecuteSuite preserves input order, including tests never started after a
// cancellation. Each worker uses a fresh context. There is no implicit retry.
func ExecuteSuite(ctx context.Context, engine string, cases []Case, workers int, run Executor) Suite {
	start := time.Now()
	suite := Suite{Engine: engine, Results: make([]TestResult, len(cases))}
	queue := make(chan int)
	var wg sync.WaitGroup
	for range min(len(cases), max(1, min(8, workers))) {
		wg.Go(func() {
			for i := range queue {
				c := cases[i]
				r := Report{Code: "cancelled", Steps: []Outcome{}}
				if ctx.Err() == nil {
					r = run(ctx, c)
				}
				suite.Results[i] = TestResult{c.Name, r}
			}
		})
	}
	for i := range cases {
		queue <- i
	}
	close(queue)
	wg.Wait()
	for _, r := range suite.Results {
		if r.Passed {
			suite.Passed++
		} else {
			suite.Failed++
		}
	}
	suite.DurationMS = time.Since(start).Milliseconds()
	return suite
}

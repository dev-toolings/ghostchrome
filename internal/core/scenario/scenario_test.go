package scenario

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

type fakePage struct {
	calls, probes, closes int
	err                   error
	cancel                context.CancelFunc
}

func (p *fakePage) Act(_ context.Context, s Step) error {
	p.calls++
	if p.cancel != nil {
		p.cancel()
	}
	return p.err
}
func (p *fakePage) Observe(context.Context, Check) (Observation, error) {
	p.probes++
	return Observation{Match: p.probes >= 3, Actual: "pending"}, nil
}
func (p *fakePage) Close() error                                { p.closes++; return nil }
func (p *fakePage) open(context.Context, *Events) (Page, error) { return p, nil }

func sample() Case {
	return Case{Steps: []Step{
		{Op: "navigate", URL: "https://example.test/"},
		{Op: "click", Target: "button", Expect: &Check{Kind: "text", Value: "confirmed"}},
	}}
}

func TestVerifyWithoutRedispatch(t *testing.T) {
	p := new(fakePage)
	r := Run(t.Context(), sample(), p.open)
	if !r.Passed || p.probes != 3 || p.calls != 2 || p.closes != 1 || len(r.Steps) != 2 {
		t.Fatalf("%+v %+v", r, p)
	}
}
func TestCancelErrorAndUnknown(t *testing.T) {
	for _, cancelRun := range []bool{false, true} {
		ctx, cancel := context.WithCancel(t.Context())
		p := &fakePage{err: errors.New("private input")}
		if cancelRun {
			p.cancel = cancel
			p.err = nil
		}
		r := Run(ctx, sample(), p.open)
		cancel()
		b, _ := json.Marshal(r)
		if r.Passed || p.calls != 1 || p.closes != 1 || strings.Contains(string(b), "private input") || r.Steps[0].State != "unknown" {
			t.Fatalf("%s, %+v", b, p)
		}
	}
}
func TestRejectBeforeOpening(t *testing.T) {
	for _, raw := range []string{
		`{"steps":[]}`,
		`{"steps":[{"op":"navigate","url":"https://example.test"}]}`,
		`{"steps":[{"op":"navigate","url":"file:///tmp/no","expect":{"kind":"title","value":"oops"}}]}`,
		`{"steps":[{"op":"click","target":"@1","expect":{"kind":"text","value":"x"}}]}`,
		`{"steps":[{"op":"expect","expect":{"kind":"bogus"}}]}`,
		`{"steps":[{"op":"expect","expect":{"kind":"text","value":""}}]}`,
		`{"steps":[{"op":"expect","expect":{"kind":"text","value":"x","extra":true}}]}`,
		`{"steps":[{"op":"expect","expect":{"kind":"title","value":"x"}}]}{}`,
	} {
		if _, err := Decode([]byte(raw)); err == nil {
			t.Fatalf("accepted %s", raw)
		}
	}
	c := sample()
	c.Steps = append(c.Steps, Step{Op: "click", Target: "#again"})
	p := new(fakePage)
	if r := Run(t.Context(), c, p.open); r.Passed || p.calls != 0 || p.closes != 0 {
		t.Fatal("unverified trailing mutation")
	}
}

func TestTimeoutDoesNotRetryClick(t *testing.T) {
	c := sample()
	c.Steps[1].TimeoutMS = 15
	p := &fakePage{probes: -10000}
	start := time.Now()
	r := Run(t.Context(), c, p.open)
	if time.Since(start) > time.Second || r.Passed || r.Code != "timeout" || p.calls != 2 || p.closes != 1 {
		t.Fatalf("%+v", r)
	}
}

func TestMissingValueCannotClearField(t *testing.T) {
	for _, step := range []string{
		`{"op":"fill","target":"input","expect":{"kind":"visible","target":"input"}}`,
		`{"op":"fill","target":"input","value":null,"expect":{"kind":"value","target":"input","value":""}}`,
		`{"op":"select","target":"select","expect":{"kind":"visible","target":"select"}}`,
		`{"op":"expect","expect":{"kind":"value","target":"input"}}`,
		`{"op":"expect","expect":{"kind":"value","target":"input","value":null}}`,
	} {
		if _, err := Decode([]byte(`{"current":true,"steps":[` + step + `]}`)); err == nil {
			t.Errorf("missing value accepted: %s", step)
		}
	}
	raw := []byte(`{"current":true,"steps":[{"op":"fill","target":"input","value":"","expect":{"kind":"value","target":"input","value":""}}]}`)
	if _, err := Decode(raw); err != nil {
		t.Fatal("explicit clear rejected", err)
	}
}

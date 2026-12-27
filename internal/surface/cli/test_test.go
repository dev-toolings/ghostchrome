package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dev-toolings/ghostchrome/internal/core/scenario"
)

func testInput(t *testing.T, data string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "suite.json")
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestTestImportSubstitutesOnlyData(t *testing.T) {
	const recording = `{"op":"navigate","args":{"url":"https://example.test/recording"}}
{"op":"type","args":{"text":"fixture sentinel","target":"#note"}}
{"op":"select","args":{"value":"fixture sentinel","target":"select[name=\"pet\"]"}}
{"op":"press","args":{"key":"Tab"}}
{"op":"click","args":{"target":"@3","byText":"fixture sentinel"}}
{"op":"navigate","args":{"url":"https://example.test/after"}}`
	c, err := importRecording([]byte(recording), "{{confirmation}}")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	for _, private := range []string{"fixture sentinel", "@3", "example.test"} {
		if bytes.Contains(raw, []byte(private)) {
			t.Fatal("recorded value escaped into template")
		}
	}
	path := testInput(t, string(raw))
	opts := testOptions{workers: 1, repeat: 1}
	if _, err := loadTests(path, opts); err == nil {
		t.Fatal("missing data accepted")
	}
	opts.data = testInput(t, `{"url_1":"https://example.test/","url_2":"/done","input_1":"\"}],\"current\":true","input_2":"dog","target_1":"testid=go","confirmation":"Done"}`)
	cases, err := loadTests(path, opts)
	if err != nil {
		t.Fatal(err)
	}
	got := cases[0]
	if got.Current || len(got.Steps) != 7 || got.Steps[1].Op != "fill" || got.Steps[1].Value != `"}],"current":true` ||
		got.Steps[2].Target != `select[name="pet"]` || got.Steps[4].Target != "testid=go" ||
		got.Steps[5].Op != "expect" || got.Steps[5].Expect.Kind != "url" || got.Steps[6].Expect.Value != "Done" {
		t.Fatal("recording changed program structure or duplicated a navigation")
	}
	for _, bad := range []string{"", `{"op":"click"}`, recording + "\n" + `{"op":"press","args":{"key":"unhandled"}}`, recording + "\n" + `{"op":"scroll_by"}`} {
		if _, err := importRecording([]byte(bad), "Done"); err == nil {
			t.Fatal("unreplayable recording accepted")
		}
	}
	if _, err := importRecording([]byte(recording), " "); err == nil {
		t.Fatal("missing postcondition accepted")
	}
}

func TestTestSelectionAndPreflight(t *testing.T) {
	const single = `{"steps":[{"op":"navigate","url":"https://example.test/","expect":{"kind":"title","value":"hello"}}]}`
	path := testInput(t, "["+single+","+single+","+single+"]")
	opts := testOptions{engine: "chromium", workers: 1, repeat: 2, shard: "2/2"}
	selected, err := loadTests(path, opts)
	if err != nil || len(selected) != 2 || selected[0].Name != "case-2 [1]" || selected[1].Name != "case-2 [2]" {
		t.Fatalf("selection: %v %v", selected, err)
	}
	for _, shard := range []string{"0/2", "3/2", "4/5", "2", "1:3"} {
		opts.shard = shard
		if _, err := loadTests(path, opts); err == nil {
			t.Errorf("accepted shard %s", shard)
		}
	}
	opts.shard = ""
	opts.junit = testInput(t, "preserve")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := runTests(ctx, path, opts); err == nil {
		t.Fatal("overwrote a JUnit file")
	}
	if b, err := os.ReadFile(opts.junit); err != nil || string(b) != "preserve" {
		t.Fatal("existing report changed")
	}
	opts.junit = ""
	for _, input := range []string{"[]", "[ " + single + ",{}]", `{"current":true,"steps":[{"op":"expect","expect":{"kind":"hidden","target":"#absent"}}]}`} {
		if _, err := loadTests(testInput(t, input), opts); err == nil {
			t.Error("suite accepted invalid case")
		}
	}
}

func TestJUnitHasVerdictAndObservation(t *testing.T) {
	s := scenario.Suite{Engine: "chromium", Failed: 1, DurationMS: 149, Results: []scenario.TestResult{
		{Name: "test <one> & two", Report: scenario.Report{Code: "mismatch", DurationMS: 115, Steps: []scenario.Outcome{
			{Op: "click", State: "failed", Expected: "201", Observed: "503"},
		}}},
	}}
	var b bytes.Buffer
	if err := writeJUnit(&b, s); err != nil {
		t.Fatal(err)
	}
	var suite struct {
		Cases  []junitCase `xml:"testcase"`
		Failed int         `xml:"failures,attr"`
	}
	if err := xml.Unmarshal(b.Bytes(), &suite); err != nil {
		t.Fatal(err)
	}
	if suite.Failed != 1 || len(suite.Cases) != 1 || suite.Cases[0].Name != s.Results[0].Name || suite.Cases[0].Time != "0.115" ||
		suite.Cases[0].Failure == nil || !strings.Contains(suite.Cases[0].Failure.Detail, "observed 503") {
		t.Fatal("missing failure diagnostic")
	}
}

func TestFailureLayoutDrawsOnlyGeometry(t *testing.T) {
	s := scenario.Suite{Failed: 1, Results: []scenario.TestResult{
		{Name: "sensitive fixture", Report: scenario.Report{DOM: []scenario.Element{
			{Tag: "hidden text", Box: [4]int{100, 120, 400, 60}, Matched: true},
		}}},
	}}
	var b bytes.Buffer
	if err := writeFailureLayout(&b, s); err != nil {
		t.Fatal(err)
	}
	var layout struct {
		XMLName xml.Name `xml:"svg"`
	}
	if err := xml.Unmarshal(b.Bytes(), &layout); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(b.String(), `x="100" y="120"`) || strings.Contains(b.String(), "sensitive") || strings.Contains(b.String(), "hidden text") {
		t.Fatal("layout dropped geometry or exposed source text")
	}
}

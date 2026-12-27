package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dev-toolings/ghostchrome/internal/core/artifact"
	"github.com/dev-toolings/ghostchrome/internal/core/engine"
	"github.com/go-rod/rod"
)

type recordingBuffer struct {
	sync.Mutex
	buf     bytes.Buffer
	clicked chan struct{}
	target  string
}

func (b *recordingBuffer) Write(data []byte) (int, error) {
	b.Lock()
	defer b.Unlock()
	if bytes.Contains(data, []byte(`"op":"click"`)) && bytes.Contains(data, []byte(b.target)) {
		select {
		case b.clicked <- struct{}{}:
		default:
		}
	}
	return b.buf.Write(data)
}

func TestRecordingImportRoundTrip(t *testing.T) {
	if testing.Short() {
		t.Skip("requires isolated Chrome")
	}
	var orders atomic.Int32
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" {
			orders.Add(1)
			w.WriteHeader(201)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<input id="note"><button id="order" onclick="fetch('/orders',{method:'POST'}).then(()=>this.textContent='Saved')">Order</button>`)
	}))
	defer site.Close()
	b, err := engine.NewBrowserWith(engine.BrowserOpts{Headless: true, TimeoutSec: 10})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	page, err := b.Page()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(page.GetContext(), 8*time.Second)
	defer cancel()
	page = page.Context(ctx)
	sink := &recordingBuffer{clicked: make(chan struct{}, 1)}
	rec := artifact.NewRecorder(page, sink, artifact.RecorderOpts{})
	if err := rec.Start(); err != nil {
		t.Fatalf("recorder start: %v", err)
	}
	defer rec.Stop()
	if _, err := engine.Navigate(page, site.URL+"/one?omit-query=1#omit-anchor", "load"); err != nil {
		t.Fatal(err)
	}
	if _, err := page.Eval(`() => {
		const note = document.querySelector('#note')
		note.value = 'test draft'
		note.dispatchEvent(new Event('input',{bubbles:true}))
		document.querySelector('#order').click()
	}`); err != nil {
		t.Fatal(err)
	}
	select {
	case <-sink.clicked:
	case <-time.After(2 * time.Second):
		t.Fatal("recorder emitted no click while active")
	}
	if err := page.Wait(rod.Eval(`() => document.querySelector('#order').textContent==='Saved'`)); err != nil {
		t.Fatal(err)
	}
	rec.Stop()
	if ctx.Err() != nil {
		t.Fatal("recorder only stopped when page was cancelled")
	}
	assertDetached := func() {
		t.Helper()
		got, err := page.Eval(`() => Object.getOwnPropertyNames(window).some(key => key.startsWith('__gcRec'))`)
		if err != nil || got.Value.Bool() {
			t.Fatalf("recorder listener or binding left on page: %v", err)
		}
	}
	assertDetached()
	if _, err := engine.Navigate(page, site.URL+"/two", "load"); err != nil {
		t.Fatal(err)
	}
	assertDetached()
	sink.Lock()
	raw := sink.buf.String()
	sink.Unlock()
	if strings.Contains(raw, "omit-query") || strings.Contains(raw, "omit-anchor") {
		t.Fatal("recorder captured navigation parameters")
	}
	c, err := importRecording([]byte(raw), "Saved")
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Steps) != 4 || c.Steps[1].Op != "fill" || c.Steps[2].Op != "click" {
		t.Fatal("recording lost or reordered actions")
	}
	out, err := json.Marshal(c)
	if err != nil || strings.Contains(string(out), "test draft") || strings.Contains(string(out), site.URL) {
		t.Fatal("template retained original data")
	}
	data, err := json.Marshal(map[string]string{"url_1": site.URL + "/replay", "input_1": "fixture"})
	if err != nil {
		t.Fatal(err)
	}
	report, err := runTests(t.Context(), testInput(t, string(out)), testOptions{engine: "chromium", workers: 1, repeat: 1, data: testInput(t, string(data))})
	if err != nil || report.Passed != 1 || orders.Load() != 2 {
		t.Fatalf("round trip: %v, %d passes, %d orders", err, report.Passed, orders.Load())
	}
	// Cancellation must also detach from a page that outlives the recorder.
	parent, stop := page.WithCancel()
	defer stop()
	sensitive := &recordingBuffer{clicked: make(chan struct{}, 1), target: "#note"}
	rec = artifact.NewRecorder(parent, sensitive, artifact.RecorderOpts{IncludeScrolls: true, IncludeHovers: true})
	if err := rec.Start(); err != nil {
		t.Fatal(err)
	}
	defer rec.Stop()
	if _, err := page.Eval(`() => {
		const note = document.querySelector('#note')
		note.type = 'password'
		note.value = 'omit-form'
		note.dispatchEvent(new Event('input',{bubbles:true}))
		document.querySelector('#order').focus()
	}`); err != nil {
		t.Fatal(err)
	}
	// A browser can generate a second click event for one physical key.
	if err := engine.PressKey(page, "Enter", "", nil); err != nil {
		t.Fatal(err)
	}
	if err := page.Wait(rod.Eval(`() => document.querySelector('#order').textContent==='Saved'`)); err != nil {
		t.Fatal(err)
	}
	if _, err := page.Eval(`() => document.querySelector('#note').click()`); err != nil {
		t.Fatal(err)
	}
	select {
	case <-sensitive.clicked:
	case <-time.After(2 * time.Second):
		t.Fatal("recorder never emitted the marker after pressing Enter")
	}
	stop()
	select {
	case <-rec.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("cancellation did not stop the recorder")
	}
	assertDetached()
	events := sensitive.buf.String()
	if !strings.Contains(events, `"op":"type"`) || strings.Contains(events, "omit-form") {
		t.Fatal("recorder captured sensitive input")
	}
	if strings.Count(events, `"op":"press"`) != 1 || strings.Count(events, `"op":"click"`) != 1 || orders.Load() != 3 {
		t.Fatalf("one keyboard action recorded as %d presses and %d extra clicks", strings.Count(events, `"op":"press"`), strings.Count(events, `"op":"click"`)-1)
	}
}

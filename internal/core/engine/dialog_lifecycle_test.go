package engine

import (
	"sync"
	"testing"

	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/cdp"
	"github.com/go-rod/rod/lib/proto"
)

func TestClosedSessionReleasesRodState(t *testing.T) {
	client := stalledInspectionClient{events: make(chan *cdp.Event), stallPrefix: "unused"}
	defer close(client.events)
	browser, stop := rod.New().NoDefaultDevice().Client(client).WithCancel()
	defer stop()
	if err := browser.Connect(); err != nil {
		t.Fatal(err)
	}
	closed, err := browser.PageFromTarget("sample")
	if err != nil {
		t.Fatal(err)
	}
	live := browser.PageFromSession("live")
	for _, page := range []*rod.Page{closed, live} {
		if _, err := (proto.PageNavigate{URL: "about:blank"}).Call(page); err != nil {
			t.Fatal(err)
		}
		if _, err := (proto.AccessibilityGetFullAXTree{}).Call(page); err != nil {
			t.Fatal(err)
		}
	}
	forgetPageEventState(closed)
	if closed.LoadState(&proto.PageNavigate{}) || closed.LoadState(&proto.AccessibilityGetFullAXTree{}) {
		t.Error("Rod retained CDP calls for a closed session")
	}
	if !live.LoadState(&proto.PageNavigate{}) || !live.LoadState(&proto.AccessibilityGetFullAXTree{}) ||
		!browser.LoadState("", &proto.TargetSetDiscoverTargets{}) {
		t.Error("closing one session discarded live or browser state")
	}
	if next, err := browser.PageFromTarget("sample"); err != nil || next == closed {
		t.Error("Rod reused a detached page")
	}
}

func TestDialogRegistryAcrossRequestClones(t *testing.T) {
	client := stalledInspectionClient{events: make(chan *cdp.Event), stallPrefix: "unused"}
	defer close(client.events)
	browser, stop := rod.New().NoDefaultDevice().Client(client).WithCancel()
	defer stop()
	if err := browser.Connect(); err != nil {
		t.Fatal(err)
	}
	page, err := browser.PageFromTarget("sample")
	if err != nil {
		t.Fatal(err)
	}
	defer forgetBrowserEventState(browser)
	count := func(m *sync.Map) int {
		var n int
		m.Range(func(k, _ any) bool {
			if k.(pageSessionKey).browser == browser {
				n++
			}
			return true
		})
		return n
	}
	policy := &DialogAutoPolicy{Accept: false}
	StartDialogAutoHandler(page, policy)
	for range 10 {
		clone, cancel := page.WithCancel()
		EnableDialogAutoAccept(clone)
		cancel()
	}
	if n := count(&dialogAutoPolicies); n != 1 {
		t.Errorf("policies for one session = %d, want 1", n)
	}
	if got, _ := dialogAutoPolicies.Load(sessionKey(page)); got != policy {
		t.Error("request clone overwrote the explicit dialog policy")
	}
	forgetPageEventState(page)
	for _, registry := range []*sync.Map{&dialogAutoOnce, &dialogAutoPolicies, &dialogAutoWaiters, &fileChooserOnce} {
		if n := count(registry); n != 0 {
			t.Errorf("registry entries retained after close = %d, want 0", n)
		}
	}
}

func TestClickHintsCloseWithSession(t *testing.T) {
	browser := rod.New()
	one := browser.PageFromSession("one")
	two := browser.PageFromSession("two")
	defer forgetBrowserEventState(browser)
	setClickHint(one, "nav")
	setClickHint(two, "popup")
	request := browser.PageFromSession("one")
	if !ClickNavHint(request) || ClickNavHint(two) {
		t.Fatal("click hint did not follow its CDP session")
	}
	forgetPageEventState(one)
	if ClickNavHint(request) || !ClickPopupHint(two) {
		t.Fatal("closing one session did not release exactly its own hint")
	}
	forgetBrowserEventState(browser)
	if ClickPopupHint(two) {
		t.Fatal("closed browser retained a click hint")
	}
}

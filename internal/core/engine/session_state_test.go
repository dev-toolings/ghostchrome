package engine

import (
	"path/filepath"
	"reflect"
	"testing"
)

func TestRefOrdinalsAreLocalToFrame(t *testing.T) {
	refs := assignRefSnapshots(map[string]ExtractedNode{
		"@1": {BackendNodeID: 1, Role: "button", Name: "Continue"},
		"@2": {BackendNodeID: 2, Role: "button", Name: "Continue", FrameID: "child"},
		"@3": {BackendNodeID: 3, Role: "button", Name: "Continue", FrameID: "child"},
		"@4": {BackendNodeID: 4, Role: "button", Name: "Continue", FrameID: "sibling"},
	})
	for ref, want := range map[string]int{"@1": 0, "@2": 0, "@3": 1, "@4": 0} {
		if refs[ref].Nth != want {
			t.Errorf("%s ordinal = %d, want %d", ref, refs[ref].Nth, want)
		}
	}
}

func TestSessionStateMergesStaleWriters(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	a, err := loadSessionState(path)
	if err != nil {
		t.Fatal(err)
	}
	b, err := loadSessionState(path)
	if err != nil {
		t.Fatal(err)
	}
	a.Emulation = EmulationState{Width: 390, Height: 844}
	a.Snapshots["a"] = PageSnapshot{TargetID: "a", URL: "https://a.test"}
	if err := saveSessionState(path, a); err != nil {
		t.Fatal(err)
	}
	b.CurrentTargetID = "b"
	b.Snapshots["b"] = PageSnapshot{TargetID: "b", URL: "https://b.test"}
	if err := saveSessionState(path, b); err != nil {
		t.Fatal(err)
	}
	got, err := loadSessionState(path)
	if err != nil {
		t.Fatal(err)
	}
	if got.Emulation.Width != 390 || got.CurrentTargetID != "b" || len(got.Snapshots) != 2 {
		t.Fatalf("independent changes lost: %+v", got)
	}
	// Explicit removal by a stale reader must not remove another tab.
	delete(a.Snapshots, "a")
	a.Emulation = EmulationState{}
	if err := saveSessionState(path, a); err != nil {
		t.Fatal(err)
	}
	got, err = loadSessionState(path)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Emulation.Empty() || got.CurrentTargetID != "b" || len(got.Snapshots) != 1 || got.Snapshots["b"].TargetID != "b" {
		t.Fatalf("merge did not preserve explicit deletion and independent update: %+v", got)
	}
}

func TestSetVideoStateRestoresInMemoryStateWhenPersistenceFails(t *testing.T) {
	previous := VideoState{Active: true, Filename: "previous.webm"}
	browser := &Browser{
		connected: true,
		statePath: t.TempDir(), // Rename onto a directory fails after writing the temp state.
		state:     &sessionState{Video: previous},
	}
	if err := browser.SetVideoState(VideoState{Active: true, Filename: "next.webm"}); err == nil {
		t.Fatal("expected session-state persistence error")
	}
	if got := browser.VideoState(); !reflect.DeepEqual(got, previous) {
		t.Fatalf("VideoState() = %#v, want %#v", got, previous)
	}
}

func TestRefOrdinalsForSparseSnapshots(t *testing.T) {
	refs := assignRefSnapshots(map[string]ExtractedNode{
		"@12": {BackendNodeID: 12, Role: "button", Name: "Next"},
		"@2":  {BackendNodeID: 2, Role: "button", Name: " next "},
		"@9":  {BackendNodeID: 9, Role: "button", Name: "NEXT"},
	})
	if refs["@2"].Nth != 0 || refs["@9"].Nth != 1 || refs["@12"].Nth != 2 {
		t.Fatal("sparse refs lost their numeric order")
	}
}

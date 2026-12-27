package scenario

import (
	"context"
	"errors"
	"testing"
)

func TestSharedPoolUsesSecondBrowserOnlyUnderLoad(t *testing.T) {
	p := NewSharedPool("")
	defer p.Close()
	ctx := context.Background()
	for range 20 {
		owner, err := p.reserve(ctx)
		if err != nil || owner != p {
			t.Fatal("sequential work used overflow")
		}
		<-owner.slots
	}
	for i := range 10 {
		owner, err := p.reserve(ctx)
		if err != nil || (i < 5) != (owner == p) {
			t.Fatalf("incorrect slot %d", i)
		}
	}
	cancelled, stop := context.WithCancel(ctx)
	stop()
	if _, err := p.reserve(cancelled); !errors.Is(err, context.Canceled) {
		t.Fatal("queue ignored cancellation")
	}
	<-p.slots
	if owner, err := p.reserve(ctx); err != nil || owner != p {
		t.Fatal("freed primary slot not reused")
	}
	for range 5 {
		<-p.slots
		<-p.overflow.slots
	}
	if p.browser != nil || p.overflow.browser != nil {
		t.Fatal("eager launch")
	}
	p.Close()
	if p.lifetime.Err() == nil || p.overflow.lifetime.Err() == nil {
		t.Fatal("pool lifetime leaked")
	}
}

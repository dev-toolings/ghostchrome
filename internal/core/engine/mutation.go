package engine

import (
	"fmt"
	"strings"
	"time"

	"github.com/go-rod/rod"
)

const defaultImminentDOMTimeout = 80 * time.Millisecond

// SnapshotMode controls post-mutation output.
type SnapshotMode string

const (
	SnapshotModeNone SnapshotMode = "none"
	SnapshotModeDiff SnapshotMode = "diff"
	SnapshotModeFull SnapshotMode = "full"
)

// ParseSnapshotMode accepts none/diff/full. Empty defaults to diff.
func ParseSnapshotMode(s string) (SnapshotMode, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "diff":
		return SnapshotModeDiff, nil
	case "none":
		return SnapshotModeNone, nil
	case "full":
		return SnapshotModeFull, nil
	default:
		return "", fmt.Errorf("invalid snapshot mode %q: use none, diff, or full", s)
	}
}

// CaptureMutation invalidates the extract cache, takes a skeleton snapshot,
// persists refs, and returns the compact diff against prev.
func CaptureMutation(b *Browser, page *rod.Page, prev *PageSnapshot) (SnapshotDiff, *ExtractionResult, error) {
	diff, snap, err := CaptureMutationSnapshot(b, page, prev)
	if snap == nil {
		return diff, nil, err
	}
	return diff, snap.CachedExtraction, err
}

// CaptureMutationSnapshot returns the same ref table used for the diff, so
// the runtime need not rebuild and sort it or request the target info again.
func CaptureMutationSnapshot(b *Browser, page *rod.Page, prev *PageSnapshot) (SnapshotDiff, *PageSnapshot, error) {
	if page == nil {
		return SnapshotDiff{Unchanged: true}, nil, nil
	}
	if b != nil {
		_ = b.InvalidateCachedExtract(page)
	}
	// A pre-action watch lets us wait before the first read on quiet pages.
	// Always read after the wait, including for non-DOM state, shadow roots
	// and frames. Never reuse an earlier action's extraction.
	waited := watchForAction(page).check(page, "(ms) => this.waitIfQuiet(ms)", defaultImminentDOMTimeout.Milliseconds())
	var prevRefs map[string]RefSnapshot
	if prev != nil {
		prevRefs = prev.Refs
	}
	for {
		result, err := Extract(page, LevelSkeleton, "", false)
		if err != nil {
			return SnapshotDiff{Unchanged: true}, nil, err
		}
		if prev.BoundRefs() {
			// A popup may have the same ordinal and backend ID as its opener.
			if prev.TargetID == string(page.TargetID) {
				result.BindRefs(prev)
			} else {
				result.BindRefs(nil)
			}
		}
		curr, err := BuildSnapshot(page, result)
		if err != nil {
			return SnapshotDiff{Unchanged: true}, nil, err
		}
		diff := DiffRefs(prevRefs, curr.Refs)
		if !diff.Unchanged || waited {
			if b != nil {
				_ = b.saveSnapshot(page, curr)
			}
			return diff, curr, nil
		}
		// Synchronous edits that did not change refs may precede an XHR.
		// Keep the second chance when no watch was available, too.
		_ = waitForImminentDOM(page, defaultImminentDOMTimeout)
		waited = true
	}
}

// WaitForImminentDOM briefly gives an action-triggered DOM update a chance to
// land. It is intended only for post-mutation snapshot paths.
func WaitForImminentDOM(page *rod.Page, timeout time.Duration) error {
	return waitForImminentDOM(page, timeout)
}

// waitForImminentDOM resolves after the first DOM mutation or timeout. Waiting
// for the bounded timeout on a static page also covers delayed XHR callbacks;
// animation frames alone can run before their response arrives on fast hosts.
func waitForImminentDOM(page *rod.Page, timeout time.Duration) error {
	if page == nil {
		return nil
	}
	if timeout <= 0 {
		timeout = defaultImminentDOMTimeout
	}

	probe := page.Timeout(timeout + time.Second)
	defer probe.CancelTimeout()
	_, err := probe.Eval(`(timeout) => new Promise((resolve) => {
		let settled = false;
		let timer;
		let observer;
		const finish = () => {
			if (settled) return;
			settled = true;
			observer.disconnect();
			clearTimeout(timer);
			resolve();
		};
		observer = new MutationObserver(finish);
		observer.observe(document, {
			childList: true,
			attributes: true,
			characterData: true,
			subtree: true,
		});
		timer = setTimeout(finish, timeout);
	})`, timeout.Milliseconds())
	return err
}

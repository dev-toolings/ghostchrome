package engine

import (
	"context"
	"fmt"
	"strings"

	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/proto"
)

const maxIframeDepth = 3

// frameElements walks one document, including closed shadow roots. CSS queries
// cannot see these hosts' contents. Stop at frame owners: child documents must
// be inspected through their own frame/session, never through the parent DOM.
func frameElements(page *rod.Page, root *proto.DOMNode) ([]*rod.Element, error) {
	if root == nil && page.IsIframe() {
		var err error
		root, err = resolveScope(page, "html")
		if err != nil {
			return nil, err
		}
	} else if root == nil {
		// Avoid transferring the entire DOM of a frame-free page. A remote
		// iframe can be absent from this renderer's frame tree, so also
		// check for iframe targets. Uncertainty keeps the full DOM walk.
		tree, err := (proto.PageGetFrameTree{}).Call(page)
		if err == nil && tree.FrameTree != nil && len(tree.FrameTree.ChildFrames) == 0 {
			frames, err := (proto.TargetGetTargets{Filter: proto.TargetTargetFilter{{Type: "iframe"}}}).Call(page)
			if err == nil && len(frames.TargetInfos) == 0 {
				return nil, nil
			}
		}
		depth := -1
		doc, err := (proto.DOMGetDocument{Depth: &depth, Pierce: true}).Call(page)
		if err != nil {
			return nil, err
		}
		root = doc.Root
	}
	var elements []*rod.Element
	var walk func(*proto.DOMNode) error
	walk = func(node *proto.DOMNode) error {
		if node == nil {
			return nil
		}
		if strings.EqualFold(node.NodeName, "iframe") || strings.EqualFold(node.NodeName, "frame") {
			el, err := elementFromBackend(page, node.BackendNodeID)
			if err != nil {
				return err
			}
			elements = append(elements, el)
			return nil
		}
		for _, children := range [][]*proto.DOMNode{node.Children, node.ShadowRoots} {
			for _, child := range children {
				if err := walk(child); err != nil {
					return err
				}
			}
		}
		return nil
	}
	err := walk(root)
	return elements, err
}

func releaseFrameElements(elements []*rod.Element) {
	for _, el := range elements {
		ReleaseElement(el)
	}
}

// FramePage preserves Rod's frame geometry for in-process frames. An OOPIF
// needs its own CDP target/session (Chromium uses the frame ID as target ID),
// as in Playwright's FrameSession routing. Do not disable site isolation.
func FramePage(owner *rod.Element) (*rod.Page, error) {
	node, err := owner.Describe(1, true)
	if err != nil {
		return nil, err
	}
	if node.FrameID == "" {
		return nil, fmt.Errorf("frame has no document yet")
	}
	if node.ContentDocument != nil {
		frame, err := owner.Frame()
		if err != nil {
			return nil, err
		}
		if g, ok := owner.Page().GetContext().Value(elementGroupKey{}).(*elementGroup); ok && g.owner == owner.Object.ObjectID {
			frame = frame.Context(context.WithValue(frame.GetContext(), frameGroupKey{}, g.name))
		}
		return frame, nil
	}
	// Viewport emulation is only valid on top-level targets. Rod otherwise
	// applies its default device while attaching every new target.
	browser := owner.Page().Browser()
	// Clone before changing the default device, retaining the browser lifetime
	// for Rod's cached target. Only the returned handle gets the action deadline.
	page, err := browser.Context(browser.GetContext()).NoDefaultDevice().PageFromTarget(proto.TargetTargetID(node.FrameID))
	if err != nil {
		return nil, fmt.Errorf("attach frame: %w", err)
	}
	return page.Context(owner.GetContext()), nil
}

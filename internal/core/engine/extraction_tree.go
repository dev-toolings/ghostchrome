package engine

import (
	"encoding/json"

	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/proto"
)

// Snapshots need computed accessibility values. The source lists, references
// to related nodes and ignored reasons can be much larger than these values.
// Keep this projection private to extraction. Locator and inspection code
// continue to use Rod's full protocol types.
type extractAXValue struct {
	Value any `json:"value"`
}

type extractAXNode struct {
	NodeID           proto.AccessibilityAXNodeID   `json:"nodeId"`
	ParentID         proto.AccessibilityAXNodeID   `json:"parentId"`
	ChildIDs         []proto.AccessibilityAXNodeID `json:"childIds"`
	BackendDOMNodeID proto.DOMBackendNodeID        `json:"backendDOMNodeId"`
	Ignored          bool                          `json:"ignored"`
	Role             extractAXValue                `json:"role"`
	Name             extractAXValue                `json:"name"`
	Value            extractAXValue                `json:"value"`
	Properties       []struct {
		Name  proto.AccessibilityAXPropertyName `json:"name"`
		Value *extractAXValue                   `json:"value"`
	} `json:"properties"`
}

type extractAXTree struct {
	Nodes []*extractAXNode `json:"nodes"`
}

// Use Rod's normal session, cancellation, command and state tracking. Only
// the response destination differs from the generated protocol method.
func readExtractionTree(page *rod.Page, req proto.Request) (*extractAXTree, error) {
	data, err := page.Call(page.GetContext(), string(page.GetSessionID()), req.ProtoReq(), req)
	if err != nil {
		return nil, err
	}
	var tree extractAXTree
	if err := json.Unmarshal(data, &tree); err != nil {
		return nil, err
	}
	return &tree, nil
}

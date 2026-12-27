package engine

import (
	"crypto/rand"
	"strings"
)

// BindRefs scopes a fresh extraction to one snapshot. On mutation diffs, only
// the same backend node at the same ordinal can keep a previously issued ref.
// No history, page script or extra CDP round trip is needed.
func (r *ExtractionResult) BindRefs(prev *PageSnapshot) {
	if r == nil || len(r.Refs) == 0 {
		return
	}
	suffix := "~" + rand.Text()[:12]
	previous := make(map[string]string)
	if prev != nil {
		for ref := range prev.Refs {
			if base, _, bound := strings.Cut(ref, "~"); bound {
				previous[base] = ref
			}
		}
	}
	refs := make(map[string]ExtractedNode, len(r.Refs))
	var bind func([]ExtractedNode)
	bind = func(nodes []ExtractedNode) {
		for i := range nodes {
			n := &nodes[i]
			bind(n.Children)
			if n.Ref == "" {
				continue
			}
			old := previous[n.Ref]
			next := n.Ref + suffix
			if old != "" {
				info := prev.Refs[old]
				if info.BackendNodeID == n.BackendNodeID && info.FrameID == n.FrameID &&
					info.Role == n.Role && info.Name == n.Name && info.Href == n.Href {
					next = old
				}
			}
			n.Ref = next
			refs[next] = *n
		}
	}
	bind(r.Nodes)
	r.Refs = refs
}

// BoundRefs reports the ref mode of a uniform snapshot.
func (s *PageSnapshot) BoundRefs() bool {
	if s != nil {
		for ref := range s.Refs {
			return strings.Contains(ref, "~")
		}
	}
	return false
}

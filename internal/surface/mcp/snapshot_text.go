package mcp

import (
	"context"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/dev-toolings/ghostchrome/internal/core/engine"
	mcpgo "github.com/mark3labs/mcp-go/mcp"
)

// Keep HTML reads outside withPageInfo. They never start a browser, adopt a
// tab or overwrite the user's current references.
func (s *Server) readHTML(ctx context.Context, rawURL, format string) (*mcpgo.CallToolResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return errResult(errServerClosed)
	}
	doc, err := engine.ReadHTMLText(ctx, rawURL, s.opts.Proxy, s.opts.Policy)
	if err != nil {
		return errResult(err)
	}
	header := fmt.Sprintf("[%d] %q %q | HTML source, no scripts or refs", doc.Page.Status, doc.Page.Title, doc.Page.URL)
	if format == "text" {
		return mcpgo.NewToolResultText(header + "\n" + doc.Text), nil
	}
	return jsonResult(doc, header)
}

// snapshotText formats an already recorded snapshot. Unlike the CLI's agent
// profile, it must never fold adjacent controls or truncate their names.
func snapshotText(pv *engine.PreviewResult) string {
	var out strings.Builder
	page, summary := pv.PageInfo, pv.Summary
	fmt.Fprintf(&out, "[%d] %q %q | %d interactive, %d requests, %d failed, %d errors, %d warnings",
		page.Status, page.Title, page.URL, summary.InteractiveCount, summary.TotalRequests,
		summary.FailedRequests, summary.ErrorCount, summary.WarningCount)
	for _, entry := range pv.Errors {
		fmt.Fprintf(&out, "\n%s %s %q", entry.Type, entry.Level, entry.Message)
		if entry.Source != "" && entry.Source != entry.Message {
			fmt.Fprintf(&out, " %q", entry.Source)
		}
	}
	for _, req := range pv.Network {
		if req.Failed() {
			fmt.Fprintf(&out, "\n[%d] %s %q", req.Status, req.Method, req.URL)
			if req.Error != "" {
				fmt.Fprintf(&out, " %q", req.Error)
			}
		}
	}
	if pv.DOM != nil {
		for _, warning := range pv.DOM.Warnings {
			fmt.Fprintf(&out, "\nwarning %q", warning)
		}
		origin := ""
		if u, err := url.Parse(page.URL); err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != "" {
			origin = u.Scheme + "://" + u.Host
		}
		writeSnapshotNodes(&out, pv.DOM.Nodes, origin, "", "")
	}
	return out.String()
}

func writeSnapshotNodes(out *strings.Builder, nodes []engine.ExtractedNode, origin, indent, parent string) {
	for i := range nodes {
		n := &nodes[i]
		// Chrome exposes a control's accessible name again as a text leaf.
		// A repeated sibling, a distinct child label or a ref is meaningful.
		text := n.Role == "StaticText" && n.Ref == ""
		if text && n.Name == parent && n.Value == "" && len(n.Children) == 0 {
			continue
		}
		out.WriteByte('\n')
		out.WriteString(indent)
		if n.Ref != "" {
			out.WriteString(n.Ref)
			out.WriteByte(' ')
		}
		if !text {
			out.WriteString(n.Role)
		}
		if n.Name != "" {
			if !text {
				out.WriteByte(' ')
			}
			out.WriteString(strconv.Quote(n.Name))
		}
		if n.Value != "" {
			out.WriteString(" value=")
			out.WriteString(strconv.Quote(n.Value))
		}
		if n.Href != "" {
			href := n.Href
			if path, ok := strings.CutPrefix(href, origin); ok && strings.HasPrefix(path, "/") && !strings.HasPrefix(path, "//") {
				href = path
			}
			out.WriteString(" href=")
			out.WriteString(strconv.Quote(href))
		}
		if n.Type != "" {
			out.WriteString(" type=")
			out.WriteString(strconv.Quote(n.Type))
		}
		if n.Level != 0 {
			out.WriteString(" level=")
			out.WriteString(strconv.Itoa(n.Level))
		}
		if n.Checked != nil {
			out.WriteString(" checked=")
			out.WriteString(strconv.FormatBool(*n.Checked))
		}
		if n.Disabled {
			out.WriteString(" disabled")
		}
		if len(n.Children) != 0 {
			writeSnapshotNodes(out, n.Children, origin, indent+" ", n.Name)
		}
	}
}

package mcp

import (
	"context"
	"encoding/json"
	"time"

	"github.com/dev-toolings/ghostchrome/internal/core/scenario"
	mcpgo "github.com/mark3labs/mcp-go/mcp"
)

func (s *Server) handleScenario(ctx context.Context, req mcpgo.CallToolRequest) (*mcpgo.CallToolResult, error) {
	raw, err := json.Marshal(req.GetArguments())
	if err != nil {
		return mcpgo.NewToolResultError("invalid scenario arguments"), nil
	}
	c, err := scenario.Decode(raw)
	if err != nil {
		return errResult(err)
	}
	var report scenario.Report
	if c.Current {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.closed || s.page == nil {
			return mcpgo.NewToolResultError("scenario requires an open current page"), nil
		}
		report, err = s.bindOps(s.page).RunCurrentScenario(ctx, c)
		s.lastActivity = time.Now()
		if err != nil {
			return errResult(err)
		}
	} else {
		// The pool owns its own browser and lifetime. Never hold the interactive
		// page lock while waiting for an isolated scenario.
		report = s.tests.Run(ctx, c)
	}
	result, err := jsonResult(report, "")
	if err == nil && !report.Passed {
		result.IsError = true
	}
	return result, err
}

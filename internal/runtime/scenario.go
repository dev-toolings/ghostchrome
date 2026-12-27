package runtime

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/dev-toolings/ghostchrome/internal/core/scenario"
)

func (s *Session) opScenario(raw json.RawMessage) (any, error) {
	return s.runScenario(context.Background(), raw)
}

func (s *Session) runScenario(ctx context.Context, raw json.RawMessage) (any, error) {
	c, err := scenario.Decode(raw)
	if err != nil {
		return nil, err
	}
	if c.Current {
		return s.RunCurrentScenario(ctx, c)
	}
	if s.tests == nil {
		s.tests = scenario.NewPool(1, s.cfg.ScenarioProxy)
	}
	return s.tests.Run(ctx, c), nil
}

// RunCurrentScenario is opt-in. Never create or silently recover a missing
// interactive target: a negative assertion could pass on a new blank page.
func (s *Session) RunCurrentScenario(ctx context.Context, c scenario.Case) (scenario.Report, error) {
	if s.page == nil || s.browser == nil || s.page.GetContext().Err() != nil {
		return scenario.Report{}, errors.New("scenario requires an open current page")
	}
	if err := s.InvalidateRefs(); err != nil {
		return scenario.Report{}, errors.New("cannot invalidate current references")
	}
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(s.page.GetContext(), cancel)
	defer stop()
	defer cancel()
	return scenario.Run(ctx, c, scenario.Current(s.page)), nil
}

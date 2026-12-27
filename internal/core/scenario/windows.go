package scenario

import (
	"context"

	"github.com/dev-toolings/ghostchrome/internal/core/engine"
	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/proto"
)

func (p *chromePage) leaveFrames() {
	for _, owner := range p.frames {
		engine.ReleaseElement(owner)
	}
	p.frames = nil
	p.page = p.top
}

// Only switch to a unique child of the current target in this test context.
func (p *chromePage) switchWindow(ctx context.Context, op string) error {
	if p.owner == nil {
		return Unsupported
	}
	var next *rod.Page
	if op == "opener" {
		if p.opener == nil {
			return NotReady
		}
		next = p.opener
		p.opener = nil
	} else {
		if p.opener != nil {
			return Ambiguous
		}
		var dest proto.TargetTargetID
		err := poll(ctx, func() (bool, error) {
			targets, err := (proto.TargetGetTargets{}).Call(p.owner.Context(ctx))
			if err != nil {
				return false, err
			}
			for _, t := range targets.TargetInfos {
				if t.Type != "page" || t.BrowserContextID != p.id || t.OpenerID != p.top.TargetID {
					continue
				}
				if dest != "" {
					return false, Ambiguous
				}
				dest = t.TargetID
			}
			return dest != "", nil
		})
		if err != nil {
			return err
		}
		next, err = p.owner.PageFromTarget(dest)
		if err != nil {
			return err
		}
		p.opener = p.top
	}
	p.leaveFrames()
	if p.stop != nil {
		p.stop()
		p.stop = nil
	}
	p.page, p.top = next, next
	return p.listen(p.lifetime, p.events)
}

func (p *wdPage) switchWindow(ctx context.Context, op string) error {
	var dest string
	if op == "opener" {
		if p.opener == "" {
			return NotReady
		}
		dest, p.opener = p.opener, ""
	} else {
		if p.opener != "" {
			return Ambiguous
		}
		if err := p.call(ctx, "GET", "/window", nil, &p.opener); err != nil {
			return err
		}
		err := poll(ctx, func() (bool, error) {
			var windows []string
			if err := p.call(ctx, "GET", "/window/handles", nil, &windows); err != nil {
				return false, err
			}
			for _, w := range windows {
				if w == p.opener {
					continue
				}
				if dest != "" {
					return false, Ambiguous
				}
				dest = w
			}
			return dest != "", nil
		})
		if err != nil {
			return err
		}
	}
	return p.call(ctx, "POST", "/window", map[string]string{"handle": dest}, nil)
}

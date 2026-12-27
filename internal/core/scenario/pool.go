package scenario

import (
	"context"
	"sync"
	"time"

	"github.com/dev-toolings/ghostchrome/internal/core/engine"
)

// Pool owns a lazy, headless test browser. No interactive tab or shared
// profile is borrowed. The lock protects only startup and ownership.
type Pool struct {
	mu       sync.Mutex
	browser  *engine.Browser
	proxy    string
	slots    chan struct{}
	lifetime context.Context
	stop     context.CancelFunc
	tasks    sync.WaitGroup
	active   int
	last     time.Time
	overflow *Pool
}

func NewPool(workers int, proxy string) *Pool {
	life, stop := context.WithCancel(context.Background())
	return &Pool{slots: make(chan struct{}, max(1, min(8, workers))), proxy: proxy, lifetime: life, stop: stop}
}

// NewSharedPool starts a second browser only when five isolated contexts
// are already in use. Sequential calls always reuse the primary browser.
func NewSharedPool(proxy string) *Pool {
	p := NewPool(5, proxy)
	p.overflow = NewPool(5, proxy)
	return p
}

func (p *Pool) reserve(ctx context.Context) (*Pool, error) {
	var overflow chan struct{}
	if p.overflow != nil {
		select {
		case p.slots <- struct{}{}:
			return p, nil
		default:
			overflow = p.overflow.slots
		}
	}
	select {
	case p.slots <- struct{}{}:
		return p, nil
	case overflow <- struct{}{}:
		return p.overflow, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (p *Pool) Run(parent context.Context, c Case) Report {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	detach := context.AfterFunc(p.lifetime, cancel)
	defer detach()
	return Run(ctx, c, func(ctx context.Context, e *Events) (Page, error) {
		owner, err := p.reserve(ctx)
		if err != nil {
			return nil, err
		}
		b, err := owner.acquire(ctx)
		if err != nil {
			<-owner.slots
			return nil, err
		}
		page, err := openChrome(ctx, b.RodBrowser(), e)
		if err != nil {
			owner.release()
			return nil, err
		}
		page.release = owner.release
		return page, nil
	})
}

func (p *Pool) acquire(ctx context.Context) (*engine.Browser, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.lifetime.Err() != nil {
		return nil, context.Canceled
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if p.browser == nil {
		b, err := engine.NewBrowserWith(engine.BrowserOpts{Headless: true, TimeoutSec: 15, Proxy: p.proxy})
		if err != nil {
			return nil, err
		}
		p.browser = b
	}
	p.tasks.Add(1)
	p.active++
	return p.browser, nil
}
func (p *Pool) release() {
	p.mu.Lock()
	p.active--
	p.last = time.Now()
	p.mu.Unlock()
	<-p.slots
	p.tasks.Done()
}

func (p *Pool) Reap(idle time.Duration) {
	if p.overflow != nil {
		p.overflow.Reap(min(idle, 30*time.Second))
	}
	p.reapBrowser(idle)
}

func (p *Pool) reapBrowser(idle time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.active == 0 && p.browser != nil && time.Since(p.last) >= idle {
		p.browser.Close()
		p.browser = nil
	}
}

func (p *Pool) Close() {
	p.mu.Lock()
	p.stop()
	p.mu.Unlock()
	if p.overflow != nil {
		p.overflow.Close()
	}
	p.tasks.Wait()
	p.reapBrowser(0)
}

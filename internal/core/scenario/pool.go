package scenario

import (
	"context"
	"sync"
	"time"

	"github.com/dev-toolings/ghostchrome/internal/core/engine"
)

// Pool owns one lazy, headless test browser. No interactive tab or shared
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
}

func NewPool(workers int, proxy string) *Pool {
	life, stop := context.WithCancel(context.Background())
	return &Pool{slots: make(chan struct{}, max(1, min(8, workers))), proxy: proxy, lifetime: life, stop: stop}
}

func (p *Pool) Run(parent context.Context, c Case) Report {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	detach := context.AfterFunc(p.lifetime, cancel)
	defer detach()
	return Run(ctx, c, func(ctx context.Context, e *Events) (Page, error) {
		select {
		case p.slots <- struct{}{}:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		b, err := p.acquire(ctx)
		if err != nil {
			<-p.slots
			return nil, err
		}
		page, err := openChrome(ctx, b.RodBrowser(), e)
		if err != nil {
			p.release()
			return nil, err
		}
		page.release = p.release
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
	p.tasks.Wait()
	p.Reap(0)
}

package main

import (
	"sync"
	"time"
)

// Gate tracks whether the app is connected and actively viewing the player page so kk-tubed only decodes frames
// while the app is alive (within gateTTL). Motion/park state does not block video or thumbnails.
const gateTTL = 3 * time.Second

type Gate struct {
	mu     sync.Mutex
	until  time.Time
	view   bool
	now    func() time.Time
	change chan struct{}
}

func NewGate() *Gate { return &Gate{now: time.Now, change: make(chan struct{})} }

func (g *Gate) Beat(_ bool, view bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	was, v := g.now().Before(g.until), g.view
	g.until = g.now().Add(gateTTL)
	g.view = view
	if !was || v != view {
		close(g.change)
		g.change = make(chan struct{})
	}
}

func (g *Gate) Close() {
	g.mu.Lock()
	defer g.mu.Unlock()
	was, v := g.now().Before(g.until), g.view
	g.until = time.Time{}
	g.view = false
	if was || v {
		close(g.change)
		g.change = make(chan struct{})
	}
}

func (g *Gate) Parked() bool { g.mu.Lock(); defer g.mu.Unlock(); return g.now().Before(g.until) }

// Open: app is alive and somebody looks at the player's page (else decoding pictures is wasted work).
func (g *Gate) Open() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.view && g.now().Before(g.until)
}

func (g *Gate) Changed() <-chan struct{} { g.mu.Lock(); defer g.mu.Unlock(); return g.change }

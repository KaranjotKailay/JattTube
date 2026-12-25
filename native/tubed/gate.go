package main

import (
	"sync"
	"time"
)

// Gate decides whether pictures may be shown. It is closed unless the app, which reads the car's own signals, said
// "parked" within the last gateTTL. A crashed app, a closed one, a lost connection or an unknown state all leave it
// closed. There is no setting that opens it.
const gateTTL = 3 * time.Second

type Gate struct {
	mu     sync.Mutex
	until  time.Time
	view   bool
	now    func() time.Time
	change chan struct{}
}

func NewGate() *Gate { return &Gate{now: time.Now, change: make(chan struct{})} }

func (g *Gate) Beat(parked, view bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	was, v := g.now().Before(g.until), g.view
	if parked {
		g.until = g.now().Add(gateTTL)
	} else {
		g.until = time.Time{}
	}
	g.view = view
	if was != parked || v != view {
		close(g.change)
		g.change = make(chan struct{})
	}
}
func (g *Gate) Parked() bool { g.mu.Lock(); defer g.mu.Unlock(); return g.now().Before(g.until) }

// Open: parked, and somebody looks at the player's page (else decoding pictures is wasted work).
func (g *Gate) Open() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.view && g.now().Before(g.until)
}

func (g *Gate) Changed() <-chan struct{} { g.mu.Lock(); defer g.mu.Unlock(); return g.change }

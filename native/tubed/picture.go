package main

// The pictures of the video that plays: decoded a few ahead, shown when the sound is there, in the best quality the
// connection and the head unit manage. The last one stays on the screen until the next comes: never a black one between.

import (
	"context"
	"fmt"
	"io"
	"log"
	"math"
	"os"
	"strings"
	"syscall"
	"time"
)

type level struct {
	st   *Stream
	url  string
	need float64 // bytes a second
}

// ladder: the video as chosen, then its smaller versions.
func (p *Player) ladder(r *Resolved) (l []*level) {
	for _, st := range append([]*Stream{r.Video}, r.Lower...) {
		n := st.Rate * 125
		if st.Size > 0 && r.Duration > 0 {
			n = float64(st.Size) / r.Duration
		}
		if n <= 0 { // not told: about what H.264 takes
			n = float64(max(st.W*st.H, 1)) * 0.25
		}
		l = append(l, &level{st: st, need: n})
	}
	return
}

// limit: no higher picture than this for now; 0: any. The head unit may only have been busy for a moment.
func (p *Player) limit() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	if time.Since(p.mostT) > 10*time.Minute {
		p.most = 0
	}
	return p.most
}

// choose: the best that plays without waiting, from what is known by now.
func (p *Player) choose(l []*level) int {
	speed := p.streams.Speed()
	most := p.limit()
	for k, v := range l {
		if k == len(l)-1 || (speed == 0 || v.need*1.3 <= speed) && (most == 0 || v.st.H <= most) {
			return k
		}
	}
	return 0
}

// film is one decoder and its next pictures.
type film struct {
	k         int
	from, fps float64
	w, h      int
	ch, free  chan []byte
	head      []byte
	n         int // of head
	cancel    context.CancelFunc
	born      time.Time
	timed     bool
	over      bool
}

const filmAhead = 6

func (f *film) ready() bool {
	if f.head == nil && !f.over {
		select {
		case b, ok := <-f.ch:
			f.head, f.over = b, !ok
		default:
		}
	}
	return f.head != nil
}
func (f *film) pts() float64 { return f.from + float64(f.n)/f.fps }
func (f *film) pop()         { f.free <- f.head; f.head = nil; f.n++ }

func (p *Player) roll(ctx context.Context, v *level, k int, from float64) *film {
	w, h := fit(v.st.W, v.st.H, 1080)
	if frameBytes(w, h) > p.frames.max {
		w, h = fit(v.st.W, v.st.H, 720)
	}
	fps := v.st.FPS
	if fps < 5 || fps > 30 {
		fps = 30
	}
	fctx, cancel := context.WithCancel(ctx)
	f := &film{k: k, from: from, fps: fps, w: w, h: h, ch: make(chan []byte, filmAhead), free: make(chan []byte, filmAhead+1), cancel: cancel, born: time.Now()}
	for i := 0; i <= filmAhead; i++ {
		f.free <- nil
	}
	go func() {
		defer close(f.ch)
		defer cancel()
		c, out, err := p.ffmpeg(fctx, "-threads", "3", "-ss", secs(from), "-i", v.url, "-an", "-sn",
			"-vf", fmt.Sprintf("fps=%.3f,scale=%d:%d:flags=fast_bilinear,format=yuv420p", fps, w, h), "-f", "rawvideo", "pipe:1")
		if err != nil {
			log.Printf("decoder: %v", err)
			return
		}
		if o, ok := out.(*os.File); ok { // a picture in two goes, not in twenty
			if rc, err := o.SyscallConn(); err == nil {
				rc.Control(func(fd uintptr) { syscall.Syscall(syscall.SYS_FCNTL, fd, 1031 /* F_SETPIPE_SZ */, 1<<20) })
			}
		}
		defer func() { cancel(); out.Close(); c.Wait() }()
		for {
			var b []byte
			select {
			case b = <-f.free:
			case <-fctx.Done():
				return
			}
			if b == nil {
				b = make([]byte, frameBytes(w, h))
			}
			if _, err := io.ReadFull(out, b); err != nil {
				return
			}
			select {
			case f.ch <- b:
			case <-fctx.Done():
				return
			}
		}
	}()
	return f
}

// hold stops the clock, and with it the sound, while there is no picture to go on with; both go on together.
func (p *Player) hold(gen int, on bool) {
	p.mu.Lock()
	ch := gen == p.gen && p.held != on
	if ch {
		p.held = on
		switch {
		case on && p.state == Playing:
			p.state = Loading
			p.clock.Run(false)
		case !on && p.state == Loading && !p.carOn:
			p.state = Paused
			if p.want {
				p.state = Playing
				p.clock.Run(true)
			}
		}
	}
	p.mu.Unlock()
	if ch {
		p.emit("state")
	}
}

// put shows a picture of session gen.
func (p *Player) put(gen int, f *film) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if gen != p.gen {
		return false
	}
	p.frames.Put(f.head, f.w, f.h)
	if p.idx >= 0 && p.idx < len(p.queue) {
		p.shownID = p.queue[p.idx].ID
	}
	return true
}

const (
	dryFor    = 700 * time.Millisecond // without a picture this long: the sound waits too
	lateMost  = 0.35                   // seconds the picture may be behind
	dryMost   = 10 * time.Second       // but no longer than this: it has minutes ready, the picture joins it later
	slowFor   = 2500 * time.Millisecond
	riseLeast = 15 * time.Second
)

// video shows the pictures while the gate is open, and only then. ctx ends it. first: closed once the first one is on
// the screen and enough after it is there.
func (p *Player) video(ctx context.Context, gen int, r *Resolved, first chan struct{}) {
	l := p.ladder(r)
	k := p.choose(l)
	var cur, nx *film
	look, opened, wait := time.Now(), time.Now(), 500*time.Millisecond
	shut := func() {
		for _, f := range []*film{cur, nx} {
			if f != nil {
				f.cancel()
			}
		}
		cur, nx = nil, nil
	}
	defer shut()
	defer p.hold(gen, false)
	defer p.streams.most.Store(0)
	running := func() (bool, float64) {
		p.mu.Lock()
		defer p.mu.Unlock()
		return p.state == Playing, p.clock.Pos() + p.lip
	}
	open := func(to int, more float64) {
		if nx != nil {
			nx.cancel()
		}
		v := l[to]
		v.url = p.streams.Add(r.ID, false, v.st) // the same one while it is there
		p.mu.Lock()
		if gen == p.gen {
			p.shownURL = v.url
		}
		lead := p.lead
		p.mu.Unlock()
		run, at := running()
		if run {
			at += lead + more
		}
		if to != k {
			log.Printf("picture: %dp now (the connection gives %.0f kB/s)", l[to].st.H, p.streams.Speed()/1000)
		}
		if to > k && l[k].url != "" { // the connection is this one's now
			p.streams.Rest(l[k].url)
		}
		k, opened = to, time.Now()
		nx = p.roll(ctx, v, to, math.Max(0, at))
	}
	stock := func() (float64, bool) {
		_, at := running()
		return p.streams.Stock(l[k].url, math.Max(0, at), r.Duration)
	}
	var dry, late, held, shown, last time.Time
	begun, fresh, flow := false, false, 0
	rise, rose := riseLeast, time.Time{} // a better picture is tried after this long; when the last one was
	begin := func() {
		if !begun {
			begun = true
			close(first)
		}
	}
	for ctx.Err() == nil {
		if !p.gate.Open() { // nobody looks
			shut()
			p.hold(gen, false)
			dry, late, held = time.Time{}, time.Time{}, time.Time{}
			flow = 0 // somebody looks again: the picture joins the sound, which does not stop for it
			ch := p.gate.Changed()
			if !p.gate.Open() {
				select {
				case <-ch:
				case <-time.After(300 * time.Millisecond):
				case <-ctx.Done():
				}
			}
			continue
		}
		if cur == nil && nx == nil {
			open(k, 0)
		}
		run, now := running()
		if nx != nil && nx.ready() {
			if !nx.timed {
				nx.timed = true
				p.mu.Lock()
				p.lead = min(3, max(0.15, p.lead*0.5+time.Since(nx.born).Seconds()*0.6))
				p.mu.Unlock()
			}
			if cur == nil || !run || nx.pts() <= now+0.005 || cur.over {
				if cur != nil {
					cur.cancel()
					if cur.k != nx.k {
						p.streams.Drop(l[cur.k].url)
					}
				}
				cur, nx, fresh, wait = nx, nil, true, 500*time.Millisecond
			}
		}
		for _, f := range []*film{cur, nx} { // one that ended
			if f == nil || f.ready() || !f.over {
				continue
			}
			err := p.streams.FailedAt(l[f.k].url)
			if f == cur && nx != nil {
				break
			}
			if f == nx && cur != nil && err == nil && !p.nearEnd(now) {
				shut()
				break
			}
			if (f.n > 0 || p.nearEnd(now)) && (err == nil || p.nearEnd(now)) { // the video's end
				begin()
				return
			}
			if err != nil && strings.HasPrefix(err.Error(), notSent) { // only a new address helps
				p.mu.Lock()
				tired := p.again >= len(retryAfter)
				p.mu.Unlock()
				if !tired {
					p.finish(gen, err)
				}
				begin()
				return // or the sound alone
			}
			shut()
			select {
			case <-time.After(wait):
				wait = min(wait*2, 4*time.Second)
			case <-ctx.Done():
				return
			}
		}

		// the first picture is there, the sound is not: its turn on the connection
		most := int64(0)
		if begun && !run && held.IsZero() {
			most = int64(l[k].need * 4)
		}
		p.streams.most.Store(most)
		// the first picture is there: enough after it too?
		if !begun && !shown.IsZero() {
			if s, all := stock(); all || s >= 2 || time.Since(shown) > 2500*time.Millisecond {
				begin()
			}
		}
		// nothing to show where the sound is
		if !run && cur != nil && cur.ready() && cur.pts() < now-1.2/cur.fps && !fresh { // it catches up while the sound waits
			cur.pop()
			continue
		}
		if run && (cur == nil || cur.pts() < now && !cur.ready() || cur.pts() < now-lateMost) && !shown.IsZero() {
			if dry.IsZero() {
				dry = time.Now()
			}
			if time.Since(dry) > dryFor && held.IsZero() && flow > 30 {
				held, flow = time.Now(), 0
				p.hold(gen, true)
				if nx != nil { // from where the sound stands now
					open(k, 0)
				}
				if _, _, waits := p.streams.Ahead(l[k].url); !waits && nx == nil && cur != nil && cur.ready() && k < len(l)-1 && time.Since(opened) > 4*time.Second {
					p.mu.Lock() // all is there but late: too much for the head unit
					p.most, p.mostT = l[k+1].st.H, time.Now()
					p.mu.Unlock()
					open(k+1, 0)
				}
			}
		} else {
			dry = time.Time{}
		}
		if !held.IsZero() {
			f := cur
			if nx != nil {
				f = nx
			}
			s, all := stock()
			if f != nil && f.ready() && (all || s >= 4) || time.Since(held) > dryMost {
				held = time.Time{}
				p.hold(gen, false)
			}
		}
		// the connection is too slow for this one
		if k < len(l)-1 && time.Since(opened) > 1200*time.Millisecond {
			if s, all := stock(); !all && s < 2 {
				if v := p.streams.Speed(); v > 0 && v < l[k].need*1.1 {
					look = time.Now()
					if !rose.IsZero() && time.Since(rose) < time.Minute { // it was too early
						rise = min(rise*2, 4*time.Minute)
					}
					open(max(k+1, p.choose(l)), 0)
				}
			}
		}
		// a better one, once the connection has long been good enough
		if run && k > 0 && nx == nil && time.Since(look) > rise {
			look = time.Now()
			most := p.limit()
			if s, all := stock(); (all || s > 20) && p.streams.Speed() > l[k-1].need*1.8 && (most == 0 || l[k-1].st.H <= most) {
				if rose = time.Now(); rose.Sub(opened) > 2*time.Minute { // steady for long
					rise = riseLeast
				}
				open(k-1, 2)
			}
		}

		if cur == nil || !cur.ready() {
			t := time.NewTimer(8 * time.Millisecond)
			var a, b chan []byte
			if cur != nil && cur.head == nil && !cur.over {
				a = cur.ch
			}
			if nx != nil && nx.head == nil && !nx.over {
				b = nx.ch
			}
			select {
			case x, ok := <-a:
				cur.head, cur.over = x, !ok
			case x, ok := <-b:
				nx.head, nx.over = x, !ok
			case <-t.C:
			case <-ctx.Done():
			}
			t.Stop()
			continue
		}
		d := cur.pts() - now
		if !(fresh && !run) { // a paused video, or one just moved, shows its picture at once
			if !run || d > 0.002 {
				w := 10 * time.Millisecond
				if run {
					w = min(w, time.Duration(d*float64(time.Second)))
				}
				select {
				case <-time.After(w):
				case <-ctx.Done():
				}
				continue
			}
			if d > -0.1 {
				late = time.Time{}
			} else if late.IsZero() {
				late = time.Now()
			}
			if d < -1.2/cur.fps { // behind the sound: left out, with one now and then so that it moves
				gap := time.Second
				if d > -0.2 {
					gap = time.Duration(2.5 / cur.fps * float64(time.Second))
				}
				if !late.IsZero() && nx == nil && (d < -2 || time.Since(late) > slowFor) {
					late = time.Time{}
					_, _, waits := p.streams.Ahead(l[k].url)
					switch {
					case waits || d < -2: // it was held up: on from where the sound is
						open(k, 0)
					case k < len(l)-1: // too much for the head unit
						p.mu.Lock()
						p.most, p.mostT = l[k+1].st.H, time.Now()
						p.mu.Unlock()
						open(k+1, 0)
					default:
						p.mu.Lock()
						p.slow = true
						p.mu.Unlock()
					}
				}
				if time.Since(last) < gap {
					cur.pop()
					continue
				}
			}
		}
		if !p.gate.Open() || !p.put(gen, cur) {
			continue
		}
		cur.pop()
		last, fresh = time.Now(), false
		flow++
		if shown.IsZero() {
			shown = last
			p.setShowing(gen, true)
		}
	}
}

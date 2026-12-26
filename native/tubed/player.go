package main

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	Idle    = "idle"
	Loading = "loading"
	Playing = "playing"
	Paused  = "paused"
	Failed  = "error"
)

// Clock is the playback position: running time, corrected by the sound (which the ear follows) as it goes.
type Clock struct {
	mu   sync.Mutex
	base float64
	t0   time.Time
	run  bool
}

func (c *Clock) Pos() float64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.run {
		return c.base + time.Since(c.t0).Seconds()
	}
	return c.base
}
func (c *Clock) Set(p float64) { c.mu.Lock(); c.base, c.t0 = p, time.Now(); c.mu.Unlock() }
func (c *Clock) Run(on bool) {
	c.mu.Lock()
	if c.run != on {
		if c.run {
			c.base += time.Since(c.t0).Seconds()
		}
		c.t0, c.run = time.Now(), on
	}
	c.mu.Unlock()
}

// Player plays a queue. Sound and pictures come from two decoders: when the car drives off, the one with the
// pictures is stopped and the sound plays on.
type Player struct {
	cfg     *Config
	res     *Resolver
	streams *Streams
	gate    *Gate
	frames  *Frames
	sink    *Sink
	car     *Car
	title   func(ctx context.Context, id string) (Item, error) // names of videos the phone queued

	mu       sync.Mutex
	queue    []Item
	idx      int
	state    string
	err      string
	height   int
	volume   int
	muted    bool
	want     bool // play (not paused)
	clock    *Clock
	cur      *Resolved
	curAt    time.Time
	cancel   context.CancelFunc
	gen      int
	showing  bool // pictures reach the file
	slow     bool
	listID   string
	ctt      string
	watchers []func(kind string)

	related func(ctx context.Context, it Item) ([]Item, error) // what autoplay goes on with
	auto    bool
	up      []Item  // autoplay's next ones, not in the queue yet
	upFor   string  // the video they were asked for
	ended   int     // gen when the queue's last video ended and nothing was there to go on with
	fails   int     // videos in a row that did not play
	again   int     // tries of the current video after a refusal
	from    float64 // where the current try began
	next    ahead   // see prepare
	readyIn time.Duration
	byCar   bool // the car's own player has the sound
}

func NewPlayer(cfg *Config, res *Resolver, st *Streams, g *Gate, fr *Frames, sink *Sink) *Player {
	p := &Player{cfg: cfg, res: res, streams: st, gate: g, frames: fr, sink: sink, car: NewCar(nil, nil, ""), readyIn: 6 * time.Second, state: Idle, height: 720, volume: 100, clock: &Clock{}, idx: -1, auto: true, related: res.Related}
	st.refresh = func(ctx context.Context, id string) (*Resolved, error) {
		p.mu.Lock()
		h := p.height
		p.mu.Unlock()
		return res.Resolve(ctx, id, h, 0)
	}
	return p
}

func (p *Player) Watch(f func(kind string)) { p.watchers = append(p.watchers, f) }
func (p *Player) emit(kind string) {
	for _, f := range p.watchers {
		f(kind)
	}
}

type Snapshot struct {
	State    string  `json:"state"`
	Error    string  `json:"error,omitempty"`
	Item     *Item   `json:"item"`
	Index    int     `json:"index"`
	Count    int     `json:"count"`
	Pos      float64 `json:"pos"`
	Duration float64 `json:"duration"`
	Volume   int     `json:"volume"`
	Muted    bool    `json:"muted"`
	Picture  bool    `json:"picture"` // pictures are being shown now
	Parked   bool    `json:"parked"`
	Slow     bool    `json:"slow,omitempty"`
	Car      bool    `json:"car,omitempty"` // the car's player has the sound: its volume knob counts
	More     bool    `json:"more"`          // there is a next one: in the queue, or autoplay's
	W        int     `json:"w"`
	H        int     `json:"h"`
	listID   string
	ctt      string
}

func (p *Player) Snapshot() Snapshot {
	p.mu.Lock()
	defer p.mu.Unlock()
	s := Snapshot{State: p.state, Error: p.err, Index: p.idx, Count: len(p.queue), Volume: p.volume, Muted: p.muted,
		Picture: p.showing, Parked: p.gate.Parked(), Slow: p.slow, Car: p.byCar, More: p.moreLocked(), listID: p.listID, ctt: p.ctt}
	if p.idx >= 0 && p.idx < len(p.queue) {
		it := p.queue[p.idx]
		s.Item, s.Duration, s.Pos = &it, it.Duration, p.clock.Pos()
		if s.Duration > 0 && s.Pos > s.Duration {
			s.Pos = s.Duration
		}
		if p.cur != nil && p.cur.Video != nil {
			s.W, s.H = p.cur.Video.W, p.cur.Video.H
		}
	}
	return s
}
func (p *Player) Queue() []Item {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]Item{}, p.queue...)
}

/* ---------------- the queue ---------------- */

func (p *Player) SetQueue(items []Item, idx int, at float64, listID, ctt string) {
	if len(items) == 0 {
		p.Stop()
		return
	}
	p.mu.Lock()
	known := map[string]Item{}
	for _, it := range p.queue {
		known[it.ID] = it
	}
	for i := range items {
		if k, ok := known[items[i].ID]; ok && items[i].Title == "" {
			items[i] = k
		}
	}
	p.queue, p.idx, p.listID, p.ctt = items, min(max(idx, 0), len(items)-1), listID, ctt
	p.want, p.up, p.upFor, p.fails = true, nil, "", 0
	p.startLocked(at)
	p.mu.Unlock()
	p.emit("queue")
	p.emit("state")
	p.nameQueue()
}

// UpdateQueue takes the phone's new list and plays on when the current video is still in it.
func (p *Player) UpdateQueue(items []Item, listID string) {
	p.mu.Lock()
	if len(items) == 0 {
		p.mu.Unlock()
		p.Stop()
		return
	}
	known, cur := map[string]Item{}, ""
	for _, it := range p.queue {
		known[it.ID] = it
	}
	if p.idx >= 0 && p.idx < len(p.queue) {
		cur = p.queue[p.idx].ID
	}
	at := -1
	for i := range items {
		if k, ok := known[items[i].ID]; ok {
			items[i] = k
			items[i].auto = false
		}
		if items[i].ID == cur && (at < 0 || i == p.idx) {
			at = i
		}
	}
	if at < 0 && p.idx >= 0 && p.idx < len(p.queue) && p.queue[p.idx].auto {
		// autoplay's video is not on the phone's list: it plays to its end, then what the phone added
		at = 0
		for _, it := range p.queue[:p.idx] {
			if !it.auto {
				at++
			}
		}
		at = min(at, len(items))
		items = append(items[:at:at], append([]Item{p.queue[p.idx]}, items[at:]...)...)
	}
	p.queue, p.listID = items, listID
	if at >= 0 {
		p.idx = at
	} else {
		p.idx = min(max(p.idx, 0), len(items)-1)
		if p.state != Idle {
			p.startLocked(0)
		}
	}
	p.mu.Unlock()
	p.emit("queue")
	p.emit("state")
	p.nameQueue()
}

func (p *Player) Open(it Item) {
	p.mu.Lock()
	at := p.idx + 1
	q := append([]Item{}, p.queue[:min(at, len(p.queue))]...)
	q = append(q, it)
	if at < len(p.queue) {
		q = append(q, p.queue[at:]...)
	}
	p.queue, p.idx, p.want = q, min(at, len(q)-1), true
	p.listID, p.ctt, p.up, p.upFor, p.fails = "", "", nil, "", 0
	p.startLocked(0)
	p.mu.Unlock()
	p.emit("queue")
	p.emit("state")
	p.nameQueue()
}
func (p *Player) Add(it Item) {
	p.mu.Lock()
	idle := p.idx < 0
	p.queue = append(p.queue, it)
	p.mu.Unlock()
	p.emit("queue")
	p.emit("state")
	if idle {
		p.Jump(0)
	}
	p.nameQueue()
}

// Jump is someone's choice: the failures before it do not count.
func (p *Player) Jump(i int) { p.mu.Lock(); p.fails = 0; p.mu.Unlock(); p.jump(i) }
func (p *Player) jump(i int) {
	p.mu.Lock()
	ok := i >= 0 && i < len(p.queue)
	if ok {
		p.idx, p.want = i, true
		p.startLocked(0)
	}
	p.mu.Unlock()
	if ok {
		p.emit("state")
	}
}
func (p *Player) Remove(i int) {
	p.mu.Lock()
	if i < 0 || i >= len(p.queue) {
		p.mu.Unlock()
		return
	}
	cur := i == p.idx
	p.queue = append(append([]Item{}, p.queue[:i]...), p.queue[i+1:]...)
	if len(p.queue) == 0 {
		p.mu.Unlock()
		p.Stop()
		return
	}
	if i < p.idx {
		p.idx--
	} else if cur {
		p.idx = min(p.idx, len(p.queue)-1)
		p.startLocked(0)
	}
	p.mu.Unlock()
	p.emit("queue")
	p.emit("state")
}
func (p *Player) Stop() {
	p.mu.Lock()
	p.stopLocked()
	p.queue, p.idx, p.state, p.err, p.want, p.cur, p.listID, p.ctt = nil, -1, Idle, "", false, nil, "", ""
	p.up, p.upFor = nil, ""
	p.clock.Set(0)
	p.mu.Unlock()
	p.sink.Close()
	p.car.Release()
	p.emit("queue")
	p.emit("state")
}
func (p *Player) Next() bool { p.mu.Lock(); p.fails = 0; p.mu.Unlock(); return p.step(1) }

// Prev: within the first seconds the video before, else this one again from its start.
func (p *Player) Prev() bool {
	if p.clock.Pos() > 5 || p.Snapshot().Index <= 0 {
		p.Seek(0)
		return true
	}
	p.mu.Lock()
	p.fails = 0
	p.mu.Unlock()
	return p.step(-1)
}
func (p *Player) step(d int) bool {
	p.mu.Lock()
	i := p.idx + d
	added := d > 0 && i == len(p.queue) && p.moreLocked()
	if added {
		p.queue, p.up = append(p.queue, p.up[0]), p.up[1:]
	}
	ok := p.idx >= 0 && i >= 0 && i < len(p.queue)
	p.mu.Unlock()
	if added {
		p.emit("queue")
	}
	if ok {
		p.jump(i)
	}
	return ok
}

/* ---------------- autoplay ---------------- */

func (p *Player) SetAuto(on bool) {
	p.mu.Lock()
	p.auto = on
	playing := p.state == Playing
	p.mu.Unlock()
	if playing {
		p.lookAhead()
	}
	p.emit("state")
}

// moreLocked: is there a next video? Drops those of autoplay's that were in the queue already.
func (p *Player) moreLocked() bool {
	if p.idx < 0 {
		return false
	}
	if p.idx < len(p.queue)-1 {
		return true
	}
	if !p.auto {
		return false
	}
	for len(p.up) > 0 {
		had := p.up[0].Live
		for _, it := range p.queue {
			had = had || it.ID == p.up[0].ID
		}
		if !had {
			return true
		}
		p.up = p.up[1:]
	}
	return false
}

// lookAhead asks YouTube what fits after the queue's last video while it plays, so that the next one starts at once.
func (p *Player) lookAhead() {
	p.mu.Lock()
	if !p.auto || p.related == nil || p.idx < 0 || p.idx < len(p.queue)-1 || p.moreLocked() || p.upFor == p.queue[p.idx].ID {
		p.mu.Unlock()
		return
	}
	it := p.queue[p.idx]
	p.upFor = it.ID
	p.mu.Unlock()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer cancel()
		items, err := p.related(ctx, it)
		p.mu.Lock()
		if p.upFor != it.ID { // something else was chosen since
			p.mu.Unlock()
			return
		}
		if err != nil {
			log.Printf("autoplay: %v", err)
			p.upFor = "" // asked again when the video ends
		}
		for i := range items {
			items[i].auto = true
		}
		p.up = items
		late := p.ended == p.gen && p.moreLocked()
		p.mu.Unlock()
		if late {
			p.step(1)
		} else {
			p.emit("state")
		}
	}()
}

/* ---------------- controls ---------------- */

func (p *Player) Play(on bool) {
	p.mu.Lock()
	if p.idx >= 0 {
		p.want = on
		switch {
		case p.state == Failed && on:
			p.startLocked(p.clock.Pos())
		case p.state == Playing && !on:
			p.state = Paused
			p.clock.Run(false)
		case p.state == Paused && on:
			if d := p.queue[p.idx].Duration; p.cancel == nil {
				at := p.clock.Pos()
				if d > 0 && at >= d-1 { // played to its end
					at = 0
				}
				p.startLocked(at)
			} else if p.byCar { // it says when it plays
				p.state = Loading
			} else {
				p.state = Playing
				p.clock.Run(true)
			}
		}
	}
	p.mu.Unlock()
	p.emit("state")
}
func (p *Player) Toggle() {
	p.mu.Lock()
	on := !p.want || p.state == Failed // failed: play tries again
	p.mu.Unlock()
	p.Play(on)
}
func (p *Player) Seek(t float64) {
	p.mu.Lock()
	if p.idx >= 0 && !math.IsNaN(t) {
		t = math.Max(0, t)
		if d := p.queue[p.idx].Duration; d > 0 {
			t = math.Min(t, math.Max(0, d-1))
		}
		p.startLocked(t)
	}
	p.mu.Unlock()
	p.emit("state")
}
func (p *Player) SetVolume(v int, muted bool) {
	p.mu.Lock()
	p.volume, p.muted = min(max(v, 0), 100), muted
	p.mu.Unlock()
	p.emit("volume")
	p.emit("state")
}
func (p *Player) SetHeight(h int) {
	if h != 360 && h != 480 && h != 720 && h != 1080 {
		return
	}
	p.mu.Lock()
	if h != p.height {
		p.height, p.cur, p.slow = h, nil, false
		if p.idx >= 0 && p.cancel != nil {
			p.startLocked(p.clock.Pos())
		}
	}
	p.mu.Unlock()
}

/* ---------------- playing ---------------- */

// retryAfter: when YouTube asks for a sign-in, the same video again after this, then no more by itself.
var retryAfter = []time.Duration{4 * time.Second, 12 * time.Second}

// awayAfter: the same without internet, about four minutes in all: a tunnel, a valley, a petrol station.
var awayAfter = []time.Duration{4 * time.Second, 8 * time.Second, 15 * time.Second, 30 * time.Second, 60 * time.Second, 120 * time.Second}

func (p *Player) stopLocked() {
	if p.cancel != nil {
		p.cancel()
		p.cancel = nil
	}
	p.gen++
	p.streams.Clear()
	p.clock.Run(false)
	p.showing, p.byCar = false, false
}

func (p *Player) startLocked(at float64) { p.again = 0; p.retryLocked(at) }

// dropped: the connection went away in the middle of a video. It goes on there, not with the next video.
type dropped struct{ error }

// retryLocked is startLocked for the same video once more: another way of asking first (py/resolver.py, CLIENTS).
func (p *Player) retryLocked(at float64) {
	p.stopLocked()
	ctx, cancel := context.WithCancel(context.Background())
	p.cancel, p.state, p.err = cancel, Loading, ""
	it := p.queue[p.idx]
	if p.cur != nil && (p.cur.ID != it.ID || time.Since(p.curAt) > 3*time.Hour) {
		p.cur = nil
	}
	if p.cur == nil {
		p.slow = false
		if p.again == 0 {
			p.cur = p.readyLocked(it.ID)
			p.next.r = nil // once: should it not play, it is asked for anew
			p.curAt = time.Now()
		}
	}
	p.from = at
	p.clock.Set(at)
	if p.want {
		p.car.Take() // while the video is looked up
	}
	go p.run(ctx, p.gen, it, at, p.cur, p.height, p.again)
}

// finish ends session gen: err shows, or the next video starts.
func (p *Player) finish(gen int, err error) {
	p.mu.Lock()
	if gen != p.gen {
		p.mu.Unlock()
		return
	}
	if err != nil {
		p.fails++
	}
	no := err != nil && strings.HasPrefix(err.Error(), refused)
	unsent := err != nil && strings.HasPrefix(err.Error(), notSent)
	var drop dropped
	if p.clock.Pos() > p.from+60 { // it went well for a while: new tries
		p.again = 0
	}
	if err != nil {
		p.cur = nil // its addresses may be why: asked for anew
	}
	away := err != nil && strings.HasPrefix(err.Error(), unreachable) || errors.As(err, &drop)
	if no || away { // the next ones would be refused too, and YouTube counts; without internet nothing plays
		p.fails = max(p.fails, 3)
	}
	if no || unsent || away {
		waits := retryAfter
		if away {
			waits = awayAfter
		}
		if p.again < len(waits) { // it often answers a little later
			wait := waits[p.again]
			if unsent { // a new address is all it needs
				wait /= 8
			}
			p.again++
			at := p.clock.Pos()
			p.stopLocked()
			gen = p.gen
			p.state = Failed
			p.err, _, _ = strings.Cut(err.Error(), ". ")
			p.err += ". Trying again"
			log.Printf("player: %s: %v: again in %v", p.queue[p.idx].ID, err, wait)
			p.mu.Unlock()
			p.emit("state")
			time.AfterFunc(wait, func() {
				p.mu.Lock()
				if gen == p.gen && p.state == Failed && p.idx >= 0 {
					p.retryLocked(at)
				}
				p.mu.Unlock()
				p.emit("state")
			})
			return
		}
	}
	stay := err != nil && p.fails >= 3
	last := p.idx >= len(p.queue)-1 && (!p.moreLocked() || p.fails >= 3) // autoplay does not go on for ever where nothing plays
	p.stopLocked()
	if err != nil {
		p.state, p.err = Failed, err.Error()
		log.Printf("player: %s: %v", p.queue[p.idx].ID, err)
		gen = p.gen
	} else if last {
		p.state, p.want, p.ended = Paused, false, p.gen
	}
	p.mu.Unlock()
	if err == nil && last {
		p.lookAhead()
	}
	if err == nil && !last {
		p.step(1)
		return
	}
	if last || stay {
		p.sink.Close()
		p.car.Release()
	}
	p.emit("state")
	if err != nil && !last && !stay { // skip what does not play, slowly enough to read why
		time.AfterFunc(6*time.Second, func() {
			p.mu.Lock()
			go_ := gen == p.gen && p.state == Failed
			p.mu.Unlock()
			if go_ {
				p.step(1)
			}
		})
	}
}

func (p *Player) run(ctx context.Context, gen int, it Item, at float64, r *Resolved, height, try int) {
	if r == nil {
		var err error
		if r, err = p.res.Resolve(ctx, it.ID, height, try); err != nil {
			if ctx.Err() == nil {
				p.finish(gen, err)
			}
			return
		}
	}
	p.mu.Lock()
	if gen != p.gen {
		p.mu.Unlock()
		return
	}
	p.cur, p.curAt = r, time.Now()
	q := &p.queue[p.idx]
	q.Title, q.Channel, q.Duration = r.Title, r.Channel, r.Duration
	var au, vu string
	if r.Audio != nil {
		au = p.streams.Add(it.ID, true, r.Audio)
	}
	if r.Video != nil {
		vu = p.streams.Add(it.ID, false, r.Video)
	}
	p.mu.Unlock()
	p.emit("queue")

	first := make(chan struct{}) // the first picture is there
	if vu != "" {
		go p.video(ctx, gen, vu, r.Video, first)
	}
	shown := func() {
		if vu != "" && p.gate.Open() {
			select {
			case <-first:
			case <-time.After(5 * time.Second):
			case <-ctx.Done():
			}
		}
	}
	begin := func() {
		shown()
		p.mu.Lock()
		if gen == p.gen {
			p.clock.Set(at)
			if p.want {
				p.state = Playing
				p.clock.Run(true)
			} else {
				p.state = Paused
			}
		}
		p.mu.Unlock()
		p.began(ctx, gen)
	}
	err := errNotCar
	if au != "" && p.car.Ways() != nil {
		var begun bool
		if begun, err = p.carSound(ctx, gen, r, au, at, shown); err == errNotCar && begun {
			at = p.clock.Pos()
		}
	}
	if err != errNotCar {
	} else if au != "" {
		err = p.audio(ctx, gen, au, at, begin)
	} else {
		err = nil
		begin()
		for ctx.Err() == nil && (r.Duration <= 0 || p.clock.Pos() < r.Duration) {
			time.Sleep(200 * time.Millisecond)
		}
	}
	if ctx.Err() == nil {
		p.finish(gen, err)
	}
}

// ahead gets the next video ready while this one plays: its addresses and the start of its sound.
type ahead struct {
	id     string
	height int
	r      *Resolved
	at     time.Time
}

// readyLocked is what ahead has of this video.
func (p *Player) readyLocked(id string) *Resolved {
	if a := p.next; a.r != nil && a.id == id && a.height == p.height && time.Since(a.at) < 2*time.Hour {
		return a.r
	}
	return nil
}

func (p *Player) prepare(ctx context.Context, gen int) {
	for first := true; ; first = false {
		wait := 3 * time.Second
		if first {
			wait = p.readyIn
		}
		select {
		case <-time.After(wait):
		case <-ctx.Done():
			return
		}
		p.mu.Lock()
		if gen != p.gen {
			p.mu.Unlock()
			return
		}
		var id string
		if p.state == Playing && p.idx+1 < len(p.queue) {
			id = p.queue[p.idx+1].ID
		} else if p.state == Playing && p.moreLocked() {
			id = p.up[0].ID
		}
		h := p.height
		if id == "" || p.next.id == id && p.next.height == h && time.Since(p.next.at) < 2*time.Hour {
			p.mu.Unlock()
			continue
		}
		p.next = ahead{id: id, height: h, at: time.Now()} // one try: what does not work is asked again when its turn comes
		p.mu.Unlock()
		r, err := p.res.Resolve(ctx, id, h, 0)
		if err != nil {
			continue
		}
		if r.Audio != nil && p.car.Ways() != nil {
			r.tape = NewTape()
			u := p.streams.Add(id, true, r.Audio)
			r.tape.Load(ctx, u, 0, 90)
			p.streams.Drop(u)
		}
		p.mu.Lock()
		if p.next.id == id {
			p.next.r = r
		}
		p.mu.Unlock()
	}
}

// began: the video plays, or could.
func (p *Player) began(ctx context.Context, gen int) {
	p.mu.Lock()
	if gen == p.gen {
		p.fails = 0
	}
	p.mu.Unlock()
	p.emit("state")
	p.lookAhead()
	go p.prepare(ctx, gen)
}

// SetSound takes the Sound output setting; what plays goes on through the new one at once.
func (p *Player) SetSound(want string) {
	ch := p.car.Set(want)
	p.sink.Set(want)
	p.mu.Lock()
	if ch && p.idx >= 0 && p.cancel != nil && (p.state == Playing || p.state == Loading) {
		p.startLocked(p.clock.Pos())
	}
	p.mu.Unlock()
	if ch {
		if p.car.Ways() == nil {
			p.car.Release()
		}
		p.emit("state")
	}
}

func (p *Player) ffmpeg(ctx context.Context, args ...string) (*exec.Cmd, io.ReadCloser, error) {
	a := append([]string{"-nostdin", "-hide_banner", "-loglevel", "error"}, args...)
	c := exec.CommandContext(ctx, filepath.Join(p.cfg.Dir, "kk-ffmpeg"), a...)
	c.Env = []string{"PATH=/usr/bin:/bin"}
	c.Stderr = logWriter("decoder: ")
	out, err := c.StdoutPipe()
	if err == nil {
		err = c.Start()
	}
	return c, out, err
}

func secs(t float64) string { return fmt.Sprintf("%.3f", t) }

const (
	pcmRate = 48000
	pcmStep = pcmRate / 50 // 20 ms
	pcmLead = 0.12
)

// nearEnd: t is where the current video is over, as far as anyone would notice.
func (p *Player) nearEnd(t float64) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.idx >= 0 && p.queue[p.idx].Duration > 0 && t > p.queue[p.idx].Duration-3
}

func (p *Player) audio(ctx context.Context, gen int, url string, at float64, begin func()) error {
	c, out, err := p.ffmpeg(ctx, "-ss", secs(at), "-i", url, "-vn", "-sn", "-f", "s16le", "-ar", "48000", "-ac", "2", "pipe:1")
	if err != nil {
		return err
	}
	defer func() { out.Close(); c.Wait() }()
	in := bufio.NewReaderSize(out, 1<<16)
	buf := make([]byte, pcmStep*4)
	gain := 1.0
	started, waiting := false, false
	var n int64
	for {
		// a gap in the stream: show it, and let the pictures wait too
		t := time.AfterFunc(700*time.Millisecond, func() {
			p.mu.Lock()
			if started && gen == p.gen && p.state == Playing {
				waiting = true
				p.state = Loading
				p.clock.Run(false)
			}
			p.mu.Unlock()
			p.emit("state")
		})
		k, rerr := io.ReadFull(in, buf)
		t.Stop()
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if k == 0 {
			if n == 0 {
				if err := p.streams.Failed(); err != nil {
					if strings.HasPrefix(err.Error(), notSent) {
						return err
					}
					return dropped{errors.New(plain(err))}
				}
				return fmt.Errorf("this video's sound could not be read")
			}
			if err := p.streams.FailedAt(url); err != nil && !p.nearEnd(at+float64(n)/50) {
				return dropped{errors.New(plain(err))}
			}
			for ctx.Err() == nil && p.clock.Pos() < at+float64(n)/50 { // what is still in the output
				time.Sleep(20 * time.Millisecond)
			}
			return nil
		}
		clear(buf[k:])
		pts := at + float64(n)/50
		n++
		if !started {
			begin()
			p.mu.Lock()
			started = true
			p.mu.Unlock()
		}
		p.mu.Lock()
		if waiting {
			waiting = false
			if gen == p.gen && p.state == Loading {
				p.clock.Set(pts)
				if p.want {
					p.state = Playing
					p.clock.Run(true)
				} else {
					p.state = Paused
				}
			}
			go p.emit("state")
		}
		want := float64(p.volume) / 100
		if p.muted {
			want = 0
		}
		p.mu.Unlock()
		for p.clock.Pos()+pcmLead < pts {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			time.Sleep(5 * time.Millisecond)
		}
		p.mu.Lock()
		if gen != p.gen { // a seek or another video since: the clock is theirs
			p.mu.Unlock()
			return context.Canceled
		}
		if p.clock.Pos() > pts+0.15 { // the output takes longer than real time: it leads
			p.clock.Set(pts)
		}
		p.mu.Unlock()
		want *= want // closer to how loud it sounds
		for i := 0; i+1 < len(buf); i += 2 {
			gain += (want - gain) / 400
			v := int16(binary.LittleEndian.Uint16(buf[i:]))
			binary.LittleEndian.PutUint16(buf[i:], uint16(int16(float64(v)*gain)))
		}
		p.sink.Write(buf)
		if rerr != nil && rerr != io.ErrUnexpectedEOF && rerr != io.EOF {
			return rerr
		}
	}
}

// fit: the picture's size on the page, never larger than it comes, both even.
func fit(w, h, maxH int) (int, int) {
	if w <= 0 || h <= 0 {
		w, h = 1280, 720
	}
	k := math.Min(1, math.Min(float64(maxH*16/9)/float64(w), float64(maxH)/float64(h)))
	even := func(v float64) int { return max(16, int(math.Round(v/2))*2) }
	return even(float64(w) * k), even(float64(h) * k)
}

func (p *Player) setShowing(gen int, on bool) {
	p.mu.Lock()
	ch := gen == p.gen && p.showing != on
	if ch {
		p.showing = on
	}
	p.mu.Unlock()
	if ch {
		p.emit("state")
	}
}

// video decodes pictures while the gate is open, and only then. ctx ends it.
func (p *Player) video(ctx context.Context, gen int, url string, s *Stream, first chan struct{}) {
	w, h := fit(s.W, s.H, 1080)
	if frameBytes(w, h) > p.frames.max {
		w, h = fit(s.W, s.H, 720)
	}
	fps := s.FPS
	if fps < 5 || fps > 30 {
		fps = 30
	}
	begun := false
	wait := 500 * time.Millisecond
	defer p.frames.Blank()
	for ctx.Err() == nil {
		if !p.gate.Open() {
			p.frames.Blank()
			p.setShowing(gen, false)
			ch := p.gate.Changed()
			if !p.gate.Open() {
				select {
				case <-ch:
				case <-ctx.Done():
				}
			}
			continue
		}
		from := p.clock.Pos()
		if p.Snapshot().State == Playing {
			from += 0.6 // about what the start takes
		}
		ended := p.pictures(ctx, gen, url, w, h, fps, from, func() {
			wait = 500 * time.Millisecond
			if !begun {
				begun = true
				close(first)
			}
		})
		if ctx.Err() != nil || !p.gate.Open() {
			continue
		}
		err := p.streams.FailedAt(url)
		if ended && (err == nil || p.nearEnd(p.clock.Pos())) {
			return
		}
		if err != nil && strings.HasPrefix(err.Error(), notSent) { // only a new address helps
			p.mu.Lock()
			tired := p.again >= len(retryAfter)
			p.mu.Unlock()
			if !tired {
				p.finish(gen, err)
			}
			return // or the sound alone
		}
		p.frames.Blank()
		p.setShowing(gen, false)
		select { // the connection is away, or the decoder does not start
		case <-time.After(wait):
			wait = min(wait*2, 8*time.Second)
		case <-ctx.Done():
		}
	}
}

// pictures runs one decoder from `from` on; true when the video has ended.
func (p *Player) pictures(ctx context.Context, gen int, url string, w, h int, fps, from float64, shown func()) bool {
	dctx, cancel := context.WithCancel(ctx)
	defer cancel()
	c, out, err := p.ffmpeg(dctx, "-threads", "3", "-ss", secs(from), "-i", url, "-an", "-sn",
		"-vf", fmt.Sprintf("fps=%.3f,scale=%d:%d:flags=fast_bilinear,format=yuv420p", fps, w, h), "-f", "rawvideo", "pipe:1")
	if err != nil {
		log.Printf("decoder: %v", err)
		time.Sleep(2 * time.Second)
		return false
	}
	defer func() { cancel(); out.Close(); c.Wait() }()
	// the gate closing ends the decoder at once, also while it waits for data
	go func() {
		for {
			ch := p.gate.Changed()
			if !p.gate.Open() {
				cancel()
				return
			}
			select {
			case <-ch:
			case <-time.After(200 * time.Millisecond): // the app's word ran out
			case <-dctx.Done():
				return
			}
		}
	}()
	buf := make([]byte, frameBytes(w, h))
	last, late := time.Time{}, 0
	for n := 0; ; n++ {
		if _, err := io.ReadFull(out, buf); err != nil {
			return dctx.Err() == nil && n > 0
		}
		pts := from + float64(n)/fps
		// the first picture shows at once: a paused video, or one just moved, has its picture
		for n > 0 && p.clock.Pos() < pts {
			d := pts - p.clock.Pos()
			if d > 0.02 {
				d = 0.02
			}
			select {
			case <-time.After(time.Duration(d * float64(time.Second))):
			case <-dctx.Done():
				return false
			}
		}
		behind := p.clock.Pos() - pts
		if n > 0 && behind > 1.5/fps && time.Since(last) < 250*time.Millisecond {
			if late++; late > int(fps)*8 {
				p.mu.Lock()
				p.slow = true
				p.mu.Unlock()
			}
			continue
		}
		if behind < 0.1 {
			late = 0
		}
		if dctx.Err() != nil || !p.gate.Open() {
			return false
		}
		p.frames.Put(buf, w, h)
		if !p.gate.Open() { // closed while it was written
			p.frames.Blank()
			return false
		}
		last = time.Now()
		if n == 0 {
			shown()
			p.setShowing(gen, true)
		}
	}
}

// nameQueue fills in titles of videos known by their id only (the phone sends ids).
func (p *Player) nameQueue() {
	if p.title == nil {
		return
	}
	p.mu.Lock()
	var ids []string
	for i := max(p.idx, 0); i < len(p.queue) && len(ids) < 12; i++ {
		if p.queue[i].Title == "" {
			ids = append(ids, p.queue[i].ID)
		}
	}
	p.mu.Unlock()
	if len(ids) == 0 {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
		defer cancel()
		any := false
		for _, id := range ids {
			it, err := p.title(ctx, id)
			if err != nil {
				continue
			}
			p.mu.Lock()
			for i := range p.queue {
				if p.queue[i].ID == id && p.queue[i].Title == "" {
					p.queue[i].Title, p.queue[i].Channel = it.Title, it.Channel
					any = true
				}
			}
			p.mu.Unlock()
		}
		if any {
			p.emit("queue")
			p.emit("state")
		}
	}()
}

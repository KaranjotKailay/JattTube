package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Car is our end of the root part's pipes (rootside.go): the car's own media player and the firewall.
type Car struct {
	mu    sync.Mutex
	in    io.Writer
	n     int
	ch    chan carEvent // the newest play's
	way   string        // what played last
	want  string        // the Sound output setting
	fails int           // rounds without sound since the last time it came
	knob  func(percent int, muted bool)
	quiet string // why there is no sound now; "" while there is, or none was asked for
	never bool   // this car has none
	story []string
	dir   string
}

type carEvent struct {
	Ev    string  `json:"ev"`
	N     int     `json:"n"`
	Way   string  `json:"way"`
	Ms    float64 `json:"ms"`
	Error string  `json:"error"`
	State string  `json:"state"`
	V     float64 `json:"v"`
	Max   float64 `json:"max"`
	Muted bool    `json:"muted"`
	Text  string  `json:"text"`
	at    time.Time
}

// car is the one two real cars were heard through (a G87 M2, a G80 M3); on the M2, car2 played without any sound: the last.
var carWayNames = []string{"car", "car3", "car2"}

func NewCar(in io.Writer, out io.Reader, dir string) *Car {
	c := &Car{in: in, want: "auto", dir: dir}
	if in == nil {
		c.never = true
		return c
	}
	go func() {
		sc := bufio.NewScanner(out)
		for sc.Scan() {
			var e carEvent
			if json.Unmarshal(sc.Bytes(), &e) == nil {
				c.got(e)
			}
		}
		c.mu.Lock()
		c.never = true
		c.mu.Unlock()
		c.got(carEvent{Ev: "exit"})
	}()
	return c
}

func (c *Car) got(e carEvent) {
	e.at = time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	switch e.Ev {
	case "log":
		c.tellLocked(e.Text)
		return
	case "volume":
		if c.knob != nil && e.Max > 0 {
			go c.knob(int(math.Round(math.Min(1, e.V/e.Max)*100)), e.Muted)
		}
		return
	case "playing":
		c.way, c.fails, c.quiet = e.Way, 0, ""
		c.tellLocked("plays through " + e.Way)
	case "failed", "lost":
		c.tellLocked(e.Ev + " " + e.Error + e.State)
	case "exit":
		e.N = c.n
		if e.Error == "" {
			e.Error = "the car's player ended"
		}
		c.tellLocked(e.Error)
	}
	if c.ch != nil && e.N == c.n {
		select {
		case c.ch <- e:
		default:
		}
	}
}
func (c *Car) tellLocked(t string) {
	log.Printf("car sound: %s", t)
	c.story = append(c.story, time.Now().Format("15:04:05 ")+t)
	if len(c.story) > 40 {
		c.story = c.story[1:]
	}
}

func (c *Car) sendLocked(v any) {
	b, _ := json.Marshal(v)
	if c.in != nil {
		c.in.Write(append(b, '\n'))
	}
}

// Set takes the Sound output setting; true when it changed. Another try at what did not work.
func (c *Car) Set(want string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.want == want {
		return false
	}
	c.want, c.fails, c.quiet = want, 0, ""
	return true
}

// waysLocked: the ways to try, in order; none when the setting is another output or the car has none.
func (c *Car) waysLocked() []string {
	first := c.want
	if first == "auto" {
		first = c.way
	} else if !strings.HasPrefix(first, "car") {
		return nil
	}
	if c.never {
		return nil
	}
	if c.want == "auto" && c.way == "" && c.fails < 2 {
		return carWayNames[:1]
	}
	l := []string{}
	for _, w := range carWayNames {
		if w == first {
			l = append([]string{w}, l...)
		} else {
			l = append(l, w)
		}
	}
	return l
}
func (c *Car) Ways() []string { c.mu.Lock(); defer c.mu.Unlock(); return c.waysLocked() }

// Failed: a round without sound. How long until the next one; false when there is nothing to try again.
func (c *Car) Failed(why string) (time.Duration, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.fails++
	if c.fails > 1 {
		c.way = ""
	}
	c.quiet = why
	if c.never = c.never || strings.Contains(why, "shows no player"); c.never {
		return 0, false
	}
	switch {
	case c.fails < 2:
		return 2200 * time.Millisecond, true // rootside.go starts the helper again no sooner
	case c.fails < 4:
		return 5 * time.Second, true
	case c.fails < 10:
		return 15 * time.Second, true
	}
	return time.Minute, true
}

// Quiet is why the video has no sound now.
func (c *Car) Quiet() string   { c.mu.Lock(); defer c.mu.Unlock(); return c.quiet }
func (c *Car) hush(why string) { c.mu.Lock(); c.quiet = why; c.mu.Unlock() }

func (c *Car) Warm() {
	c.mu.Lock()
	if c.waysLocked() != nil {
		c.sendLocked(map[string]any{"op": "warm"})
	}
	c.mu.Unlock()
}
func (c *Car) Take() {
	c.mu.Lock()
	if w := c.waysLocked(); w != nil {
		c.sendLocked(map[string]any{"op": "take", "ways": w, "pick": c.want != "auto"})
	}
	c.mu.Unlock()
}
func (c *Car) Play(file string, length float64) (int, <-chan carEvent) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.n++
	c.ch = make(chan carEvent, 256)
	c.sendLocked(map[string]any{"op": "play", "n": c.n, "file": file, "ms": int(length * 1000), "ways": c.waysLocked(), "pick": c.want != "auto"})
	return c.n, c.ch
}

// Pause: silent; the car's sound stays ours. n: only when that play is still the newest (0: whichever is).
func (c *Car) Pause(n int) {
	c.mu.Lock()
	if c.n > 0 && (n == 0 || n == c.n) {
		c.sendLocked(map[string]any{"op": "pause"})
	}
	c.mu.Unlock()
}
func (c *Car) Release() {
	c.mu.Lock()
	if !c.never {
		c.sendLocked(map[string]any{"op": "release"})
	}
	c.mu.Unlock()
}
func (c *Car) Doors(l []Door) {
	c.mu.Lock()
	if l == nil {
		l = []Door{}
	}
	c.sendLocked(map[string]any{"op": "doors", "doors": l})
	c.mu.Unlock()
}
func (c *Car) Report() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := "The car's own player: "
	switch {
	case c.never:
		s += "not there"
	case c.way != "":
		s += "played through " + c.way
	default:
		s += "has not played yet"
	}
	for i := len(c.story) - 1; i >= 0; i-- { // the newest first: the page is short
		s += "\n" + c.story[i]
	}
	return s
}

/* ---------------- a video's sound through it ---------------- */

var errNotCar = errors.New("not through the car's player")

const (
	windowMax = 45 * 60         // seconds in one file at most
	mute      = 5 * time.Second // the picture waits for the sound no longer than this
	grabbed   = 4 * time.Second // a source that takes the sound this soon was not chosen by a person
)

// playsOn: session gen plays now.
func (p *Player) playsOn(gen int) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return gen == p.gen && p.state == Playing
}

// passing: a failure of the connection, which ends by itself, not a refusal.
func passing(err error) bool {
	return err != nil && !errors.Is(err, errOther) && (!strings.HasPrefix(err.Error(), notSent) || strings.HasSuffix(err.Error(), "(5xx)"))
}

// carSound plays the video's sound from `at` through the car's player, whose time the pictures follow. The files are cut so
// that each begins where it is wanted: the car never seeks. shown waits for the first picture. errNotCar: another way
// has to play it, from the clock's place on when begun is true.
func (p *Player) carSound(ctx context.Context, gen int, r *Resolved, url string, at float64, shown func()) (begun bool, err error) {
	p.mu.Lock()
	if r.tape == nil {
		r.tape = NewTape()
	}
	tape := r.tape
	if gen == p.gen {
		p.byCar = true
	}
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		if gen == p.gen {
			p.byCar = false
		}
		p.mu.Unlock()
	}()
	lctx, stop := context.WithCancel(ctx)
	defer stop()
	loadErr := make(chan error, 1)
	var src atomic.Value // where it is loaded from: a new address after the connection was away
	src.Store(url)
	go func() {
		for pos := at; ; pos = p.clock.Pos() {
			u := src.Load().(string)
			err := tape.Load(lctx, u, pos, windowMax)
			if err != nil {
				// the connection is away, but what plays has some left: it is asked again meanwhile, and nobody hears of it
				if have, _, _ := tape.Ready(p.clock.Pos()); lctx.Err() == nil && have > 3 && p.playsOn(gen) && !errors.Is(err, errNotPlain) && passing(p.streams.FailedAt(u)) {
					select {
					case <-time.After(2 * time.Second):
					case <-lctx.Done():
						return
					}
					src.Store(p.streams.Add(r.ID, true, r.Audio))
					continue
				}
				loadErr <- err
				return
			}
			if _, end, _ := tape.Ready(pos); end && pos <= at { // all of it: nothing more to load, unless it was thinned out
				return
			}
			select {
			case <-time.After(20 * time.Second):
			case <-lctx.Done():
				return
			}
		}
	}()
	set := func(state string, pos float64, run bool) bool {
		p.mu.Lock()
		ok := gen == p.gen
		if ok {
			p.state = state
			p.clock.Set(pos)
			p.clock.Run(run)
		}
		p.mu.Unlock()
		if ok {
			p.emit("state")
		}
		return ok
	}
	wanted := func() bool { p.mu.Lock(); defer p.mu.Unlock(); return p.want }
	held := func() bool { p.mu.Lock(); defer p.mu.Unlock(); return p.held }
	clocked := func(on bool) { // the car's player has the clock, or not
		p.mu.Lock()
		if gen == p.gen {
			p.carOn = on
		}
		p.mu.Unlock()
	}
	pos, t0, tries, steals, broken := at, time.Now(), 0, 0, error(nil)
	var olds []string
	n := 0
	defer func() {
		p.car.Pause(n)
		go func() { // the car may still have the last one open
			time.Sleep(3 * time.Second)
			for _, f := range olds {
				os.Remove(f)
			}
		}()
	}()
	silent := false // the picture runs by our own clock, until the car plays
	alone := func(at float64) bool {
		silent = true
		clocked(false)
		if !held() && !set(Playing, at, true) {
			return false
		}
		if !begun {
			begun = true
			p.began(ctx, gen)
		}
		return true
	}
	// over: a video that runs without the car's word on its place is at its end
	over := func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		return silent && r.Duration > 0 && p.clock.Pos() >= r.Duration-0.2
	}
	shownOnce := false
	begin := func() {
		if !shownOnce {
			shownOnce = true
			shown()
		}
	}
	for {
		// paused: nothing to do until it is wanted
		if silent {
			pos = p.clock.Pos()
		}
		if !wanted() {
			begin()
			if !set(Paused, pos, false) {
				return begun, context.Canceled
			}
			begun = true
			for !wanted() {
				select {
				case <-ctx.Done():
					return begun, ctx.Err()
				case <-time.After(30 * time.Millisecond):
				}
			}
			set(Loading, pos, false)
			silent = false
		}
		for held() && wanted() { // no picture to go on with
			select {
			case <-ctx.Done():
				return begun, ctx.Err()
			case <-time.After(20 * time.Millisecond):
			}
		}
		if !wanted() {
			continue
		}
		// enough of it: all, or so much that the rest will be there long before it is needed
		end := false
		for broken == nil {
			var have float64
			var ch <-chan struct{}
			have, end, ch = tape.Ready(pos)
			el := time.Since(t0).Seconds()
			p.mu.Lock()
			left := r.Duration - pos - have
			p.mu.Unlock()
			if end || have >= windowMax-60 {
				break
			}
			if n > 0 && have >= 20 || (have >= 60 || have >= 25 && el > 4) && left*el/have > 1.5 {
				break
			}
			select {
			case <-ch:
			case <-time.After(250 * time.Millisecond):
			case broken = <-loadErr:
			case <-ctx.Done():
				return begun, ctx.Err()
			}
		}
		if have, _, _ := tape.Ready(pos); broken != nil && have < 1 {
			if errors.Is(broken, errNotPlain) {
				return begun, errNotCar
			}
			if e := p.streams.FailedAt(src.Load().(string)); e != nil {
				broken = e
			}
			if strings.HasPrefix(broken.Error(), notSent) && n == 0 {
				return begun, broken
			}
			return begun, dropped{errors.New(plain(broken))}
		}
		begin() // the picture first: sound and picture start together
		if ctx.Err() != nil {
			return begun, ctx.Err()
		}
		if silent {
			if pos = p.clock.Pos(); over() {
				return begun, nil
			}
		}
		file := filepath.Join(p.car.dir, token()+".m4a")
		from, length, err := tape.Cut(file, pos, windowMax)
		if err == io.EOF { // nothing after pos
			return begun, nil
		}
		if err != nil {
			os.Remove(file)
			log.Printf("car sound: %v", err)
			return begun, errNotCar
		}
		_, end, _ = tape.Ready(pos)
		end = end && length < windowMax-1
		olds = append(olds, file)
		var ev <-chan carEvent
		n, ev = p.car.Play(file, length)
		asked, playing, off := time.Now(), time.Time{}, 0.0
		heard := asked // the car's last word
		again := false
		// no sound: the picture runs on alone, and the car is asked again a little later
		failed := func(why string) error {
			if begun {
				pos = p.clock.Pos()
			}
			p.car.Pause(n)
			wait, more := p.car.Failed(why)
			if !more {
				return errNotCar
			}
			if !alone(pos) {
				return context.Canceled
			}
			for t := time.Now(); time.Since(t) < wait && wanted() && !over(); {
				select {
				case <-time.After(40 * time.Millisecond):
				case <-ctx.Done():
					return ctx.Err()
				}
			}
			again = true
			return nil
		}
		for !again {
			select {
			case <-ctx.Done():
				return begun, ctx.Err()
			case <-time.After(40 * time.Millisecond):
			case e := <-ev:
				late := time.Since(e.at).Seconds()
				switch e.Ev {
				case "wait": // the car has just started and is left alone for its first minutes
					heard = e.at
					p.car.hush(fmt.Sprintf("the car has just started: the sound comes in %d s", int(e.Ms/1000)+1))
					p.emit("state")
				case "playing":
					playing, silent = e.at, false
					clocked(true)
					if !set(Playing, from+late, true) {
						return begun, context.Canceled
					}
					if !begun {
						begun = true
						p.began(ctx, gen)
					}
					for len(olds) > 1 {
						os.Remove(olds[0])
						olds = olds[1:]
					}
				case "time":
					if playing.IsZero() || e.Ms/1000 > e.at.Sub(playing).Seconds()+3 {
						break // of the file before
					}
					d := from + e.Ms/1000 + late - p.clock.Pos()
					// a jump needs two in a row: one alone is a late message
					if math.Abs(d) > 0.4 && math.Abs(off) <= 0.4 {
						off = d
						break
					}
					off = d
					if math.Abs(d) < 0.03 {
						break
					}
					if math.Abs(d) <= 0.4 {
						d /= 4
					}
					p.mu.Lock()
					if gen == p.gen && p.state == Playing {
						p.clock.Set(p.clock.Pos() + d)
						tries = 0
					}
					p.mu.Unlock()
				case "ended":
					if end {
						return begun, nil
					}
					pos, again = from+length, true
					set(Loading, pos, false)
				case "lost": // the driver chose the radio, or stopped it with the car's own keys
					pos, again = math.Min(p.clock.Pos(), from+length), true
					if playing.IsZero() || time.Since(playing) < grabbed {
						if steals++; steals <= 3 { // nobody chooses that fast: CarPlay or Bluetooth going on by itself
							log.Printf("car sound: another source came right back, taking the sound again (%d)", steals)
							set(Loading, pos, false)
							select {
							case <-time.After(400 * time.Millisecond):
							case <-ctx.Done():
							}
							break
						}
					}
					steals = 0
					p.mu.Lock()
					if gen == p.gen {
						p.want = false
					}
					p.mu.Unlock()
					p.car.Pause(n)
				case "failed", "exit":
					if tries++; playing.IsZero() || tries > 2 {
						if e.Error == "" {
							e.Error = "the car's player ended"
						}
						if err := failed(e.Error); err != nil {
							return begun, err
						}
						break
					}
					if !playing.IsZero() || silent {
						pos = p.clock.Pos()
						if !silent {
							pos = math.Min(pos, from+length)
						}
					}
					again = true
					if begun && !silent {
						set(Loading, pos, false)
					}
					select {
					case <-time.After(2200 * time.Millisecond): // rootside.go starts it again no sooner
					case <-ctx.Done():
						return begun, ctx.Err()
					}
				}
				continue
			}
			switch {
			case playing.IsZero():
				if begun && !wanted() { // paused while the car still thinks
					pos = p.clock.Pos()
					p.car.Pause(n)
					again = true
					break
				}
				if !silent && wanted() && time.Since(asked) > mute && !alone(from) {
					return begun, context.Canceled
				}
				if over() {
					return begun, nil
				}
				if time.Since(heard) > 70*time.Second {
					if err := failed("the car's player does not answer"); err != nil {
						return begun, err
					}
				}
			case !wanted() || held():
				pos = math.Min(p.clock.Pos(), from+length)
				p.car.Pause(n)
				again = true
			case p.clock.Pos() > from+length+1.5: // it did not say that it ended
				if end {
					return begun, nil
				}
				pos, again = from+length, true
				set(Loading, pos, false)
			}
		}
	}
}

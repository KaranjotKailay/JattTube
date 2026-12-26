package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Streams serves the current video's streams to our decoder on loopback, so the decoder needs no TLS, no DNS and no way
// to the internet of its own. Each stream is read ahead of the decoder in pieces, two at a time: a connection that
// stops for a while (a phone's hotspot on the road) is not seen, and YouTube slows long requests down.
type Streams struct {
	net     *Net
	base    string
	mu      sync.Mutex
	m       map[string]*source
	chunk   int64 // a piece
	ahead   int64 // read ahead of a picture's reader at most
	stall   time.Duration
	failed  error // why the last piece did not come
	refresh func(ctx context.Context, id string) (*Resolved, error)
	yield   func(src *source) bool // others need the connection more now
	meter   meter
	most    atomic.Int64 // read ahead of a picture's reader for now; 0: ahead
}

const behind = 10 << 20 // kept for a jump back

type source struct {
	all    *Streams
	id     string // video
	audio  bool
	ctx    context.Context
	stop   context.CancelFunc
	mu     sync.Mutex
	s      *Stream
	fresh  time.Time
	no     error // why its last piece did not come, nil when it did
	dead   bool  // and none will
	size   int64 // 0: not known yet
	pieces []*piece
	heads  []*head // who reads now, the newest last
	last   int64   // where the last one was
	busy   int
	rest   bool // nothing more is loaded: a smaller version takes over
	wake   chan struct{}
	index  []fragment // where each part of it lies (Stock)
	looked bool
}

// piece is at..end of the file; b what is there of it. b grows within its capacity: what was handed out stays.
type piece struct {
	at, end int64
	b       []byte
	stop    context.CancelFunc // while it is loaded
}
type head struct {
	at, end int64 // end: nothing after it is wanted
	run     int64 // read in one go so far
	waits   bool
}

func (p *piece) full() bool { return p.at+int64(len(p.b)) > p.end }

func NewStreams(n *Net) (*Streams, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	s := &Streams{net: n, base: "http://" + ln.Addr().String() + "/", m: map[string]*source{}, chunk: 1 << 20, ahead: 24 << 20, stall: 7 * time.Second}
	go http.Serve(ln, s)
	return s, nil
}

// Add gives a stream its address; the same one again while it is there.
func (s *Streams) Add(id string, audio bool, st *Stream) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	for t, x := range s.m {
		x.mu.Lock()
		same := x.s == st && !x.dead
		if same && x.rest {
			x.rest = false
			x.pump()
		}
		x.mu.Unlock()
		if same {
			return s.base + t
		}
	}
	ctx, stop := context.WithCancel(context.Background())
	t := token()
	s.m[t] = &source{all: s, id: id, audio: audio, s: st, fresh: time.Now(), ctx: ctx, stop: stop, wake: make(chan struct{})}
	return s.base + t
}
func (s *Streams) at(u string) *source {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.m[strings.TrimPrefix(u, s.base)]
}
func (s *Streams) dropLocked(keep func(*source) bool) {
	for t, x := range s.m {
		if !keep(x) {
			x.stop()
			delete(s.m, t)
		}
	}
}
func (s *Streams) Drop(u string) {
	src := s.at(u)
	s.mu.Lock()
	s.dropLocked(func(x *source) bool { return x != src })
	s.mu.Unlock()
}
func (s *Streams) Clear() { s.Only("") }

// Only leaves the streams of this video: a jump in it finds what was read.
func (s *Streams) Only(id string) {
	s.mu.Lock()
	s.failed = nil
	s.dropLocked(func(x *source) bool { return id != "" && x.id == id })
	s.mu.Unlock()
}

// Failed is why the video server gave nothing, nil when it did.
func (s *Streams) Failed() error { s.mu.Lock(); defer s.mu.Unlock(); return s.failed }

// FailedAt is Failed for one stream, by the address Add gave.
func (s *Streams) FailedAt(u string) error {
	src := s.at(u)
	if src == nil {
		return nil
	}
	src.mu.Lock()
	defer src.mu.Unlock()
	return src.no
}

// Ahead: how many bytes lie ready after the reader, whether that is all, and whether the reader waits for more.
func (s *Streams) Ahead(u string) (n int64, all, waits bool) {
	src := s.at(u)
	if src == nil {
		return 0, false, false
	}
	src.mu.Lock()
	defer src.mu.Unlock()
	at := src.last
	if k := len(src.heads); k > 0 {
		at, waits = src.heads[k-1].at, src.heads[k-1].waits
	}
	pos := at
	for p := src.find(pos); p != nil && len(p.b) > 0 && pos < p.at+int64(len(p.b)); p = src.find(pos) {
		pos = p.at + int64(len(p.b))
	}
	return pos - at, src.size > 0 && pos >= src.size, waits
}

// Rest stops loading a stream; what is there can still be read.
func (s *Streams) Rest(u string) {
	if src := s.at(u); src != nil {
		src.mu.Lock()
		src.rest = true
		for _, p := range src.pieces {
			if p.stop != nil {
				p.stop()
			}
		}
		src.mu.Unlock()
	}
}

// Stock: how many seconds of the picture are there from t on, and whether that is all. The decoder's own readers run
// ahead of what it shows, so it goes by the file's index, not by who has read how far.
func (s *Streams) Stock(u string, t, length float64) (float64, bool) {
	x := s.at(u)
	if x == nil {
		return 0, false
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.size <= 0 {
		return 0, false
	}
	if !x.looked {
		if p := x.find(0); p != nil && p.at == 0 {
			var more bool
			x.index, more = indexOf(p.b)
			x.looked = !more || p.full()
		}
	}
	l := x.index
	if l == nil {
		l = []fragment{{size: x.size, dur: max(length, 1)}}
	}
	last := l[len(l)-1]
	at := func(t float64) int64 {
		for _, f := range l {
			if t < f.at+f.dur && f.dur > 0 {
				return f.off + int64(float64(f.size)*max(0, t-f.at)/f.dur)
			}
		}
		return last.off + last.size
	}
	pos := at(t)
	for p := x.find(pos); p != nil && pos < p.at+int64(len(p.b)); p = x.find(pos) {
		pos = p.at + int64(len(p.b))
	}
	if pos >= min(x.size, last.off+last.size) {
		return max(0, last.at+last.dur-t), true
	}
	for _, f := range l {
		if pos < f.off+f.size && f.size > 0 {
			return max(0, f.at+f.dur*float64(max(0, pos-f.off))/float64(f.size)-t), false
		}
	}
	return 0, false
}

// Prime reads a stream's beginning, for when its turn comes.
func (s *Streams) Prime(u string) {
	if src := s.at(u); src != nil {
		src.mu.Lock()
		if len(src.pieces) == 0 {
			src.load(&piece{at: 0, end: s.chunk - 1})
		}
		src.mu.Unlock()
	}
}

/* ---------------- how fast the connection is ---------------- */

type meter struct {
	mu   sync.Mutex
	on   int
	t    time.Time
	n    int64
	rate float64 // over some seconds
	now  float64 // over the last one or two: a connection that gets bad shows at once
}

func (m *meter) add(on int, n int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.on == 0 {
		m.t, m.n = time.Now(), 0
	}
	m.on += on
	m.n += n
	if d := time.Since(m.t).Seconds(); d >= 1 || d >= 0.3 && m.on == 0 || d >= 0.6 && m.rate == 0 {
		if r := float64(m.n) / d; m.rate == 0 {
			m.rate, m.now = r, r
		} else {
			m.rate += (r - m.rate) * min(0.5, 0.35*d)
			m.now += (r - m.now) * min(0.9, 0.7*d)
		}
		m.t, m.n = time.Now(), 0
	}
}

// part is about a second of the connection: a slow one is not held up by what is not needed yet.
func (s *Streams) part() int64 {
	v := int64(s.Speed())
	if v == 0 {
		v = 256 << 10
	}
	return min(s.chunk, max(v, 128<<10))
}

// Expect: what it was last time, until it is known.
func (s *Streams) Expect(v float64) {
	s.meter.mu.Lock()
	if s.meter.rate == 0 && v > 0 {
		s.meter.rate, s.meter.now = v, v
	}
	s.meter.mu.Unlock()
}

// Speed in bytes a second while something was loaded; 0: not known yet.
func (s *Streams) Speed() float64 {
	s.meter.mu.Lock()
	defer s.meter.mu.Unlock()
	return min(s.meter.rate, s.meter.now)
}

/* ---------------- one stream ---------------- */

func (x *source) tell() { close(x.wake); x.wake = make(chan struct{}) }

func (x *source) find(pos int64) *piece {
	for _, p := range x.pieces {
		if pos >= p.at && pos <= p.end {
			return p
		}
	}
	return nil
}

// pump loads what the readers need next and forgets what none does. x.mu is held.
func (x *source) pump() {
	if x.dead || x.rest || x.ctx.Err() != nil || len(x.heads) == 0 {
		return
	}
	keep := x.pieces[:0]
	for _, p := range x.pieces {
		wanted := p.stop == nil && (p.at == 0 || x.size > 0 && p.at > x.size-64<<10) // every jump looks at the file's two ends
		for _, h := range x.heads {
			wanted = wanted || p.end >= h.at-behind && p.at <= h.at+x.all.ahead+x.all.chunk && !(p.stop != nil && p.end < h.at)
		}
		if wanted {
			keep = append(keep, p)
		} else if p.stop != nil {
			p.stop()
		}
	}
	clear(x.pieces[len(keep):])
	x.pieces = keep
	for i := len(x.heads) - 1; i >= 0; i-- {
		h := x.heads[i]
		most := x.all.ahead
		if m := x.all.most.Load(); m > 0 {
			most = min(most, m)
		}
		if x.audio {
			most = 2 * x.all.chunk // its reader keeps everything itself (m4a.go)
		}
		for pos := h.at; pos <= min(h.end, h.at+most); {
			if x.size > 0 && pos >= x.size {
				break
			}
			// further on only for one who reads on: the decoder looks at the beginning first and then jumps
			if pos > h.at && h.run < 128<<10 && h.run < x.all.chunk {
				if p := x.find(h.at); p == nil || !p.full() {
					break
				}
			}
			p := x.find(pos)
			if pos == h.at && x.busy >= 2 && (p == nil || !p.full() && p.stop == nil) { // needed now: what lies further on waits
				var far *piece
				for _, q := range x.pieces {
					if q.stop != nil && (far == nil || q.at > far.at) {
						far = q
					}
				}
				if far != nil {
					far.stop()
				}
				return // its end calls again
			}
			if p == nil {
				if x.busy >= 2 || x.busy >= 1 && x.size == 0 {
					return
				}
				p = &piece{at: pos, end: min(pos+x.all.part()-1, h.end)}
				if x.size > 0 {
					p.end = min(p.end, x.size-1)
				}
				for _, q := range x.pieces {
					if q.at > pos {
						p.end = min(p.end, q.at-1)
					}
				}
				x.load(p)
			} else if !p.full() && p.stop == nil {
				if x.busy >= 2 {
					return
				}
				x.load(p)
			}
			pos = p.end + 1
		}
	}
}

func (x *source) load(p *piece) {
	if x.find(p.at) == nil {
		x.pieces = append(x.pieces, p)
	}
	if p.b == nil {
		p.b = make([]byte, 0, p.end-p.at+1)
	}
	ctx, stop := context.WithCancel(x.ctx)
	p.stop = stop
	x.busy++
	go func() {
		err := x.fill(ctx, p)
		x.mu.Lock()
		left := ctx.Err() != nil // given up, not failed
		stop()
		p.stop = nil
		x.busy--
		if err != nil && !left {
			x.no, x.dead = err, true
			log.Printf("stream: %v", err)
		}
		x.pump()
		x.tell()
		x.mu.Unlock()
	}()
}

var errStalled = errors.New("the connection stands still: timed out")

// fill loads a piece, over as many connections as it takes. A picture is waited for as long as the connection is away;
// the sound gives up after a while, as the player says so then. Refused is refused for both.
func (x *source) fill(ctx context.Context, p *piece) error {
	s, tries := x.all, 0
	for {
		for s.yield != nil && x.audio && s.yield(x) {
			select {
			case <-time.After(120 * time.Millisecond):
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		x.mu.Lock()
		from, st, size := p.at+int64(len(p.b)), x.s, x.size
		if size > 0 && p.end >= size {
			p.end = size - 1
		}
		full := p.full()
		x.mu.Unlock()
		if full {
			return nil
		}
		n, err := x.get(ctx, st, p, from)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if n > 0 {
			tries = 0
			x.mu.Lock()
			x.no = nil
			x.mu.Unlock()
		}
		if err == nil {
			continue
		}
		tries++
		if errors.Is(err, errOther) {
			return err
		}
		no := strings.HasPrefix(err.Error(), notSent)
		if no && !strings.HasSuffix(err.Error(), "(5xx)") {
			// the address ran out (they last some hours) or was refused: a new one, at most every 20 s
			if !x.renew(ctx, st) {
				return err
			}
		} else if !no {
			s.net.Client.CloseIdleConnections() // they went with the network they were made on
		}
		if tries >= 5 {
			if no || x.audio {
				return err
			}
			x.mu.Lock()
			x.no = err
			x.mu.Unlock()
		}
		select {
		case <-time.After(min(time.Duration(tries*tries)*300*time.Millisecond, 2500*time.Millisecond)):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

var errOther = errors.New("another version of the video")

func (x *source) renew(ctx context.Context, st *Stream) bool {
	x.mu.Lock()
	old := time.Since(x.fresh) > 20*time.Second
	if old {
		x.fresh = time.Now()
	}
	x.mu.Unlock()
	if !old || x.all.refresh == nil {
		return false
	}
	r, err := x.all.refresh(ctx, x.id)
	if err != nil {
		return true // asked again with the old one
	}
	n := r.like(st, x.audio)
	if n == nil || n.Size > 0 && st.Size > 0 && n.Size != st.Size || n.Format != st.Format {
		return false // the player starts the video again where it was
	}
	x.mu.Lock()
	*st = *n // the same stream to whoever knows it by st
	x.mu.Unlock()
	return true
}

// get makes one request for the rest of a piece.
func (x *source) get(ctx context.Context, st *Stream, p *piece, from int64) (n int64, err error) {
	s := x.all
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	stalled := false
	dog := time.AfterFunc(s.stall, func() { stalled = true; stop() })
	defer dog.Stop()
	s.meter.add(1, 0)
	defer s.meter.add(-1, 0)
	x.mu.Lock()
	u, hs, end := st.URL, st.Headers, p.end
	x.mu.Unlock()
	req, err := http.NewRequestWithContext(ctx, "GET", u, nil)
	if err != nil {
		return 0, err
	}
	for k, v := range hs {
		if !strings.EqualFold(k, "Accept-Encoding") {
			req.Header.Set(k, v)
		}
	}
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", from, end))
	res, err := s.net.Client.Do(req)
	if err != nil {
		if stalled {
			err = errStalled
		}
		return 0, err
	}
	defer res.Body.Close()
	body, size := io.Reader(res.Body), int64(0)
	switch res.StatusCode {
	case 206:
		_, t, _ := strings.Cut(res.Header.Get("Content-Range"), "/")
		size, _ = strconv.ParseInt(t, 10, 64)
	case 200: // a server without ranges
		size = max(res.ContentLength, 0)
		for left := from; left > 0; {
			k, err := io.CopyN(io.Discard, body, min(left, 1<<20))
			if left -= k; err != nil {
				return 0, err
			}
			dog.Reset(s.stall)
		}
	case 416:
		size = from
	default:
		if res.StatusCode >= 500 {
			return 0, fmt.Errorf(notSent+" (%d) (5xx)", res.StatusCode)
		}
		return 0, fmt.Errorf(notSent+" (%d)", res.StatusCode)
	}
	x.mu.Lock()
	if size > 0 || res.StatusCode == 416 {
		if x.size > 0 && x.size != size && res.StatusCode != 416 {
			x.mu.Unlock()
			return 0, errOther
		}
		if x.size == 0 {
			x.size = size
			x.tell()
		}
		p.end = min(p.end, x.size-1)
	}
	left := p.end - from + 1
	x.mu.Unlock()
	for left > 0 {
		b := p.b[len(p.b):cap(p.b)] // only this goroutine writes it
		b = b[:min(int64(len(b)), left, 64<<10)]
		k, err := body.Read(b)
		if k > 0 {
			dog.Reset(s.stall)
			s.meter.add(0, int64(k))
			n += int64(k)
			left -= int64(k)
			x.mu.Lock()
			if ctx.Err() != nil { // given up meanwhile, and maybe cut (next)
				x.mu.Unlock()
				return n, ctx.Err()
			}
			p.b = p.b[:len(p.b)+k]
			x.tell()
			x.mu.Unlock()
		}
		if err != nil && left > 0 {
			if stalled {
				err = errStalled
			}
			return n, err
		}
	}
	return n, nil
}

// next is what follows h.at, at least a byte; io.EOF at the end.
func (x *source) next(ctx context.Context, h *head) ([]byte, error) {
	for {
		x.mu.Lock()
		if x.size > 0 && h.at >= x.size {
			x.mu.Unlock()
			return nil, io.EOF
		}
		if p := x.find(h.at); p != nil && h.at < p.at+int64(len(p.b)) {
			b := p.b[h.at-p.at:]
			h.waits = false
			x.pump()
			x.mu.Unlock()
			return b, nil
		}
		if x.dead {
			err := x.no
			x.mu.Unlock()
			return nil, err
		}
		h.waits = true
		// a jump far into a piece that is still on its way: from here on, not all that lies before it too
		if p := x.find(h.at); p != nil && h.at-p.at-int64(len(p.b)) > 64<<10 {
			if p.stop != nil {
				p.stop()
			}
			p.end = p.at + int64(len(p.b)) - 1
			if len(p.b) == 0 {
				for i, q := range x.pieces {
					if q == p {
						x.pieces = append(x.pieces[:i], x.pieces[i+1:]...)
						break
					}
				}
			}
		}
		x.pump()
		ch := x.wake
		x.mu.Unlock()
		select {
		case <-ch:
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-x.ctx.Done():
			return nil, x.ctx.Err()
		}
	}
}

func (s *Streams) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	x := s.at(s.base + strings.TrimPrefix(r.URL.Path, "/"))
	if x == nil {
		http.NotFound(w, r)
		return
	}
	h := &head{end: 1 << 60}
	if v := strings.TrimPrefix(r.Header.Get("Range"), "bytes="); v != "" {
		a, b, _ := strings.Cut(v, "-")
		h.at, _ = strconv.ParseInt(a, 10, 64)
		if n, err := strconv.ParseInt(b, 10, 64); err == nil {
			h.end = n
		}
	}
	h.at = max(h.at, 0)
	x.mu.Lock()
	x.heads = append(x.heads, h)
	x.mu.Unlock()
	defer func() {
		x.mu.Lock()
		for i, o := range x.heads {
			if o == h {
				x.heads = append(x.heads[:i], x.heads[i+1:]...)
			}
		}
		x.last = h.at
		x.mu.Unlock()
	}()
	for started := false; h.at <= h.end; {
		b, err := x.next(r.Context(), h)
		if err != nil {
			if err != io.EOF && r.Context().Err() == nil && x.ctx.Err() == nil {
				s.mu.Lock()
				s.failed = err
				s.mu.Unlock()
			}
			if !started && err == io.EOF {
				w.WriteHeader(416)
			} else if !started {
				http.Error(w, "upstream", http.StatusBadGateway)
			}
			return
		}
		x.mu.Lock()
		if x.size > 0 {
			h.end = min(h.end, x.size-1)
		}
		size := x.size
		x.mu.Unlock()
		if !started {
			started = true
			w.Header().Set("Accept-Ranges", "bytes")
			w.Header().Set("Content-Type", "application/octet-stream")
			if size > 0 {
				w.Header().Set("Content-Length", strconv.FormatInt(h.end-h.at+1, 10))
				w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", h.at, h.end, size))
			}
			w.WriteHeader(206)
		}
		b = b[:min(int64(len(b)), h.end-h.at+1, 128<<10)]
		n, err := w.Write(b)
		x.mu.Lock()
		h.at += int64(n)
		h.run += int64(n)
		x.mu.Unlock()
		if err != nil {
			return
		}
	}
}

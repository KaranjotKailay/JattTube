package main

// YouTube's sound comes as a fragmented MP4 (ftyp, moov, sidx, then moof+mdat pairs of some seconds). The car's player
// wants a plain one: ftyp, moov with every frame's place, mdat. Tape reads the first kind piece by piece and cuts the
// second kind from it, from any frame on, so that the car never has to seek and a long video starts at once.

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"sync"
)

var be = binary.BigEndian

type mp4box struct {
	kind       string
	head, body []byte // body: a slice of what was read
}

func boxes(b []byte) (l []mp4box, err error) {
	for len(b) > 0 {
		if len(b) < 8 {
			return l, io.ErrUnexpectedEOF
		}
		n, h := uint64(be.Uint32(b)), uint64(8)
		if n == 1 && len(b) >= 16 {
			n, h = be.Uint64(b[8:]), 16
		} else if n == 0 {
			n = uint64(len(b))
		}
		if n < h || n > uint64(len(b)) {
			return l, io.ErrUnexpectedEOF
		}
		l = append(l, mp4box{string(b[4:8]), b[:h], b[h:n]})
		b = b[n:]
	}
	return l, nil
}
func child(b []byte, path ...string) []byte {
	for _, k := range path {
		l, _ := boxes(b)
		b = nil
		for _, x := range l {
			if x.kind == k {
				b = x.body
				break
			}
		}
		if b == nil {
			return nil
		}
	}
	return b
}
func mkbox(kind string, parts ...[]byte) []byte {
	b := append(make([]byte, 4), kind...)
	for _, p := range parts {
		b = append(b, p...)
	}
	be.PutUint32(b, uint32(len(b)))
	return b
}
func u32s(v ...uint32) []byte {
	b := make([]byte, 0, 4*len(v))
	for _, x := range v {
		b = be.AppendUint32(b, x)
	}
	return b
}

type fragment struct {
	off, size int64
	dur       float64 // seconds
	at        float64
}
type frame struct {
	size, dur uint32
	data      []byte
}

// Tape is one video's sound, read once and kept while the video is near.
type Tape struct {
	mu     sync.Mutex
	loaded chan struct{} // closed and made anew whenever something came
	head   bool
	rate   uint32
	stsd   []byte // the box
	dDur   uint32
	dSize  uint32
	frags  []fragment
	frames map[int][]frame
	held   int64
}

func NewTape() *Tape { return &Tape{loaded: make(chan struct{}), frames: map[int][]frame{}} }

var errNotPlain = errors.New("this sound is not an m4a")

const tapeMax = 96 << 20 // about 100 minutes

func (t *Tape) wakeLocked() { close(t.loaded); t.loaded = make(chan struct{}) }

// sidx reads the body of a box of that name, which ends at `end` in the file: where each part lies and when it plays.
func sidx(body []byte, end int64) (l []fragment) {
	q := 24
	if len(body) > 0 && body[0] != 0 {
		q = 32
	}
	if len(body) < q {
		return nil
	}
	scale, first := be.Uint32(body[8:]), int64(0)
	if q == 24 {
		first = int64(be.Uint32(body[16:]))
	} else {
		first = int64(be.Uint64(body[20:]))
	}
	count, off, sec := int(be.Uint16(body[q-2:])), end+first, 0.0
	if scale == 0 || count == 0 || first < 0 || off < 0 || len(body) < q+12*count {
		return nil
	}
	for i := 0; i < count; i++ {
		e := body[q+12*i:]
		f := fragment{off: off, size: int64(be.Uint32(e) & 0x7fffffff), dur: float64(be.Uint32(e[4:])) / float64(scale), at: sec}
		l = append(l, f)
		off, sec = off+f.size, sec+f.dur
	}
	return l
}

// indexOf finds the sidx in a file's beginning; more: not all of it is there yet.
func indexOf(b []byte) (l []fragment, more bool) {
	for p := 0; ; {
		if len(b) < p+8 {
			return nil, true
		}
		n, k := int(be.Uint32(b[p:])), string(b[p+4:p+8])
		if n < 8 || n > 4<<20 || k == "moof" || k == "mdat" {
			return nil, false
		}
		if len(b) < p+n {
			return nil, true
		}
		if k == "sidx" {
			return sidx(b[p+8:p+n], int64(p+n)), false
		}
		p += n
	}
}

// parseHead reads moov and sidx; more is how many bytes it needs when b is too short.
func (t *Tape) parseHead(b []byte) (more int, err error) {
	var moov []byte
	for p := 0; ; {
		if len(b) < p+8 {
			return p + 4096, nil
		}
		n, k := int(be.Uint32(b[p:])), string(b[p+4:p+8])
		if n < 8 || n > 4<<20 || k == "moof" || k == "mdat" || p == 0 && k != "ftyp" {
			return 0, errNotPlain
		}
		if len(b) < p+n {
			return p + n + 8, nil
		}
		body := b[p+8 : p+n]
		p += n
		if k == "moov" {
			moov = body
		}
		if k != "sidx" {
			continue
		}
		if moov == nil {
			return 0, errNotPlain
		}
		mdhd, stbl, trex := child(moov, "trak", "mdia", "mdhd"), child(moov, "trak", "mdia", "minf", "stbl"), child(moov, "mvex", "trex")
		if len(mdhd) < 24 || len(trex) < 24 || len(body) < 24 {
			return 0, errNotPlain
		}
		at := 12
		if mdhd[0] == 1 {
			at = 20
		}
		t.rate = be.Uint32(mdhd[at:])
		l, _ := boxes(stbl)
		for _, x := range l {
			if x.kind == "stsd" {
				t.stsd = append(append([]byte{}, x.head...), x.body...)
			}
		}
		if t.rate == 0 || !bytes.Contains(t.stsd, []byte("mp4a")) {
			return 0, errNotPlain
		}
		t.dDur, t.dSize = be.Uint32(trex[12:]), be.Uint32(trex[16:])
		if t.frags = sidx(body, int64(p)); t.frags == nil {
			return 0, errNotPlain
		}
		t.head = true
		return 0, nil
	}
}

// parseFragment gives the frames of one moof+mdat.
func (t *Tape) parseFragment(b []byte) ([]frame, error) {
	top, err := boxes(b)
	if err != nil {
		return nil, err
	}
	var out []frame
	pos := 0
	for _, x := range top {
		start := pos
		pos += len(x.head) + len(x.body)
		if x.kind != "moof" {
			continue
		}
		dur, size := t.dDur, t.dSize
		traf, _ := boxes(child(x.body, "traf"))
		p := -1
		for _, y := range traf {
			v := y.body
			if len(v) < 8 {
				continue
			}
			fl := be.Uint32(v) & 0xffffff
			r := v[8:]
			next := func() (n uint32) {
				if len(r) >= 4 {
					n, r = be.Uint32(r), r[4:]
				}
				return
			}
			if y.kind == "tfhd" {
				if fl&1 != 0 {
					next()
					next()
				}
				if fl&2 != 0 {
					next()
				}
				if fl&8 != 0 {
					dur = next()
				}
				if fl&16 != 0 {
					size = next()
				}
			}
			if y.kind != "trun" {
				continue
			}
			n := int(be.Uint32(v[4:]))
			if fl&1 != 0 {
				p = start + int(int32(next()))
			}
			if fl&4 != 0 {
				next()
			}
			for i := 0; i < n; i++ {
				f := frame{size: size, dur: dur}
				if fl&0x100 != 0 {
					f.dur = next()
				}
				if fl&0x200 != 0 {
					f.size = next()
				}
				if fl&0x400 != 0 {
					next()
				}
				if fl&0x800 != 0 {
					next()
				}
				if p < 0 || f.size == 0 || p+int(f.size) > len(b) {
					return nil, errors.New("a broken piece of sound")
				}
				f.data = b[p : p+int(f.size)]
				p += int(f.size)
				out = append(out, f)
			}
		}
	}
	if len(out) == 0 {
		return nil, errors.New("an empty piece of sound")
	}
	return out, nil
}

func (t *Tape) find(at float64) int {
	i := 0
	for i+1 < len(t.frags) && t.frags[i+1].at <= at {
		i++
	}
	return i
}

func rangeGet(ctx context.Context, url string, from, to int64) (io.ReadCloser, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", from, to))
	res, err := http.DefaultTransport.RoundTrip(req) // loopback: Streams talks to YouTube
	if err != nil {
		return nil, err
	}
	if res.StatusCode != 206 {
		res.Body.Close()
		return nil, fmt.Errorf("stream answered %d", res.StatusCode)
	}
	return res.Body, nil
}

// Load reads from `at` on, `ahead` seconds at most, passing over what is there. nil when all of that is there.
func (t *Tape) Load(ctx context.Context, url string, at, ahead float64) error {
	t.mu.Lock()
	head := t.head
	t.mu.Unlock()
	if !head {
		for n := 16 << 10; ; {
			r, err := rangeGet(ctx, url, 0, int64(n)-1)
			if err != nil {
				return err
			}
			b, err := io.ReadAll(r)
			r.Close()
			if err != nil {
				return err
			}
			t.mu.Lock()
			var more int
			if !t.head {
				more, err = t.parseHead(b)
			}
			t.mu.Unlock()
			if err != nil {
				return err
			}
			if more == 0 {
				break
			}
			if len(b) < n || more > 8<<20 {
				return errNotPlain
			}
			n = more + 1024
		}
	}
	t.mu.Lock()
	i := t.find(at)
	j := i
	for j < len(t.frags) && t.frags[j].at < at+ahead {
		j++
	}
	t.mu.Unlock()
	for i < j {
		t.mu.Lock()
		for i < j && t.frames[i] != nil {
			i++
		}
		k := i
		for k < j && t.frames[k] == nil {
			k++
		}
		t.mu.Unlock()
		if i == k {
			break
		}
		r, err := rangeGet(ctx, url, t.frags[i].off, t.frags[k-1].off+t.frags[k-1].size-1)
		if err != nil {
			return err
		}
		for ; i < k; i++ {
			b := make([]byte, t.frags[i].size)
			if _, err = io.ReadFull(r, b); err != nil {
				break
			}
			var fr []frame
			if fr, err = t.parseFragment(b); err != nil {
				break
			}
			t.mu.Lock()
			t.frames[i] = fr
			t.held += int64(len(b))
			for n := 0; t.held > tapeMax && n < i-2; n++ { // the oldest go
				if t.frames[n] != nil {
					t.held -= t.frags[n].size
					delete(t.frames, n)
				}
			}
			t.wakeLocked()
			t.mu.Unlock()
		}
		r.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

// Ready: how many seconds from `at` on are there, and whether they reach the end.
func (t *Tape) Ready(at float64) (float64, bool, <-chan struct{}) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.head {
		return 0, false, t.loaded
	}
	i := t.find(at)
	for i < len(t.frags) && t.frames[i] != nil {
		i++
	}
	if i == len(t.frags) {
		l := t.frags[i-1]
		return l.at + l.dur - at, true, t.loaded
	}
	return t.frags[i].at - at, false, t.loaded
}

// Cut writes a plain m4a of what is there from `at` on, `most` seconds at most: where it begins and its length.
func (t *Tape) Cut(file string, at, most float64) (from, length float64, err error) {
	t.mu.Lock()
	if !t.head {
		t.mu.Unlock()
		return 0, 0, errNotPlain
	}
	i := t.find(at)
	pos := t.frags[i].at
	var fr []frame
	var total, mdat uint64
	from = -1
	for ; i < len(t.frags) && t.frames[i] != nil; i++ {
		for _, f := range t.frames[i] {
			d := float64(f.dur) / float64(t.rate)
			if from < 0 && pos+d <= at {
				pos += d
				continue
			}
			if from < 0 {
				from = pos
			}
			if float64(total)/float64(t.rate) >= most {
				break
			}
			fr = append(fr, f)
			total += uint64(f.dur)
			mdat += uint64(f.size)
		}
	}
	t.mu.Unlock() // the frames stay as they are: nobody waits for the file to be written
	if len(fr) == 0 {
		return 0, 0, io.EOF
	}
	length = float64(total) / float64(t.rate)
	head := t.plainHead(fr, total)
	w, err := os.OpenFile(file, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return 0, 0, err
	}
	b := bufio.NewWriterSize(w, 1<<18) // not all of it in memory a second time: up to 45 minutes
	b.Write(head)
	b.Write(u32s(uint32(mdat + 8)))
	b.WriteString("mdat")
	for _, f := range fr {
		b.Write(f.data)
	}
	err = b.Flush()
	if e := w.Close(); err == nil {
		err = e
	}
	if err == nil {
		err = os.Chmod(file, 0o644) // whatever our umask: the car's player is another user
	}
	return from, length, err
}

const perChunk = 50 // frames: about a second

func (t *Tape) plainHead(fr []frame, total uint64) []byte {
	ftyp := mkbox("ftyp", []byte("M4A "), u32s(0x200), []byte("M4A isomiso2"))
	var stts, sizes []uint32
	for _, f := range fr {
		if n := len(stts); n > 0 && stts[n-1] == f.dur {
			stts[n-2]++
		} else {
			stts = append(stts, 1, f.dur)
		}
		sizes = append(sizes, f.size)
	}
	ms := uint32(total * 1000 / uint64(t.rate))
	matrix := u32s(0x10000, 0, 0, 0, 0x10000, 0, 0, 0, 0x40000000)
	z := func(n int) []byte { return make([]byte, n) }
	build := func(base uint32) []byte {
		stsc := []uint32{0, 1, 1, perChunk, 1}
		full, rest := len(fr)/perChunk, len(fr)%perChunk
		if full == 0 {
			stsc = []uint32{0, 1, 1, uint32(rest), 1}
		} else if rest > 0 {
			stsc = append(stsc, uint32(full+1), uint32(rest), 1)
			stsc[1] = 2
		}
		var stco []uint32
		at := base
		for i, f := range fr {
			if i%perChunk == 0 {
				stco = append(stco, at)
			}
			at += f.size
		}
		stbl := mkbox("stbl", t.stsd, mkbox("stts", u32s(0, uint32(len(stts)/2)), u32s(stts...)), mkbox("stsc", u32s(stsc...)),
			mkbox("stsz", u32s(0, 0, uint32(len(sizes))), u32s(sizes...)), mkbox("stco", u32s(0, uint32(len(stco))), u32s(stco...)))
		minf := mkbox("minf", mkbox("smhd", z(8)), mkbox("dinf", mkbox("dref", u32s(0, 1), mkbox("url ", u32s(1)))), stbl)
		mdia := mkbox("mdia", mkbox("mdhd", u32s(0, 0, 0, t.rate, uint32(total), 0x55c40000)),
			mkbox("hdlr", u32s(0, 0), []byte("soun"), z(12), []byte("Sound\x00")), minf)
		tkhd := mkbox("tkhd", u32s(7, 0, 0, 1, 0, ms, 0, 0, 0, 0x01000000), matrix, z(8))
		mvhd := mkbox("mvhd", u32s(0, 0, 0, 1000, ms, 0x10000, 0x01000000, 0, 0), matrix, z(24), u32s(2))
		return mkbox("moov", mvhd, mkbox("trak", tkhd, mdia))
	}
	n := uint32(len(ftyp) + len(build(0)) + 8)
	return append(ftyp, build(n)...)
}

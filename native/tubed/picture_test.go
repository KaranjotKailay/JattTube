package main

import (
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"sync"
	"syscall"
	"testing"
	"time"
	"unsafe"
)

// line is a connection of so many bytes a second, shared by all that is loaded; 0: away (requests hang), < 0: none left.
type line struct {
	mu   sync.Mutex
	rate float64
	free time.Time
	sent int64
}

func (l *line) set(r float64) { l.mu.Lock(); l.rate = r; l.free = time.Now(); l.mu.Unlock() }

type slowWriter struct {
	http.ResponseWriter
	l *line
	r *http.Request
}

func (w slowWriter) Write(b []byte) (n int, err error) {
	for len(b) > 0 {
		k := min(len(b), 8<<10)
		for {
			w.l.mu.Lock()
			r := w.l.rate
			if r > 0 {
				if t := time.Now().Add(-50 * time.Millisecond); w.l.free.Before(t) {
					w.l.free = t
				}
				w.l.free = w.l.free.Add(time.Duration(float64(k) / r * float64(time.Second)))
				w.l.sent += int64(k)
				d := time.Until(w.l.free)
				w.l.mu.Unlock()
				time.Sleep(d)
				break
			}
			w.l.mu.Unlock()
			if w.r.Context().Err() != nil {
				return n, w.r.Context().Err()
			}
			time.Sleep(20 * time.Millisecond)
		}
		m, err := w.ResponseWriter.Write(b[:k])
		n += m
		if err != nil {
			return n, err
		}
		b = b[k:]
	}
	return n, nil
}

// filmDir: a minute whose pictures carry their number, in three sizes, and its sound. Made once.
var filmDir = sync.OnceValue(func() string {
	dir := filepath.Join(os.TempDir(), "kk-film-2")
	if _, err := os.Stat(filepath.Join(dir, "ok")); err == nil {
		return dir
	}
	tmp := fmt.Sprintf("%s.%d", dir, os.Getpid())
	os.MkdirAll(tmp, 0o755)
	flags := "+frag_keyframe+empty_moov+default_base_moof+global_sidx"
	run := func(a ...string) {
		if b, err := exec.Command("ffmpeg", append([]string{"-loglevel", "error", "-y"}, a...)...).CombinedOutput(); err != nil {
			panic(string(b))
		}
	}
	// the number in 12 fields of a band at the top and one at the bottom; noise between for the bytes
	num := "geq=lum='if(lt(Y,H/8)+gt(Y,H*7/8),if(bitand(floor(N/pow(2,floor(X*12/W))),1),235,16),lum(X,Y))':cb=128:cr=128"
	run("-f", "lavfi", "-i", "color=gray:s=426x240:r=30:d=60,format=yuv420p,noise=alls=30:allf=t,"+num, "-c:v", "libx264", "-preset", "ultrafast", "-crf", "8", filepath.Join(tmp, "src.mkv"))
	var wg sync.WaitGroup
	for _, v := range [][3]string{{"1920:1080", "5200k", "n1080.mp4"}, {"1280:720", "2600k", "n720.mp4"}, {"854:480", "1100k", "n480.mp4"}, {"426:240", "350k", "n240.mp4"}} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			run("-i", filepath.Join(tmp, "src.mkv"), "-vf", "scale="+v[0]+":flags=neighbor", "-c:v", "libx264", "-preset", "ultrafast", "-g", "150", "-b:v", v[1], "-minrate", v[1], "-maxrate", v[1], "-bufsize", v[1], "-x264-params", "nal-hrd=cbr:force-cfr=1",
				"-pix_fmt", "yuv420p", "-movflags", flags, filepath.Join(tmp, v[2]))
		}()
	}
	run("-f", "lavfi", "-i", "sine=440:d=60", "-c:a", "aac", "-b:a", "128k", "-f", "mp4", "-movflags", flags, filepath.Join(tmp, "long.m4a"))
	wg.Wait()
	os.WriteFile(filepath.Join(tmp, "ok"), nil, 0o644)
	os.Rename(tmp, dir)
	return dir
})

// viewer looks at the frame file as the renderer does and notes what it sees.
type viewer struct {
	mu    sync.Mutex
	sight []sight
	bad   []string
}
type sight struct {
	at     time.Time
	n      int // the picture's number, -1: black
	h      int
	off    float64 // picture before (+) or after (-) the clock
	state  string
	change bool
}

func look(t *testing.T, r *rig) *viewer {
	v := &viewer{}
	f, err := os.Open(r.p.frames.f.Name())
	if err != nil {
		t.Fatal(err)
	}
	stop, done := make(chan struct{}), make(chan struct{})
	t.Cleanup(func() { close(stop); <-done; f.Close() })
	go func() {
		defer close(done)
		var seq uint32
		buf := make([]byte, frameBytes(1920, 1080))
		for {
			select {
			case <-stop:
				return
			case <-time.After(3 * time.Millisecond):
			}
			var h [16]uint32
			if n, _ := syscall.Pread(int(f.Fd()), unsafe.Slice((*byte)(unsafe.Pointer(&h[0])), 64), 0); n != 64 || h[0] != 0x4656474d || h[4] == seq {
				continue
			}
			w, ht := int(h[2]), int(h[3])
			b := buf[:frameBytes(w, ht)]
			syscall.Pread(int(f.Fd()), b, 64+int64(h[5])*int64(len(b)))
			seq = h[4]
			if w == 16 {
				continue
			}
			read := func(y int) (n int) {
				for i := 0; i < 12; i++ {
					if b[y*w+(2*i+1)*w/24] > 125 {
						n |= 1 << i
					}
				}
				return
			}
			top, low := read(ht/16), read(ht-ht/16)
			mid := 0
			for x := 0; x < w; x += 7 {
				mid += int(b[ht/2*w+x])
			}
			s := sight{at: time.Now(), n: top, h: ht}
			if mid/(w/7+1) < 40 {
				s.n = -1
			}
			r.p.mu.Lock()
			s.state, s.off = r.p.state, float64(s.n)/30-r.p.clock.Pos()
			r.p.mu.Unlock()
			v.mu.Lock()
			if s.n >= 0 && top != low {
				v.bad = append(v.bad, fmt.Sprintf("half a picture: %d above, %d below", top, low))
			}
			v.sight = append(v.sight, s)
			v.mu.Unlock()
		}
	}()
	return v
}

// report: from since on, while it played: the worst and the usual distance to the sound, the longest standstill.
func (v *viewer) report(t *testing.T, name string, since time.Time) (worst, usual, stand float64, h int) {
	t.Helper()
	v.mu.Lock()
	defer v.mu.Unlock()
	var off []float64
	last, black, seen := since, 0, 0
	for _, s := range v.sight {
		if s.at.Before(since) {
			continue
		}
		seen++
		if s.n < 0 {
			black++
			continue
		}
		stand = max(stand, s.at.Sub(last).Seconds())
		last, h = s.at, s.h
		if s.state == Playing {
			off = append(off, math.Abs(s.off))
		}
	}
	stand = max(stand, time.Since(last).Seconds())
	if os.Getenv("KK_TRACE") != "" {
		last := since
		for _, s := range v.sight {
			if s.at.After(since) {
				if d := s.at.Sub(last).Seconds(); d > 0.25 {
					t.Logf("  %s stood %.2f s, then %d at %+.2f (%s, %dp)", s.at.Format("05.00"), d, s.n, s.off, s.state, s.h)
				}
				last = s.at
			}
		}
	}
	sort.Float64s(off)
	if len(off) > 0 {
		worst, usual = off[len(off)*99/100], off[len(off)/2]
	}
	t.Logf("%s: %d pictures in %.1f s, distance to the sound: usual %.0f ms, 99%% under %.0f ms; longest standstill %.2f s; black %d; at the end %dp",
		name, seen, time.Since(since).Seconds(), usual*1000, worst*1000, stand, black, h)
	if black > 0 {
		t.Errorf("%s: %d black pictures", name, black)
	}
	for _, b := range v.bad {
		t.Error(name, b)
	}
	return
}

func ladderRig(t *testing.T, rate float64) (*carRig, *line, *viewer) {
	c := newCarRig(t, true, nil)
	l := &line{rate: rate, free: time.Now()}
	files := http.FileServer(http.Dir(filmDir()))
	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { files.ServeHTTP(slowWriter{w, l, r}, r) }))
	t.Cleanup(web.CloseClientConnections)
	old, _ := os.ReadFile(c.res.script)
	os.WriteFile(c.res.script, []byte(replaceHost(string(old), web.URL)), 0o644)
	c.p.related = nil
	c.park()
	return c, l, look(t, c.rig)
}

const kbit = 125.0

func TestPictureGoodLine(t *testing.T) {
	c, _, v := ladderRig(t, 20000*kbit)
	t0 := time.Now()
	c.p.Open(Item{ID: "ladderaaaaa"})
	c.playing()
	t.Logf("began after %.2f s", time.Since(t0).Seconds())
	at := time.Now()
	time.Sleep(12 * time.Second)
	c.inStep(0)
	worst, _, stand, h := v.report(t, "good line", at)
	if worst > 0.07 || stand > 0.3 || h != 1080 {
		t.Error("not smooth")
	}
	// back and forth in what is there already
	for _, to := range []float64{4, 30, 8} {
		t1 := time.Now()
		c.p.Seek(to)
		until(t, "on after the jump", 6*time.Second, func() bool { s := c.p.Snapshot(); return s.State == Playing && s.Pos > to+0.2 })
		t.Logf("a jump to %.0f took %.2f s", to, time.Since(t1).Seconds()-0.2)
		time.Sleep(700 * time.Millisecond)
	}
	at = time.Now()
	time.Sleep(3 * time.Second)
	if worst, _, _, _ = v.report(t, "after the jumps", at); worst > 0.07 {
		t.Error("not in step")
	}
}

// The connection is away for a while: with enough read ahead nobody sees it.
func TestPictureTunnel(t *testing.T) {
	c, l, v := ladderRig(t, 18000*kbit)
	c.p.Open(Item{ID: "ladderaaaaa"})
	c.playing()
	time.Sleep(6 * time.Second)
	at := time.Now()
	l.set(0)
	time.Sleep(9 * time.Second)
	l.set(18000 * kbit)
	time.Sleep(4 * time.Second)
	if worst, _, stand, _ := v.report(t, "9 s without a connection", at); worst > 0.07 || stand > 0.3 {
		t.Error("it was seen")
	}
}

// A connection slower than the video: a smaller picture, in step with the sound.
func TestPictureSlowLine(t *testing.T) {
	c, _, v := ladderRig(t, 1700*kbit)
	t0 := time.Now()
	c.p.Open(Item{ID: "ladderaaaaa"})
	c.playing()
	t.Logf("began after %.2f s", time.Since(t0).Seconds())
	v.report(t, "the first seconds", time.Now().Add(-time.Second))
	at := time.Now()
	time.Sleep(26 * time.Second)
	v.report(t, "slow line, all of it", at)
	worst, _, stand, h := v.report(t, "slow line, once settled", time.Now().Add(-10*time.Second))
	if worst > 0.1 || stand > 0.5 || h >= 720 {
		t.Error("it does not settle")
	}
}

// It gets bad in the middle and good again.
func TestPictureWorseThenBetter(t *testing.T) {
	c, l, v := ladderRig(t, 9000*kbit)
	c.p.streams.ahead = 4 << 20 // little ahead: so that it shows
	c.p.Open(Item{ID: "ladderaaaaa"})
	c.playing()
	time.Sleep(5 * time.Second)
	l.set(900 * kbit)
	bad := time.Now()
	time.Sleep(22 * time.Second)
	v.report(t, "since it got bad", bad)
	worst, _, stand, h := v.report(t, "bad line, settled", time.Now().Add(-8*time.Second))
	if worst > 0.1 || stand > 0.5 || h >= 720 {
		t.Error("it does not settle")
	}
	l.set(20000 * kbit)
	at := time.Now()
	time.Sleep(4 * time.Second)
	v.report(t, "good again", at)
}

// It begins badly and gets good: the picture gets better again, and nothing stands still meanwhile.
func TestPictureWeakThenGood(t *testing.T) {
	c, l, v := ladderRig(t, 1700*kbit)
	c.p.Open(Item{ID: "ladderaaaaa"})
	c.playing()
	time.Sleep(3 * time.Second)
	l.set(20000 * kbit)
	at := time.Now()
	time.Sleep(38 * time.Second)
	v.report(t, "since it got good", at)
	worst, _, stand, h := v.report(t, "at the end", time.Now().Add(-4*time.Second))
	if h < 1080 || stand > 0.5 || worst > 0.1 {
		t.Error("it does not get better again")
	}
}

func replaceHost(script, host string) string {
	i := len("            s=lambda p,**k: dict(url='")
	at := indexAfter(script, "startswith('ladder'):\n") + i
	end := at
	for script[end] != '\'' {
		end++
	}
	return script[:at] + host + "/" + script[end:]
}
func indexAfter(s, x string) int {
	for i := 0; i+len(x) <= len(s); i++ {
		if s[i:i+len(x)] == x {
			return i + len(x)
		}
	}
	panic(x)
}

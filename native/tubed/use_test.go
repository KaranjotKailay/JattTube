package main

import (
	"context"
	"image"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// states notes every state the player is in.
func states(r *rig) func() string {
	var mu sync.Mutex
	var l []string
	r.p.Watch(func(string) {
		s := r.State()
		mu.Lock()
		if len(l) == 0 || l[len(l)-1] != s {
			l = append(l, s)
		}
		mu.Unlock()
	})
	return func() string { mu.Lock(); defer mu.Unlock(); return strings.Join(l, " ") }
}

// Back from the search page: the pictures take a while, the sound does not stop for them.
func TestSoundPlaysOnWhenThePageComesBack(t *testing.T) {
	r := newRig(t, "http://127.0.0.1:1")
	said := states(r)
	var on atomic.Bool
	on.Store(true)
	go func() {
		for t.Context().Err() == nil {
			r.gate.Beat(true, on.Load())
			time.Sleep(100 * time.Millisecond)
		}
	}()
	r.p.Open(Item{ID: "aaaaaaaaaaa"})
	until(t, "playing with a picture", 12*time.Second, func() bool { s := r.p.Snapshot(); return s.State == Playing && s.Picture && s.Pos > 2.5 })
	ff := filepath.Join(r.dir, "kk-ffmpeg")
	real, _ := os.Readlink(ff)
	os.Remove(ff)
	os.WriteFile(ff, []byte("#!/bin/sh\ncase \"$*\" in *rawvideo*) sleep 1.5;; esac\nexec "+real+" \"$@\"\n"), 0o755)
	on.Store(false)
	time.Sleep(700 * time.Millisecond)
	q := r.seq()
	on.Store(true)
	until(t, "the picture back", 8*time.Second, func() bool { return r.seq() > q+20 })
	if s := said(); !strings.HasSuffix(s, Playing) || strings.Count(s, Playing) != 1 {
		t.Error("the sound stopped: " + s)
	}
}

// A minute without internet while a video plays that has some of its sound left: nobody hears of it.
func TestSoundThroughATunnel(t *testing.T) {
	c := newCarRig(t, true, nil)
	long := filepath.Join(c.dir, "long.m4a") // in parts of 5 seconds, as YouTube's
	if b, err := exec.Command("ffmpeg", "-loglevel", "error", "-y", "-f", "lavfi", "-i", "sine=440:d=60", "-c:a", "aac", "-b:a", "128k", "-f", "mp4", "-movflags", "+empty_moov+default_base_moof+global_sidx", "-frag_duration", "5000000", long).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, b)
	}
	st, err := os.Stat(long)
	if err != nil {
		t.Fatal(err)
	}
	var back atomic.Bool
	var no atomic.Int32
	files := http.FileServer(http.Dir(filmDir()))
	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if a, _, _ := strings.Cut(strings.TrimPrefix(r.Header.Get("Range"), "bytes="), "-"); r.URL.Path == "/long.m4a" && !back.Load() {
			if n, _ := strconv.ParseInt(a, 10, 64); n > st.Size()*30/60 {
				no.Add(1)
				w.WriteHeader(500)
				return
			}
		}
		if r.URL.Path == "/long.m4a" {
			http.ServeFile(w, r, long)
			return
		}
		files.ServeHTTP(w, r)
	}))
	t.Cleanup(web.Close)
	old, _ := os.ReadFile(c.res.script)
	os.WriteFile(c.res.script, []byte(replaceHost(string(old), web.URL)), 0o644)
	c.p.related = nil
	c.p.streams.chunk = 64 << 10
	said := states(c.rig)
	c.p.SetQueue([]Item{{ID: "ladder00000"}}, 0, 0, "", "")
	c.playing()
	time.Sleep(14 * time.Second)
	if no.Load() < 5 {
		t.Fatal("it was never away")
	}
	back.Store(true)
	until(t, "on past what was there", 35*time.Second, func() bool { s := c.p.Snapshot(); return s.State == Playing && s.Pos > 36 })
	if s := said(); strings.Contains(s, Failed) {
		t.Error("it gave up: " + s)
	}
}

// The internet comes back in the middle of a long wait: no need to sit it out.
func TestGoesOnWhenTheNetIsBack(t *testing.T) {
	was, every := awayAfter, reachEvery
	awayAfter, reachEvery = []time.Duration{100 * time.Millisecond, 100 * time.Millisecond, 60 * time.Second}, 100*time.Millisecond
	defer func() { awayAfter, reachEvery = was, every }()
	r := newRig(t, "http://127.0.0.1:1")
	var n atomic.Int32
	r.p.reach = func() bool { return n.Add(1) > 8 }
	r.p.SetQueue([]Item{{ID: "awayawayawa"}}, 0, 0, "", "")
	until(t, "playing once it is back", 12*time.Second, func() bool { return r.State() == Playing })
}

// Skipped to while it was being looked up: that answer is used, not asked for again.
func TestLookupIsNotWasted(t *testing.T) {
	r := newRig(t, "http://127.0.0.1:1")
	r.res.Warm()
	t0 := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	if _, err := r.res.Resolve(ctx, "waitwaitwai", 1080, 0); err == nil {
		t.Fatal("too fast")
	}
	x, err := r.res.Resolve(context.Background(), "waitwaitwai", 1080, 0)
	if d := time.Since(t0); err != nil || x.Title != "W" || d > 1600*time.Millisecond {
		t.Errorf("%v %v after %v", x, err, d)
	}
	if t0 = time.Now(); true { // once only
		if _, err = r.res.Resolve(context.Background(), "waitwaitwai", 1080, 0); err != nil || time.Since(t0) < 900*time.Millisecond {
			t.Errorf("%v after %v", err, time.Since(t0))
		}
	}
}

func TestLinksAndLive(t *testing.T) {
	r := newRig(t, "http://127.0.0.1:1")
	r.p.title = func(_ context.Context, id string) (Item, error) { return Item{ID: id, Title: "Name of it"}, nil }
	r.find.script = "/nonexistent"
	for _, q := range []string{"https://youtu.be/dQw4w9WgXcQ?si=abc", "https://www.youtube.com/watch?app=desktop&v=dQw4w9WgXcQ&t=3", "m.youtube.com/shorts/dQw4w9WgXcQ", "https://youtube.com/live/dQw4w9WgXcQ"} {
		if l, err := r.search(context.Background(), q, nil); err != nil || len(l) != 1 || l[0].ID != "dQw4w9WgXcQ" || l[0].Title != "Name of it" {
			t.Errorf("%s: %v %v", q, l, err)
		}
	}
	if l := playable([]Item{{ID: "a", Live: true}, {ID: "b"}}); len(l) != 1 || l[0].ID != "b" {
		t.Error(l)
	}
}

// Stopped, or the car was off: the start page offers to go on where it was.
func TestGoOnAfterTheCarWasOff(t *testing.T) {
	r := newRig(t, "http://127.0.0.1:1")
	r.p.SetQueue([]Item{{ID: "aaaaaaaaaaa"}, {ID: "bbbbbbbbbbb"}, {ID: "ccccccccccc"}}, 1, 9, "", "")
	until(t, "playing", 12*time.Second, func() bool { s := r.p.Snapshot(); return s.State == Playing && s.Pos > 10.2 })
	r.remember(r.p.Snapshot())
	r.p.Stop()
	r.remember(r.p.Snapshot())
	r.last = lastSeen{}
	r.readLast()
	if m, _ := r.state()["last"].(map[string]any); m == nil || m["title"] != "Clip bbbbbbbbbbb" {
		t.Fatal(r.state())
	}
	r.do(nil, request{Op: "resume"})
	until(t, "on", 12*time.Second, func() bool { s := r.p.Snapshot(); return s.State == Playing && s.Pos > 7 })
	if s := r.p.Snapshot(); s.Item.ID != "bbbbbbbbbbb" || s.Count != 2 || s.Pos > 10 {
		t.Errorf("%+v", s)
	}
	if _, there := r.state()["last"]; there {
		t.Error("offered while it plays")
	}
	r.p.Seek(18) // seen: not offered again
	until(t, "near the end", 12*time.Second, func() bool { s := r.p.Snapshot(); return s.State == Playing && s.Pos > 18 })
	r.remember(r.p.Snapshot())
	if r.last.Items[0].ID != "ccccccccccc" || r.last.At != 0 {
		t.Error(r.last)
	}
}

// A preview that does not come at first comes later; the next page's are there before it is opened.
func TestPreviewsComeInTheEnd(t *testing.T) {
	r := newRig(t, "http://127.0.0.1:1")
	var n atomic.Int32
	jpg := filepath.Join(r.dir, "p.jpg")
	if err := exec.Command("ffmpeg", append([]string{"-loglevel", "error", "-y"}, "-f", "lavfi", "-i", "testsrc=s=320x180:d=1", "-frames:v", "1", "-pix_fmt", "yuvj420p", jpg)...).Run(); err != nil {
		t.Fatal(err)
	}
	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		if n.Add(1) == 1 {
			w.WriteHeader(503)
			return
		}
		http.ServeFile(w, q, jpg)
	}))
	defer web.Close()
	r.thumbs.host = web.URL + "/"
	r.thumbs.cache = map[string]*image.YCbCr{}
	r.gate.Beat(true, true)
	r.thumbs.Show([]string{"aaaaaaaaaaa"}, 5, "bbbbbbbbbbb")
	until(t, "both", 6*time.Second, func() bool {
		r.thumbs.mu.Lock()
		defer r.thumbs.mu.Unlock()
		return r.thumbs.cache["aaaaaaaaaaa"] != nil && r.thumbs.cache["bbbbbbbbbbb"] != nil
	})
}

func TestNamesAreRemembered(t *testing.T) {
	n := NewNet("/nonexistent")
	if _, old, err := n.lookup(context.Background(), "localhost", true); err != nil || old {
		t.Fatal(old, err)
	}
	if _, old, err := n.lookup(context.Background(), "localhost", true); err != nil || !old {
		t.Fatal(old, err)
	}
	if _, old, _ := n.lookup(context.Background(), "localhost", false); old {
		t.Fatal("not asked again")
	}
}

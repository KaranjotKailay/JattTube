package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

/* ---------------- cutting files for the car's player ---------------- */

func pcmOf(t *testing.T, file string) []byte {
	b, err := exec.Command("ffmpeg", "-loglevel", "error", "-xerror", "-i", file, "-f", "s16le", "-ar", "8000", "-ac", "1", "pipe:1").Output()
	if err != nil {
		t.Fatalf("%s: %v", file, err)
	}
	return b
}

func TestCutPlaysTheSameSound(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "a.m4a")
	// a tone that changes all the time: a wrong place would show
	if b, err := exec.Command("ffmpeg", "-loglevel", "error", "-y", "-f", "lavfi", "-i", "aevalsrc='sin(2*PI*(100+2*t)*t)*0.6':d=61:s=44100", "-c:a", "aac", "-f", "mp4",
		"-movflags", "+frag_keyframe+empty_moov+default_base_moof+global_sidx", "-frag_duration", "5000000", src).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, b)
	}
	web := httptest.NewServer(http.FileServer(http.Dir(dir)))
	defer web.Close()
	whole := pcmOf(t, src)
	for _, c := range []struct{ at, most float64 }{{0, 3600}, {0.01, 3600}, {4.99, 3600}, {17.3, 3600}, {17.3, 12}, {60.2, 3600}} {
		tape := NewTape()
		if err := tape.Load(context.Background(), web.URL+"/a.m4a", c.at, 3600); err != nil {
			t.Fatal(err)
		}
		out := filepath.Join(dir, "c.m4a")
		from, length, err := tape.Cut(out, c.at, c.most)
		if err != nil {
			t.Fatal(err)
		}
		if from > c.at+0.001 || from < c.at-0.05 {
			t.Fatalf("asked for %v, got %v", c.at, from)
		}
		if want := math.Min(c.most, 61.05-from); math.Abs(length-want) > 0.1 {
			t.Fatalf("at %v: %v s long, want %v", c.at, length, want)
		}
		got := pcmOf(t, out)
		if d := float64(len(got))/16000 - length; math.Abs(d) > 0.08 {
			t.Fatalf("at %v: it decodes to %v s more than it says", c.at, d)
		}
		// the same samples at the same place (an encoder's lead-in of 1024 frames aside)
		bestOff, best := 0, math.Inf(1)
		at := func(b []byte, i int) float64 {
			if 2*i+1 >= len(b) || i < 0 {
				return 0
			}
			return float64(int16(uint16(b[2*i]) | uint16(b[2*i+1])<<8))
		}
		n := min(len(got)/2-1600, 24000)
		for off := -600; off <= 600; off++ {
			s := 0.0
			for i := 1600; i < 1600+max(n, 400); i += 7 {
				d := at(got, i) - at(whole, int(from*8000)+i+off)
				s += d * d
			}
			if s < best {
				best, bestOff = s, off
			}
		}
		if rms := math.Sqrt(best / float64(max(n, 400)/7)); rms > 2500 || bestOff < -12 || bestOff > 12 {
			t.Fatalf("at %v: another sound (rms %v, %d samples off)", c.at, rms, bestOff)
		}
	}
	// not an m4a, and broken ones: an error, never a crash
	good, _ := os.ReadFile(src)
	for _, b := range [][]byte{{}, []byte("nonsense nonsense nonsense"), good[:100], append(append([]byte{}, good[:900]...), bytes.Repeat([]byte{0xff}, 4000)...)} {
		os.WriteFile(filepath.Join(dir, "b.m4a"), b, 0o644)
		tape := NewTape()
		if err := tape.Load(context.Background(), web.URL+"/b.m4a", 0, 3600); err == nil {
			t.Fatalf("%d bytes were taken for sound", len(b))
		}
	}
}

func FuzzHead(f *testing.F) {
	f.Add(bytes.Repeat([]byte{0, 0, 0, 8}, 9))
	f.Fuzz(func(t *testing.T, b []byte) {
		tape := NewTape()
		tape.parseHead(b)
		tape.dDur, tape.dSize = 1, 1
		tape.parseFragment(b)
	})
}

/* ---------------- a car ---------------- */

type carRig struct {
	*rig
	t    *testing.T
	fake string
	nft  *fakeNft
}

type fakeNft struct {
	mu    sync.Mutex
	rules map[int]string
	n     int
}

func (f *fakeNft) run(a ...string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case a[0] == "-a":
		s := "table ip filter {\n chain input {\n"
		for h, r := range f.rules {
			s += "  " + r + " # handle " + strconv.Itoa(h) + "\n"
		}
		return s, nil
	case a[0] == "insert":
		f.n++
		f.rules[f.n] = strings.Join(a[5:], " ")
	case a[0] == "delete":
		h, _ := strconv.Atoi(a[len(a)-1])
		delete(f.rules, h)
	}
	return "", nil
}
func (f *fakeNft) list() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	s := ""
	for _, r := range f.rules {
		s += r + "\n"
	}
	return s
}

func newCarRig(t *testing.T, id8 bool, how map[string]any) *carRig {
	r := newRig(t, "http://127.0.0.1:1")
	root := filepath.Join(r.dir, "root")
	gen := filepath.Join(root, "usr/lib/oap-mainapp/src-gen")
	files := map[string]string{"org_genivi_am_commandinterface_CommandControl.json": `{"instances":["1"]}`,
		"de_bmw_infotainment_entertainment_mediaplayer_MediaPlayer.json": `{"instances":["OapGenericMedia"]}`}
	if id8 {
		gen = filepath.Join(root, "usr/lib/oap-mainapp21/src-gen/someip")
		files = map[string]string{"de_bmw_DynamicMediaPlayer.json": `{"instances":{"DynamicMediaPlayerMedia":{},"DynamicMediaPlayerTempMedia":{},"DynamicMediaPlayerTempLumMedia":{},"DynamicMediaPlayerSpeech":{}}}`,
			"org_genivi_am_commandinterface_CommandControl.json": `{"instances":["1"],"broadcasts":{"volumeChanged":{},"mainSinkSoundPropertyChanged":{},"sinkMuteStateChanged":{}}}`}
	}
	os.MkdirAll(gen, 0o755)
	for n, b := range files {
		os.WriteFile(filepath.Join(gen, n), []byte(b), 0o644)
	}
	here, _ := os.Getwd()
	node := os.Getenv("KK_NODE")
	if node == "" {
		node, _ = exec.LookPath("node")
	}
	c := &carRig{rig: r, t: t, fake: filepath.Join(r.dir, "car.json"), nft: &fakeNft{rules: map[int]string{9: `tcp dport 22 accept comment "the unit's"`}}}
	t.Setenv("KK_CARSOUND_ROOT", root)
	t.Setenv("KK_CARSOUND_SOMEIP", filepath.Join(here, "../../tests/fakecar.js"))
	t.Setenv("KK_CARSOUND_FAKE", c.fake)
	t.Setenv("KK_CARSOUND_TIMES", `{"start":700,"connect":1500,"settle":0,"quiet":200,"volume":300}`)
	os.Symlink(filepath.Join(here, "../tool/carsound.js"), filepath.Join(r.dir, "carsound.js"))
	c.behave(how)
	r.cfg.Socket = filepath.Join(r.dir, "tubed.sock")
	r.cfg.Node, r.cfg.Media = node, filepath.Join(r.dir, "media")
	os.Mkdir(r.cfg.Media, 0o755)
	in, win := io.Pipe()
	rout, out := io.Pipe()
	done := make(chan bool)
	go func() { rootSide(r.cfg, in, out, c.nft.run); out.Close(); close(done) }()
	r.p.car = NewCar(win, rout, r.cfg.Media)
	t.Cleanup(func() { r.p.Stop(); win.Close(); <-done })
	return c
}
func (c *carRig) behave(how map[string]any) {
	b, _ := json.Marshal(how)
	os.WriteFile(c.fake+".new", b, 0o644)
	os.Rename(c.fake+".new", c.fake)
}

type carNote struct {
	T     int64          `json:"t"`
	Inst  string         `json:"inst"`
	M     string         `json:"m"`
	A     map[string]any `json:"a"`
	Plays string         `json:"plays"`
	Ms    float64        `json:"ms"`
	End   string         `json:"end"`
}

func (c *carRig) notes() (l []carNote) {
	b, _ := os.ReadFile(c.fake + ".log")
	for _, x := range strings.Split(string(b), "\n") {
		var n carNote
		if json.Unmarshal([]byte(x), &n) == nil {
			l = append(l, n)
		}
	}
	return
}
func (c *carRig) plays() (l []carNote) {
	for _, n := range c.notes() {
		if n.Plays != "" {
			l = append(l, n)
		}
	}
	return
}
func (c *carRig) asked(m string) (k int) {
	for _, n := range c.notes() {
		if n.M == m {
			k++
		}
	}
	return
}
func (c *carRig) park() {
	go func() {
		for i := 0; i < 600 && c.t.Context().Err() == nil; i++ {
			c.gate.Beat(true, true)
			time.Sleep(200 * time.Millisecond)
		}
	}()
}
func (c *carRig) playing() {
	c.t.Helper()
	until(c.t, "playing in the car", 25*time.Second, func() bool { s := c.p.Snapshot(); return s.State == Playing && s.Car && s.Pos > 0 })
}

// inStep: the clock is where the car's player is.
func (c *carRig) inStep(from float64) {
	c.t.Helper()
	l := c.plays()
	n := l[len(l)-1]
	car, us := from+float64(time.Now().UnixMilli()-n.T)/1000, c.p.clock.Pos()
	if math.Abs(car-us) > 0.15 {
		c.t.Fatalf("the car is at %.2f, the pictures at %.2f", car, us)
	}
}

func TestCarTakesTheSoundByItself(t *testing.T) {
	c := newCarRig(t, true, nil)
	c.park()
	c.p.Open(Item{ID: "AAAAAAAAAA1", Title: "One"})
	c.playing()
	if c.sound() != "car" {
		t.Fatal(c.sound())
	}
	time.Sleep(1500 * time.Millisecond)
	c.inStep(0)
	until(t, "a picture", 5*time.Second, c.picture)
	if n := c.plays()[0]; n.Inst != "DynamicMediaPlayerTempMedia" || math.Abs(n.Ms-20000) > 100 {
		t.Fatal(n)
	}
	if c.pcmSize() != 0 {
		t.Fatal("the sound came out twice")
	}
	// pause, and on from the same place
	c.p.Play(false)
	at := c.p.clock.Pos()
	until(t, "silence", 3*time.Second, func() bool { return c.asked("sendButtonEventDirect") >= 2 })
	time.Sleep(300 * time.Millisecond)
	if s := c.p.Snapshot(); s.State != Paused || math.Abs(s.Pos-at) > 0.05 {
		t.Fatal(s.State, s.Pos, at)
	}
	c.p.Play(true)
	c.playing()
	time.Sleep(700 * time.Millisecond)
	if n := c.plays(); len(n) != 2 || math.Abs(n[1].Ms-(20000-at*1000)) > 120 {
		t.Fatal(n, at)
	}
	c.inStep(at)
	// a seek, then the end; nothing comes after it: the car gets its sound back
	c.p.SetAuto(false)
	c.p.Seek(17)
	until(t, "the seek", 5*time.Second, func() bool { return len(c.plays()) == 3 })
	c.playing()
	time.Sleep(500 * time.Millisecond)
	c.inStep(17)
	until(t, "the end", 8*time.Second, func() bool { return c.p.Snapshot().State == Paused })
	until(t, "the sound given back", 3*time.Second, func() bool { return c.asked("releaseAudioFocus") == 1 })
	if c.asked("getAudioFocus") != 1 {
		t.Fatal("it took the car's sound more than once")
	}
	until(t, "no files left", 6*time.Second, func() bool { l, _ := os.ReadDir(c.cfg.Media); return len(l) == 0 })
}

func TestCarGoesOnWithTheNext(t *testing.T) {
	c := newCarRig(t, true, map[string]any{"seconds": true}) // a player that counts in seconds
	c.park()
	c.p.SetQueue([]Item{{ID: "AAAAAAAAAA1"}, {ID: "AAAAAAAAAA2"}}, 0, 16, "", "")
	c.playing()
	time.Sleep(2 * time.Second)
	c.inStep(16)
	until(t, "the second", 12*time.Second, func() bool { s := c.p.Snapshot(); return s.Index == 1 && s.State == Playing && s.Pos > 0.5 })
	c.inStep(0)
	if c.asked("getAudioFocus") != 1 {
		t.Fatal("the radio came on between two songs")
	}
}

func TestCarSecondWay(t *testing.T) {
	c := newCarRig(t, true, map[string]any{"nofocus": []string{"DynamicMediaPlayerTempMedia"}})
	c.p.Open(Item{ID: "AAAAAAAAAA1"})
	until(t, "the picture without the sound", 8*time.Second, func() bool { return c.p.Snapshot().State == Playing && c.p.car.Quiet() != "" })
	at := c.p.clock.Pos()
	until(t, "the sound another way", 20*time.Second, func() bool { return len(c.plays()) > 0 && c.p.car.Quiet() == "" })
	if n := c.plays()[0]; n.Inst != "DynamicMediaPlayerTempLumMedia" { // the one that was silent in a real car comes last
		t.Fatal(n)
	}
	time.Sleep(700 * time.Millisecond)
	if s := c.p.Snapshot(); s.Pos < at+2 || s.State != Playing {
		t.Fatal("it did not go on", s)
	}
	// off: silent, playing on, the car has its sound back; and on again
	c.p.SetSound("off")
	until(t, "off", 6*time.Second, func() bool { s := c.p.Snapshot(); return s.State == Playing && !s.Car })
	until(t, "the sound given back", 3*time.Second, func() bool { return c.asked("releaseAudioFocus") >= 1 })
	c.p.SetSound("auto")
	until(t, "on", 6*time.Second, func() bool { return len(c.plays()) == 2 && c.p.car.Quiet() == "" })
}

func TestCarAnotherItemNumber(t *testing.T) {
	c := newCarRig(t, true, map[string]any{"id": 0xF0})
	c.p.Open(Item{ID: "AAAAAAAAAA1"})
	c.playing()
	if c.sound() != "car" {
		t.Fatal(c.sound())
	}
	n := c.asked("createPlaylist")
	c.p.Seek(5)
	until(t, "the seek", 6*time.Second, func() bool { return len(c.plays()) == 2 })
	if k := c.asked("createPlaylist"); k != n+1 {
		t.Fatal("it forgot what worked", n, k)
	}
}

// The car says no: the picture is never held up, the reason is told, and the sound comes when the car gives it.
func TestCarRefusesThenGives(t *testing.T) {
	all := []string{"DynamicMediaPlayerTempMedia", "DynamicMediaPlayerMedia", "DynamicMediaPlayerTempLumMedia"}
	c := newCarRig(t, true, map[string]any{"nofocus": all})
	c.park()
	c.p.Open(Item{ID: "AAAAAAAAAA1"})
	until(t, "the picture runs", 8*time.Second, func() bool { return c.p.Snapshot().State == Playing && c.picture() })
	at, t0 := c.p.clock.Pos(), time.Now()
	time.Sleep(3 * time.Second)
	if d := c.p.clock.Pos() - at - time.Since(t0).Seconds(); math.Abs(d) > 0.3 {
		t.Fatal("the picture stood still", d)
	}
	if !strings.Contains(c.p.car.Quiet(), "NOT_ALLOWED") || c.pcmSize() != 0 {
		t.Fatal(c.p.car.Quiet(), c.pcmSize())
	}
	c.p.Play(false) // it can be paused meanwhile
	at = c.p.clock.Pos()
	time.Sleep(1500 * time.Millisecond)
	if s := c.p.Snapshot(); s.State != Paused || math.Abs(s.Pos-at) > 0.1 {
		t.Fatal(s, at)
	}
	c.behave(nil)
	c.p.Play(true)
	until(t, "the sound", 9*time.Second, func() bool { return len(c.plays()) == 1 && c.p.car.Quiet() == "" })
	time.Sleep(time.Second)
	if n := c.plays()[0]; math.Abs(n.Ms-(20000-at*1000)) > 2500 {
		t.Fatal(n, at)
	}
	c.inStep(20 - c.plays()[0].Ms/1000)
}

func TestCarDeafStartsThePicture(t *testing.T) {
	all := []string{"DynamicMediaPlayerTempMedia", "DynamicMediaPlayerMedia", "DynamicMediaPlayerTempLumMedia"}
	c := newCarRig(t, true, map[string]any{"deaf": all}) // takes everything and plays nothing
	c.park()
	c.p.Open(Item{ID: "AAAAAAAAAA1"})
	c.p.SetAuto(false)
	until(t, "the picture runs", 9*time.Second, func() bool { return c.p.Snapshot().State == Playing && c.picture() })
	until(t, "and to its end", 26*time.Second, func() bool { s := c.p.Snapshot(); return s.State == Paused && s.Pos > 19 })
}

// The car's library ends the helper at once, as in a real car (an iDrive 8, 2026-12-26).
func TestCarLibraryAborts(t *testing.T) {
	for _, how := range []string{"env", "child"} {
		t.Run(how, func(t *testing.T) {
			c := newCarRig(t, true, nil)
			here, _ := os.Getwd()
			t.Setenv("KK_CARSOUND_SOMEIP", filepath.Join(here, "../../tests/evilcar.js"))
			t.Setenv("KK_CARSOUND_EVIL", how)
			if how == "env" { // the head unit's settings reach it
				t.Setenv("CAR_SETUP", "1")
			} else { // a service of its own is the way out
				bin := t.TempDir()
				os.WriteFile(filepath.Join(bin, "systemd-run"), []byte("#!/bin/bash\ne=()\nwhile [[ $1 == --* ]]; do [[ $1 == --setenv=* ]] && e+=(\"${1#--setenv=}\"); shift; done\nenv -i \"${e[@]}\" \"$@\" >/dev/null 2>&1 </dev/null &\n"), 0o755)
				t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
			}
			c.p.Open(Item{ID: "AAAAAAAAAA1"})
			c.playing()
			until(t, "the sound", 12*time.Second, func() bool { return len(c.plays()) > 0 && c.p.car.Quiet() == "" })
			if how == "child" && !strings.Contains(c.p.car.Report(), "logic_error") {
				t.Fatal("no reason told", c.p.car.Report())
			}
			c.p.Stop()
			until(t, "the sound given back", 3*time.Second, func() bool { return c.asked("releaseAudioFocus") == 1 })
		})
	}
}

// The first minutes after the car's start: longer than any wait for an answer.
func TestCarStillStarting(t *testing.T) {
	c := newCarRig(t, true, nil)
	up := filepath.Join(c.dir, "uptime")
	os.WriteFile(up, []byte("100.0 1"), 0o644)
	t.Setenv("KK_CARSOUND_UPTIME", up)
	t.Setenv("KK_CARSOUND_TIMES", `{"start":700,"connect":1500,"settle":150,"quiet":200}`)
	c.p.Open(Item{ID: "AAAAAAAAAA1"})
	until(t, "the picture runs", 9*time.Second, func() bool { return c.p.Snapshot().State == Playing })
	if q := c.p.car.Quiet(); !strings.Contains(q, "just started") {
		t.Fatal(q)
	}
	os.WriteFile(up, []byte("151.0 1"), 0o644)
	until(t, "the sound", 5*time.Second, func() bool { return len(c.plays()) == 1 && c.p.car.Quiet() == "" })
}

func TestDriverTurnsToTheRadio(t *testing.T) {
	c := newCarRig(t, true, nil)
	c.p.Open(Item{ID: "AAAAAAAAAA1"})
	c.playing()
	time.Sleep(4500 * time.Millisecond)
	os.WriteFile(c.fake+".radio", nil, 0o644)
	until(t, "the video waits", 4*time.Second, func() bool { return c.p.Snapshot().State == Paused })
	at := c.p.clock.Pos()
	time.Sleep(1200 * time.Millisecond)
	if c.asked("getAudioFocus") != 1 {
		t.Fatal("it took the sound back from the driver")
	}
	c.p.Play(true) // and it is asked for again when the video is
	c.playing()
	time.Sleep(400 * time.Millisecond)
	c.inStep(at)
	if c.asked("getAudioFocus") != 2 {
		t.Fatal(c.asked("getAudioFocus"))
	}
}

// CarPlay or Bluetooth plays, a video starts, and the other one wants the sound right back.
func TestVideoOverridesOtherSound(t *testing.T) {
	c := newCarRig(t, true, nil)
	c.p.Open(Item{ID: "AAAAAAAAAA1"})
	c.playing()
	for i := 1; i <= 2; i++ {
		time.Sleep(700 * time.Millisecond)
		os.WriteFile(c.fake+".radio", nil, 0o644)
		until(t, "the sound taken back", 5*time.Second, func() bool { return len(c.plays()) == 1+i })
		c.playing()
		if s := c.p.Snapshot(); !c.p.want || s.Pos < 0.6*float64(i) {
			t.Fatal("not where it was", s)
		}
	}
	time.Sleep(4500 * time.Millisecond) // it stays: from here on it is a person's choice
	os.WriteFile(c.fake+".radio", nil, 0o644)
	until(t, "the video waits", 4*time.Second, func() bool { return c.p.Snapshot().State == Paused })
	time.Sleep(time.Second)
	if len(c.plays()) != 3 {
		t.Fatal("it took the sound from the driver")
	}
}

// The volume knob: shown on the screen, whatever else goes on.
func TestVolumeKnob(t *testing.T) {
	c := newCarRig(t, true, nil)
	got := make(chan [2]int, 9)
	c.p.car.mu.Lock()
	c.p.car.knob = func(v int, muted bool) { got <- [2]int{v, map[bool]int{true: 1}[muted]} }
	c.p.car.mu.Unlock()
	c.p.car.Warm()
	turn := func(event, body string, want ...int) {
		t.Helper()
		os.WriteFile(c.fake+".v", []byte(`{"event":"`+event+`","body":`+body+`}`), 0o644)
		os.Rename(c.fake+".v", c.fake+".volume")
		select {
		case g := <-got:
			if len(want) == 0 || g != [2]int{want[0], want[1]} {
				t.Fatal(event, body, g)
			}
		case <-time.After(3 * time.Second):
			if len(want) > 0 {
				t.Fatal("nothing for", event, body)
			}
		}
	}
	turn("volumeChanged", `{"sinkID":1,"volume":30}`, 50, 0)
	turn("mainSinkSoundPropertyChanged", `{"sinkID":1,"soundProperty":{"type":44,"value":42}}`, 42, 0)
	turn("sinkMuteStateChanged", `{"sinkID":1,"muteState":"MS_MUTED"}`, 42, 1)
	turn("sinkMuteStateChanged", `{"sinkID":1,"muteState":"MS_UNMUTED"}`, 42, 0)
	turn("mainSinkSoundPropertyChanged", `{"sinkID":1024,"soundProperty":{"type":44,"value":9}}`)
	c.p.Open(Item{ID: "AAAAAAAAAA1"})
	c.playing()
}

func TestCarHelperDies(t *testing.T) {
	c := newCarRig(t, true, nil)
	c.p.Open(Item{ID: "AAAAAAAAAA1"})
	c.playing()
	time.Sleep(500 * time.Millisecond)
	c.behave(map[string]any{"die": true})
	c.p.Seek(6)
	time.Sleep(1500 * time.Millisecond)
	c.behave(nil)
	until(t, "it plays again", 15*time.Second, func() bool { s := c.p.Snapshot(); return s.State == Playing && s.Car && s.Pos > 6.3 })
	c.behave(map[string]any{"die": true}) // for good: the picture goes on without it
	c.p.Seek(3)
	until(t, "the picture", 9*time.Second, func() bool { s := c.p.Snapshot(); return s.State == Playing && s.Pos > 4 && c.p.car.Quiet() != "" })
}

func TestCarSkippingFast(t *testing.T) {
	c := newCarRig(t, true, nil)
	c.p.SetQueue([]Item{{ID: "AAAAAAAAAA1"}, {ID: "AAAAAAAAAA2"}, {ID: "AAAAAAAAAA3"}, {ID: "AAAAAAAAAA4"}}, 0, 0, "", "")
	for i := 0; i < 3; i++ {
		time.Sleep(time.Duration(150*i) * time.Millisecond)
		c.p.Next()
	}
	for _, at := range []float64{3, 9, 5} {
		c.p.Seek(at)
		time.Sleep(60 * time.Millisecond)
	}
	c.p.Play(false)
	c.p.Play(true)
	until(t, "the last seek of the last video", 10*time.Second, func() bool { s := c.p.Snapshot(); return s.Index == 3 && s.State == Playing && s.Pos > 6 })
	c.inStep(5)
	c.p.Stop()
	until(t, "the sound given back", 3*time.Second, func() bool { return c.asked("releaseAudioFocus") == 1 })
}

func TestOldCar(t *testing.T) { // iDrive 7
	c := newCarRig(t, false, nil)
	c.p.Open(Item{ID: "AAAAAAAAAA1"})
	c.playing()
	time.Sleep(time.Second)
	c.inStep(0)
	c.p.Play(false)
	until(t, "paused", 3*time.Second, func() bool { return c.asked("sendButtonEvent") == 1 })
	c.p.Play(true)
	c.playing()
	c.p.Stop()
	until(t, "disconnected", 3*time.Second, func() bool { return c.asked("disconnect") == 1 })
}

/* ---------------- the phone page ---------------- */

func TestPhonePage(t *testing.T) {
	c := newCarRig(t, true, nil)
	lease, up := filepath.Join(c.dir, "lease.json"), filepath.Join(c.dir, "up.json")
	os.WriteFile(lease, []byte(`{"ip":"127.0.0.9","router":"127.0.0.1","interface":"wlan0","dns":["127.0.0.1"]}`), 0o644)
	os.WriteFile(up, []byte(`{"device":{"kind":"wifi"},"pagePort":8470}`), 0o644)
	c.cfg.Lease, c.cfg.Uplink, c.cfg.CarWifi = lease, up, "none0"
	c.page = NewPage(c.Server, c.cfg, "", false, c.p.car.Doors)
	c.page.sync(false)
	if len(c.page.said()["urls"].([]string)) != 0 {
		t.Fatal("it is on without being asked for")
	}
	c.page.Want()
	urls := c.page.said()["urls"].([]string)
	if len(urls) != 1 || !strings.HasPrefix(urls[0], "http://127.0.0.9:8470/#") {
		t.Fatal(urls)
	}
	until(t, "a way in", 2*time.Second, func() bool {
		return strings.Contains(c.nft.list(), `iifname "wlan0" ip saddr 127.0.0.1 ip daddr 127.0.0.9 tcp dport 8470 accept`)
	})
	base, key, _ := strings.Cut(urls[0], "#")
	ask := func(method, path, k, body string) (int, map[string]any) {
		q, _ := http.NewRequest(method, base+path, strings.NewReader(body))
		if k != "" {
			q.Header.Set("Authorization", "Bearer "+k)
		}
		res, err := http.DefaultTransport.RoundTrip(q)
		if err != nil {
			return 0, nil
		}
		defer res.Body.Close()
		m := map[string]any{}
		json.NewDecoder(res.Body).Decode(&m)
		return res.StatusCode, m
	}
	if n, _ := ask("GET", "", "", ""); n != 200 {
		t.Fatal(n)
	}
	for _, k := range []string{"", "x", strings.Repeat("0", 32), key[:31]} {
		if n, _ := ask("GET", "api/state", k, ""); n != 401 {
			t.Fatal("let in with", k)
		}
		if n, _ := ask("POST", "api/do", k, `{"op":"open","item":{"id":"AAAAAAAAAA1"}}`); n != 401 {
			t.Fatal("let in with", k)
		}
	}
	if c.p.Snapshot().State != Idle {
		t.Fatal("a stranger started a video")
	}
	if n, m := ask("GET", "api/search?q=hello", key, ""); n != 200 || len(m["items"].([]any)) != 9 {
		t.Fatal(n, m)
	}
	ask("POST", "api/do", key, `{"op":"open","item":{"id":"AAAAAAAAAA1","title":"One"}}`)
	c.playing()
	if _, m := ask("GET", "api/state", key, ""); m["p"].(map[string]any)["state"] != "playing" || len(m["queue"].([]any)) != 1 {
		t.Fatal(m)
	}
	ask("POST", "api/do", key, `{"op":"set","sound":"off"}`) // not the phone's business
	if c.p.car.want != "auto" {
		t.Fatal("the phone changed a setting")
	}
	ask("POST", "api/do", key, `{"op":"pause"}`)
	if c.p.Snapshot().State != Paused {
		t.Fatal(c.p.Snapshot().State)
	}
	c.page.Renew()
	if n, _ := ask("GET", "api/state", key, ""); n != 401 {
		t.Fatal("the old code still works", n)
	}
	c.page.sync(false)
	until(t, "closed", 2*time.Second, func() bool { return !strings.Contains(c.nft.list(), "8470") })
	if !strings.Contains(c.nft.list(), "the unit's") {
		t.Fatal("a rule of the unit's was removed")
	}
	if n, _ := ask("GET", "", "", ""); n != 0 {
		t.Fatal("it still answers")
	}
}

func TestDoorsAreNarrow(t *testing.T) {
	f := &fakeNft{rules: map[int]string{}}
	d := &Doors{nft: f.run}
	d.Set([]Door{{Iface: "wlan0", To: "1.2.3.4", Port: 22}, {Iface: `x" accept; "`, To: "1.2.3.4", Port: 8470}, {Iface: "wlan0", To: "", Port: 8470}, {Iface: "wlan0", From: "0.0.0.0/0", To: "1.2.3.4", Port: 8470}})
	if l := f.list(); l != "" {
		t.Fatal(l)
	}
	d.Set([]Door{{Iface: "wlan0", From: "1.2.3.1", To: "1.2.3.4", Port: 8470}})
	d.Check()
	if len(f.rules) != 1 {
		t.Fatal(f.rules)
	}
	f.rules = map[int]string{} // the unit loaded its rules anew
	d.Check()
	if len(f.rules) != 1 {
		t.Fatal("not put back")
	}
}

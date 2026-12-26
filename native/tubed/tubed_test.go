package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestGateFailsClosed(t *testing.T) {
	now := time.Unix(1000, 0)
	g := NewGate()
	g.now = func() time.Time { return now }
	if g.Open() || g.Parked() {
		t.Fatal("open before the app said anything")
	}
	g.Beat(true, true)
	if !g.Open() {
		t.Fatal("closed while viewing")
	}
	now = now.Add(gateTTL)
	if g.Open() || g.Parked() {
		t.Fatal("still open after the app went quiet")
	}
	g.Beat(false, true)
	if !g.Open() || !g.Parked() {
		t.Fatal("should stay open in motion while viewing")
	}
	g.Beat(true, false)
	if g.Open() || !g.Parked() {
		t.Fatal("pictures decoded with nobody on the page")
	}
	g.Close()
	if g.Open() || g.Parked() {
		t.Fatal("still open after socket closed")
	}
}

func testFrames(t *testing.T, name string, w, h int) *Frames {
	f := filepath.Join(t.TempDir(), name)
	if err := createFrames(f, w, h, -1); err != nil {
		t.Fatal(err)
	}
	fr, err := openFrames(f)
	if err != nil {
		t.Fatal(err)
	}
	return fr
}

func TestBlankLeavesNoPicture(t *testing.T) {
	fr := testFrames(t, "f", 64, 64)
	for i := 0; i < 5; i++ {
		fr.Put(bytes.Repeat([]byte{200}, frameBytes(64, 64)), 64, 64)
	}
	fr.Blank()
	n := frameBytes(64, 64)
	at := 64 + int(fr.head[5])*n
	if bytes.IndexByte(fr.m[at:at+n], 200) >= 0 {
		t.Fatal("a picture still shows")
	}
	if fr.head[2] != 64 || fr.head[0] != 0x4656474d {
		t.Fatal("bad header")
	}
	seq := fr.head[4]
	fr.Blank()
	if fr.head[4] != seq {
		t.Fatal("black written again")
	}
}

func TestStreamsChunksAndNewAddress(t *testing.T) {
	data := make([]byte, 100000)
	for i := range data {
		data[i] = byte(i * 7)
	}
	var reqs atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reqs.Add(1)
		if r.URL.Path == "/old" {
			w.WriteHeader(403)
			return
		}
		if r.Header.Get("X-Test") != "1" {
			w.WriteHeader(400)
			return
		}
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(data))
	}))
	defer up.Close()
	s, err := NewStreams(NewNet("/nonexistent"))
	if err != nil {
		t.Fatal(err)
	}
	s.chunk = 30000
	h := map[string]string{"X-Test": "1"}
	s.refresh = func(ctx context.Context, id string) (*Resolved, error) {
		return &Resolved{Video: &Stream{URL: up.URL + "/new", Headers: h}}, nil
	}
	u := s.Add("x", false, &Stream{URL: up.URL + "/old", Headers: h})
	s.m[strings.TrimPrefix(u, s.base)].fresh = time.Now().Add(-time.Hour)
	for _, from := range []int{0, 45678} {
		req, _ := http.NewRequest("GET", u, nil)
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", from))
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(res.Body)
		if !bytes.Equal(b, data[from:]) {
			t.Fatalf("from %d: %d bytes, want %d", from, len(b), len(data)-from)
		}
	}
	if n := reqs.Load(); n > 1+4+1 { // a second reader finds what the first one read
		t.Fatalf("%d requests", n)
	}
	if res, _ := http.Get(s.base + "guess"); res.StatusCode != 404 {
		t.Fatal("served without the token")
	}
}

func TestProxyIsForTheInternetOnly(t *testing.T) {
	n := NewNet("/nonexistent")
	p, err := n.StartProxy()
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(p)
	ask := func(auth, target string) string {
		c, err := net.Dial("tcp", u.Host)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		fmt.Fprintf(c, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n%s\r\n", target, target, auth)
		b := make([]byte, 64)
		k, _ := c.Read(b)
		return strings.SplitN(string(b[:k]), " ", 3)[1]
	}
	pw, _ := u.User.Password()
	auth := "Proxy-Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte("kk:"+pw)) + "\r\n"
	if c := ask("", "example.com:443"); c != "407" {
		t.Fatal("no password:", c)
	}
	if c := ask(auth, "example.com:22"); c != "403" {
		t.Fatal("port 22:", c)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:443")
	if err != nil {
		t.Skip("port 443 not free")
	}
	defer ln.Close()
	if c := ask(auth, "127.0.0.1:443"); c != "403" {
		t.Fatal("loopback:", c)
	}
}

/* ---------------- the whole player with a test clip ---------------- */

const fakeWorker = `import json,sys
for l in sys.stdin:
    r=json.loads(l)
    a={'n':r['n_'],'ok':True}
    if r['op']=='resolve':
        if r['id']=='refusedvide': a={'n':r['n_'],'ok':False,'error':'YouTube asks this connection to sign in. Try'}
        elif r['id']=='onceonceonc' and not globals().get('seen'): seen=1; a={'n':r['n_'],'ok':False,'error':'YouTube asks this connection to sign in. Try'}
        elif r['id']=='awayawayawa' and globals().get('off',0)<3: off=globals().get('off',0)+1; a={'n':r['n_'],'ok':False,'error':'YouTube cannot be reached. Check the internet connection'}
        elif r['id']=='slowslowslo': import time; time.sleep(30)
        elif r['id']=='waitwaitwai': import time; time.sleep(1); a.update(id=r['id'],title='W',duration=20)
        elif r['id']=='brokenvideo': a={'n':r['n_'],'ok':False,'error':'Video unavailable'}
        elif r['id'].startswith('ladder'):
            s=lambda p,**k: dict(url='%[1]s/'+p,headers={},size=0,acodec='mp4a',**k)
            v=[s('n%%d.mp4'%%h,w=w,h=h,fps=30,vcodec='avc1',rate=b,format=str(h)) for w,h,b in ((1920,1080,5200),(1280,720,2600),(854,480,1100),(426,240,350))]
            a.update(id=r['id'],title='Ladder',channel='Test',duration=60,video=v[0],lower=v[1:],audio=s('long.m4a'))
        else:
            s=lambda p,**k: dict(url='%[1]s/'+p,headers={},size=0,vcodec='avc1',acodec='mp4a',**k)
            a.update(id=r['id'],title='Clip '+r['id'],channel='Test',duration=20,video=s('v.mp4',w=640,h=360,fps=30),audio=s('a.m4a'))
    else: a['items']=[dict(id='AAAAAAAAAA%%d'%%i,title='Hit %%d'%%i,channel='C',duration=60) for i in range(9)]
    print(json.dumps(a),flush=True)
`

type rig struct {
	*Server
	dir string
	pcm string
}

func newRig(t *testing.T, lounge string) *rig {
	ff := os.Getenv("KK_FFMPEG")
	if ff == "" {
		t.Skip("KK_FFMPEG not set")
	}
	dir := t.TempDir()
	run := func(a ...string) {
		if b, err := exec.Command("ffmpeg", append([]string{"-loglevel", "error", "-y"}, a...)...).CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, b)
		}
	}
	run("-f", "lavfi", "-i", "testsrc=s=640x360:r=30:d=20", "-c:v", "libx264", "-pix_fmt", "yuv420p", "-movflags", "+frag_keyframe+empty_moov+default_base_moof+global_sidx", filepath.Join(dir, "v.mp4"))
	run("-f", "lavfi", "-i", "sine=440:d=20", "-c:a", "aac", "-f", "mp4", "-movflags", "+frag_keyframe+empty_moov+default_base_moof+global_sidx", filepath.Join(dir, "a.m4a"))
	files := http.FileServer(http.Dir(dir))
	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if f, _ := webNo.Load().(func(string) int); f != nil {
			if c := f(r.URL.Path); c != 0 {
				w.WriteHeader(c)
				return
			}
		}
		files.ServeHTTP(w, r)
	}))
	t.Cleanup(web.Close)
	os.Symlink(ff, filepath.Join(dir, "kk-ffmpeg"))
	pcm := filepath.Join(dir, "pcm")
	bin := filepath.Join(dir, "bin")
	os.Mkdir(bin, 0o755)
	os.WriteFile(filepath.Join(bin, "pacat"), []byte("#!/bin/sh\nexec cat >> "+pcm+"\n"), 0o755)
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	w := filepath.Join(dir, "w.py")
	os.WriteFile(w, []byte(fmt.Sprintf(fakeWorker, web.URL)), 0o644)
	py, _ := exec.LookPath("python3")
	cfg := defaults()
	cfg.Dir, cfg.State, cfg.Python, cfg.Lounge = dir, dir, py, lounge
	n := NewNet("/nonexistent")
	st, err := NewStreams(n)
	if err != nil {
		t.Fatal(err)
	}
	g, sink := NewGate(), NewSink()
	res := NewResolver(cfg, "")
	res.script = w
	p := NewPlayer(cfg, res, st, g, testFrames(t, "video", 1920, 1080), sink)
	l := NewLounge(cfg, n, p)
	s := &Server{cfg: cfg, net: n, p: p, l: l, res: res, find: res.another(), gate: g, sink: sink, conns: map[*conn]bool{},
		thumbs: &Thumbs{n: n, gate: g, out: testFrames(t, "sheet", sheetW, sheetH)}}
	p.Watch(s.event)
	t.Cleanup(func() { p.Stop(); res.Stop() })
	return &rig{s, dir, pcm}
}

func until(t *testing.T, what string, d time.Duration, f func() bool) {
	t.Helper()
	for end := time.Now().Add(d); time.Now().Before(end); time.Sleep(15 * time.Millisecond) {
		if f() {
			return
		}
	}
	t.Fatal("not in time: " + what)
}

func (r *rig) seq() uint32   { f := r.p.frames; f.mu.Lock(); defer f.mu.Unlock(); return f.head[4] }
func (r *rig) State() string { return r.p.Snapshot().State }
func (r *rig) picture() bool {
	f := r.p.frames
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.filled
}
func (r *rig) pcmSize() int64 {
	st, err := os.Stat(r.pcm)
	if err != nil {
		return 0
	}
	return st.Size()
}

func TestParkDriveParkAgain(t *testing.T) {
	r := newRig(t, "http://127.0.0.1:1")
	beat := func(on, view bool) func() {
		stop := make(chan struct{})
		r.gate.Beat(on, view)
		go func() {
			for {
				select {
				case <-time.After(time.Second):
					r.gate.Beat(on, view)
				case <-stop:
					return
				}
			}
		}()
		return func() { close(stop) }
	}
	stop := beat(true, true)
	r.p.Open(Item{ID: "aaaaaaaaaaa"})
	until(t, "playing", 10*time.Second, func() bool { s := r.p.Snapshot(); return s.State == Playing && s.Picture })
	a, at := r.seq(), time.Now()
	time.Sleep(2 * time.Second)
	fps := float64(r.seq()-a) / time.Since(at).Seconds()
	if fps < 24 || fps > 33 {
		t.Errorf("%.1f pictures a second, want 30", fps)
	}
	if s := r.p.Snapshot(); s.Pos < 1.8 || s.Pos > 2.8 || s.Item.Title != "Clip aaaaaaaaaaa" {
		t.Errorf("%+v", s)
	}

	// user leaves the player tab (view=false): pictures pause decoding while sound plays on
	stop()
	r.gate.Beat(false, false)
	time.Sleep(200 * time.Millisecond)
	q, pcm, pos := r.seq(), r.pcmSize(), r.p.Snapshot().Pos
	time.Sleep(1500 * time.Millisecond)
	if r.seq() != q {
		t.Error("pictures written off player tab")
	}
	if d := float64(r.pcmSize()-pcm) / (pcmRate * 4); d < 1.3 || d > 1.8 {
		t.Errorf("%.2f s of sound in 1.5 s", d)
	}
	if d := r.p.Snapshot().Pos - pos; d < 1.3 || d > 1.8 {
		t.Errorf("position moved %.2f s in 1.5 s", d)
	}

	// parked again: the picture is back where the sound is
	stop = beat(true, true)
	until(t, "the picture back", 4*time.Second, func() bool { return r.seq() > q+20 })

	// the app dies without a word: pictures end by themselves
	stop()
	time.Sleep(gateTTL + 300*time.Millisecond)
	if q = r.seq(); r.State() != Playing {
		t.Error("the sound ended with the app")
	}
	time.Sleep(300 * time.Millisecond)
	if r.seq() != q {
		t.Error("pictures without the app")
	}

	// pause and seek
	stop = beat(true, true)
	defer stop()
	until(t, "the picture back", 4*time.Second, func() bool { return r.seq() > q+20 })
	r.p.Play(false)
	pos = r.p.Snapshot().Pos
	time.Sleep(400 * time.Millisecond)
	if s := r.p.Snapshot(); s.Pos != pos || s.State != Paused {
		t.Errorf("paused: %+v", s)
	}
	r.p.Seek(17)
	until(t, "a picture after a seek while paused", 5*time.Second, func() bool { s := r.p.Snapshot(); return s.State == Paused && s.Picture && s.Pos == 17 })
	r.p.Add(Item{ID: "bbbbbbbbbbb"})
	r.p.Play(true)
	until(t, "the next video by itself", 10*time.Second, func() bool {
		s := r.p.Snapshot()
		return s.Index == 1 && s.State == Playing && s.Item.ID == "bbbbbbbbbbb"
	})
}

func TestBrokenVideoIsSkipped(t *testing.T) {
	r := newRig(t, "http://127.0.0.1:1")
	r.p.SetQueue([]Item{{ID: "brokenvideo"}, {ID: "aaaaaaaaaaa"}}, 0, 0, "", "")
	until(t, "the reason", 5*time.Second, func() bool { return r.p.Snapshot().Error == "Video unavailable" })
	until(t, "the next one", 12*time.Second, func() bool { s := r.p.Snapshot(); return s.Index == 1 && s.State == Playing })
	if r.picture() || r.p.Snapshot().Picture {
		t.Error("pictures though nobody said parked")
	}
}

/* ---------------- a phone, through a stand-in for YouTube's pairing service ---------------- */

func TestPhone(t *testing.T) {
	const secret = "a+b/c=" // base64, as YouTube's
	var mu sync.Mutex
	var got []url.Values
	events := make(chan string, 20)
	chunk := func(s string) string { return fmt.Sprintf("%d\n%s\n", len(s), s) }
	yt := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		if (r.URL.Path == "/pairing/get_pairing_code" || r.URL.Path == "/bc/bind") && r.FormValue("screenIdSecret") != secret {
			w.WriteHeader(403)
			io.WriteString(w, "<h1>Invalid or missing screen id secret.</h1>")
			return
		}
		switch r.URL.Path {
		case "/pairing/generate_screen_id":
			if r.FormValue("enable_screen_id_secret_generation") != "true" {
				t.Error("a screen without a secret")
			}
			io.WriteString(w, `{"screenId":"screen1","screenIdSecret":"`+secret+`"}`)
		case "/pairing/get_lounge_token_batch":
			io.WriteString(w, `{"screens":[{"screenId":"`+r.PostForm.Get("screen_ids")+`","loungeToken":"tok"}]}`)
		case "/pairing/get_pairing_code":
			io.WriteString(w, "123456789012")
		case "/bc/bind":
			q := r.URL.Query()
			if q.Get("loungeIdToken") != "tok" {
				w.WriteHeader(401)
				return
			}
			switch {
			case q.Get("RID") == "rpc":
				if q.Get("SID") != "sid" || q.Get("gsessionid") != "gs" {
					w.WriteHeader(400)
					return
				}
				for {
					select {
					case e := <-events:
						io.WriteString(w, chunk(e))
						w.(http.Flusher).Flush()
					case <-r.Context().Done():
						return
					}
				}
			case q.Get("SID") == "":
				io.WriteString(w, chunk(`[[0,["c","sid","",8]],[1,["S","gs"]]]`))
			default:
				mu.Lock()
				got = append(got, r.PostForm)
				mu.Unlock()
			}
		}
	}))
	defer yt.Close()
	r := newRig(t, yt.URL)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r.l.st = loungeState{Screen: "old", Secret: "no longer good", Device: "d"} // it has to make a new one by itself
	go r.l.Run(ctx)
	until(t, "link", 5*time.Second, func() bool { l, _, _ := r.l.Status(); return l })
	if c, err := r.l.Code(ctx); err != nil || c != "123456789012" {
		t.Fatal(c, err)
	}
	devs, _ := json.Marshal(`[{"name":"BMW","type":"LOUNGE_SCREEN"},{"name":"My iPhone","type":"REMOTE_CONTROL"}]`)
	events <- `[[2,["loungeStatus",{"devices":` + string(devs) + `}]]]`
	until(t, "the phone's name", 3*time.Second, func() bool { _, p, _ := r.l.Status(); return len(p) == 1 && p[0] == "My iPhone" })
	events <- `[[3,["setPlaylist",{"videoIds":"aaaaaaaaaaa,bbbbbbbbbbb","videoId":"aaaaaaaaaaa","currentIndex":"0","currentTime":"3","listId":"RQ1"}]]]`
	until(t, "playing what the phone sent", 8*time.Second, func() bool { s := r.p.Snapshot(); return s.State == Playing && s.Pos >= 3 && s.Count == 2 })
	said := func(name, key, val string) func() bool {
		return func() bool {
			mu.Lock()
			defer mu.Unlock()
			for _, f := range got {
				for k, v := range f {
					if strings.HasSuffix(k, "__sc") && v[0] == name && (key == "" || f.Get(strings.TrimSuffix(k, "_sc")+key) == val) {
						return true
					}
				}
			}
			return false
		}
	}
	until(t, "the phone told", 3*time.Second, said("nowPlaying", "videoId", "aaaaaaaaaaa"))
	until(t, "the phone told it plays", 3*time.Second, said("onStateChange", "state", "1"))
	events <- `[[4,["pause"]],[4,["next"]]]` // the second has a number already seen
	until(t, "pause", 2*time.Second, func() bool { s := r.p.Snapshot(); return s.State == Paused && s.Index == 0 })
	until(t, "the phone told it paused", 3*time.Second, said("onStateChange", "state", "2"))
	events <- `[[5,["setVolume",{"volume":"40"}]],[6,["seekTo",{"newTime":"10"}]],[7,["play"]]]`
	until(t, "seek and volume", 5*time.Second, func() bool { s := r.p.Snapshot(); return s.State == Playing && s.Pos >= 10 && s.Volume == 40 })
	if r.picture() {
		t.Error("the phone made pictures show without the app saying parked")
	}
	r.l.Forget()
	until(t, "a new screen after unlinking", 6*time.Second, func() bool { l, p, _ := r.l.Status(); return l && len(p) == 0 && r.l.st.Device != "" })
}

/* ---------------- autoplay ---------------- */

func TestAutoplay(t *testing.T) {
	r := newRig(t, "http://127.0.0.1:1")
	var asked atomic.Int32
	r.p.related = func(ctx context.Context, it Item) ([]Item, error) {
		asked.Add(1)
		return []Item{{ID: it.ID}, {ID: "livelivelil", Live: true}, {ID: "nextnextnx1"}, {ID: "nextnextnx2"}}, nil
	}
	on := func(id string, i int) func() bool {
		return func() bool { s := r.p.Snapshot(); return s.State == Playing && s.Item.ID == id && s.Index == i }
	}
	r.p.Open(Item{ID: "aaaaaaaaaaa"})
	until(t, "a next one", 10*time.Second, func() bool { s := r.p.Snapshot(); return s.State == Playing && s.More })
	if n := len(r.p.Queue()); n != 1 {
		t.Errorf("%d in the queue before the end", n)
	}
	r.p.Seek(18.5)
	until(t, "the next by itself", 10*time.Second, on("nextnextnx1", 1))
	// the phone adds a video to its list, which does not hold autoplay's: that one plays on
	r.p.UpdateQueue([]Item{{ID: "aaaaaaaaaaa"}, {ID: "bbbbbbbbbbb"}}, "L")
	if s := r.p.Snapshot(); s.Item.ID != "nextnextnx1" || s.Index != 1 || s.Count != 3 {
		t.Errorf("after the phone's list: %+v", s)
	}
	r.p.Next()
	until(t, "the phone's", 10*time.Second, on("bbbbbbbbbbb", 2))
	r.p.Next()
	until(t, "next pressed on the last", 10*time.Second, on("nextnextnx2", 3))
	r.p.SetAuto(false)
	r.p.Seek(18.5)
	until(t, "the end, autoplay off", 10*time.Second, func() bool { s := r.p.Snapshot(); return s.State == Paused && s.Index == 3 && !s.More })
}

func TestAutoplayLateAndFailing(t *testing.T) {
	r := newRig(t, "http://127.0.0.1:1")
	gate := make(chan struct{})
	r.p.related = func(ctx context.Context, it Item) ([]Item, error) {
		<-gate
		return []Item{{ID: "nextnextnx1"}, {ID: "brokenvideo"}}, nil
	}
	r.p.Open(Item{ID: "aaaaaaaaaaa"})
	until(t, "playing", 10*time.Second, func() bool { return r.p.Snapshot().State == Playing })
	r.p.Seek(18.5)
	until(t, "the end, no answer yet", 10*time.Second, func() bool { return r.p.Snapshot().State == Paused })
	close(gate)
	until(t, "the next once it is known", 10*time.Second, func() bool { s := r.p.Snapshot(); return s.State == Playing && s.Index == 1 })
}

// The sound of before a seek must not set the clock after it: the video would never reach its end.
func TestSeekKeepsItsPlace(t *testing.T) {
	r := newRig(t, "http://127.0.0.1:1")
	r.p.related = nil
	r.p.Open(Item{ID: "aaaaaaaaaaa"})
	for i := 0; i < 25; i++ {
		until(t, "playing", 10*time.Second, func() bool { return r.p.Snapshot().State == Playing })
		time.Sleep(time.Duration(i*7) * time.Millisecond)
		to := 2 + float64(i%2)*14
		r.p.Seek(to)
		until(t, "playing after the seek", 10*time.Second, func() bool { return r.p.Snapshot().State == Playing })
		if at := r.p.Snapshot().Pos; at < to-0.2 || at > to+2 {
			t.Fatalf("seek %d to %v: at %.2f", i, to, at)
		}
	}
}

// YouTube refuses the connection, not the video: the queue stays where it is, and play tries again.
func TestRefusedConnectionStays(t *testing.T) {
	was := retryAfter
	retryAfter = []time.Duration{200 * time.Millisecond, 200 * time.Millisecond}
	defer func() { retryAfter = was }()
	r := newRig(t, "http://127.0.0.1:1")
	r.p.SetQueue([]Item{{ID: "refusedvide"}, {ID: "aaaaaaaaaaa"}}, 0, 0, "", "")
	until(t, "the reason", 5*time.Second, func() bool { return r.p.Snapshot().Error == refused+". Try" })
	time.Sleep(6500 * time.Millisecond)
	if s := r.p.Snapshot(); s.Index != 0 || s.State != Failed {
		t.Errorf("%+v", s)
	}
}

func TestSearchDoesNotWaitForAVideo(t *testing.T) {
	r := newRig(t, "http://127.0.0.1:1")
	r.p.Open(Item{ID: "slowslowslo"})
	time.Sleep(300 * time.Millisecond)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if l, err := r.find.Search(ctx, "x"); err != nil || len(l) != 9 {
		t.Errorf("%d %v", len(l), err)
	}
	r.find.Stop()
}

func TestRefusedOnceThenPlays(t *testing.T) {
	r := newRig(t, "http://127.0.0.1:1")
	r.p.Open(Item{ID: "onceonceonc"})
	until(t, "it says so", 3*time.Second, func() bool { return strings.HasSuffix(r.p.Snapshot().Error, "Trying again") })
	until(t, "playing after all", 9*time.Second, func() bool { return r.p.Snapshot().State == Playing })
}

// Failures before do not count for what is chosen next, and one press on play is enough after a failure.
func TestChoosingAfterFailures(t *testing.T) {
	was := retryAfter
	retryAfter = nil
	defer func() { retryAfter = was }()
	r := newRig(t, "http://127.0.0.1:1")
	failed := func(id string) func() bool {
		return func() bool { s := r.p.Snapshot(); return s.State == Failed && s.Item != nil && s.Item.ID == id }
	}
	r.p.Open(Item{ID: "refusedvide"})
	until(t, "refused", 5*time.Second, failed("refusedvide"))
	gen := func() int { r.p.mu.Lock(); defer r.p.mu.Unlock(); return r.p.gen }
	was0 := gen()
	r.p.Toggle()
	if gen() == was0 {
		t.Error("play after a failure did nothing")
	}
	until(t, "refused again", 5*time.Second, failed("refusedvide"))
	r.p.SetQueue([]Item{{ID: "brokenvideo"}, {ID: "aaaaaaaaaaa"}}, 0, 0, "", "")
	until(t, "the broken one is skipped", 10*time.Second, func() bool { return r.p.Snapshot().Index == 1 })
}

func TestSearchAfterTheWorkerEnded(t *testing.T) {
	r := newRig(t, "http://127.0.0.1:1")
	defer r.find.Stop()
	for i := 0; i < 3; i++ {
		if l, err := r.find.Search(context.Background(), "x"); err != nil || len(l) != 9 {
			t.Fatalf("search %d: %d %v", i, len(l), err)
		}
		r.find.mu.Lock()
		r.find.cmd.Process.Kill()
		r.find.mu.Unlock()
		time.Sleep(time.Duration(i*150) * time.Millisecond)
	}
}

var webNo atomic.Value // func(path) the status the video server refuses with, 0 = it serves

func allow() { webNo.Store(func(string) int { return 0 }) }

// An address refused at first: a new one, the same video.
func TestRefusedAddress(t *testing.T) {
	defer allow()
	r := newRig(t, "http://127.0.0.1:1")
	var n atomic.Int32
	webNo.Store(func(string) int {
		if n.Add(1) <= 2 {
			return 403
		}
		return 0
	})
	r.p.SetQueue([]Item{{ID: "aaaaaaaaaaa"}, {ID: "bbbbbbbbbbb"}}, 0, 0, "", "")
	until(t, "it plays", 12*time.Second, func() bool { s := r.p.Snapshot(); return s.State == Playing && s.Pos > 1 })
	if s := r.p.Snapshot(); s.Index != 0 {
		t.Errorf("%+v", s)
	}
}

// pace serves one file as a connection does: the first 7 seconds of its 20 at once, the rest little faster than it plays.
func pace(r *rig, file string) func(string) int {
	st, err := os.Stat(filepath.Join(r.dir, file))
	if err != nil {
		panic(err)
	}
	var sent atomic.Int64
	return func(p string) int {
		if p == file && sent.Add(r.p.streams.chunk) > st.Size()*7/20 {
			time.Sleep(15 * time.Second * time.Duration(r.p.streams.chunk) / time.Duration(st.Size()))
		}
		return 0
	}
}

func watched(t *testing.T, r *rig) {
	stop := make(chan struct{})
	t.Cleanup(func() { close(stop) })
	go func() {
		for {
			r.gate.Beat(true, true)
			select {
			case <-stop:
				return
			case <-time.After(300 * time.Millisecond):
			}
		}
	}()
}

// The connection goes away in the middle: it goes on there with picture and sound, not with the next video.
func testDrop(t *testing.T, status int, away time.Duration) {
	defer allow()
	r := newRig(t, "http://127.0.0.1:1")
	r.p.streams.chunk, r.p.streams.ahead = 8<<10, 64<<10
	webNo.Store(pace(r, "/a.m4a"))
	watched(t, r)
	r.p.SetQueue([]Item{{ID: "aaaaaaaaaaa"}, {ID: "bbbbbbbbbbb"}}, 0, 0, "", "")
	until(t, "playing with a picture", 12*time.Second, func() bool { s := r.p.Snapshot(); return s.State == Playing && s.Picture && s.Pos > 2 })
	webNo.Store(func(string) int { return status })
	until(t, "it waits", 25*time.Second, func() bool { return r.p.Snapshot().State != Playing })
	at := r.p.Snapshot().Pos
	if at < 3 {
		t.Errorf("stopped at %.1f", at)
	}
	time.Sleep(away)
	allow()
	until(t, "it goes on", 30*time.Second, func() bool { s := r.p.Snapshot(); return s.State == Playing && s.Picture && s.Pos > at+0.5 })
	if s := r.p.Snapshot(); s.Index != 0 || s.Pos > at+6 {
		t.Errorf("was at %.1f, now %+v", at, s)
	}
}

// Only the picture's connection goes away: the sound plays on and the picture comes back.
func TestPictureDrop(t *testing.T) {
	defer allow()
	r := newRig(t, "http://127.0.0.1:1")
	if b, err := exec.Command("ffmpeg", "-loglevel", "error", "-y", "-f", "lavfi", "-i", "testsrc=s=640x360:r=30:d=20,noise=alls=60:allf=t", "-c:v", "libx264", "-preset", "ultrafast", "-b:v", "16M", "-g", "30", "-pix_fmt", "yuv420p",
		"-movflags", "+frag_keyframe+empty_moov+default_base_moof+global_sidx", filepath.Join(r.dir, "v.mp4")).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, b)
	}
	r.p.streams.chunk, r.p.streams.ahead = 256<<10, 1<<20
	webNo.Store(pace(r, "/v.mp4"))
	watched(t, r)
	r.p.SetQueue([]Item{{ID: "aaaaaaaaaaa"}, {ID: "bbbbbbbbbbb"}}, 0, 0, "", "")
	until(t, "playing with a picture", 15*time.Second, func() bool { s := r.p.Snapshot(); return s.State == Playing && s.Picture && s.Pos > 1 })
	webNo.Store(func(p string) int {
		if p == "/v.mp4" {
			return 500
		}
		return 0
	})
	var q uint32
	until(t, "the picture stands", 28*time.Second, func() bool { q = r.seq(); time.Sleep(900 * time.Millisecond); return r.seq() == q })
	at := r.p.Snapshot()
	if !at.Picture || !r.picture() {
		t.Error("black instead of the last picture")
	}
	allow()
	until(t, "the picture goes on", 14*time.Second, func() bool { return r.seq() > q+30 })
	if s := r.p.Snapshot(); s.Index != 0 || at.Index != 0 {
		t.Errorf("%+v %+v", at, s)
	}
}

func TestDropShort(t *testing.T)   { testDrop(t, 500, 3*time.Second) }
func TestDropLong(t *testing.T)    { testDrop(t, 500, 14*time.Second) }
func TestDropRefused(t *testing.T) { testDrop(t, 403, 300*time.Millisecond) }

// Only the picture is refused, for good: the sound alone, and no storm of requests.
func TestPictureRefused(t *testing.T) {
	defer allow()
	r := newRig(t, "http://127.0.0.1:1")
	var n atomic.Int32
	webNo.Store(func(p string) int {
		if p == "/v.mp4" {
			n.Add(1)
			return 403
		}
		return 0
	})
	r.gate.Beat(true, true)
	r.p.SetQueue([]Item{{ID: "aaaaaaaaaaa"}}, 0, 0, "", "")
	until(t, "the sound", 25*time.Second, func() bool { r.gate.Beat(true, true); s := r.p.Snapshot(); return s.State == Playing && s.Pos > 5 })
	if n.Load() > 6 {
		t.Errorf("%d requests", n.Load())
	}
}

// Without internet the queue stays where it is, for longer than a refusal is tried again.
func TestNoInternetStays(t *testing.T) {
	was := awayAfter
	awayAfter = []time.Duration{100 * time.Millisecond, 100 * time.Millisecond, 100 * time.Millisecond, 100 * time.Millisecond}
	defer func() { awayAfter = was }()
	r := newRig(t, "http://127.0.0.1:1")
	r.p.SetQueue([]Item{{ID: "awayawayawa"}, {ID: "aaaaaaaaaaa"}}, 0, 0, "", "")
	until(t, "it says so", 3*time.Second, func() bool { return r.p.Snapshot().Error == unreachable+". Trying again" })
	until(t, "playing once it is back", 9*time.Second, func() bool { s := r.p.Snapshot(); return s.State == Playing && s.Index == 0 })
}

// The video server cannot be reached when a video begins: tried again, not skipped.
func TestNoConnectionAtTheStart(t *testing.T) {
	was := awayAfter
	awayAfter = []time.Duration{200 * time.Millisecond, 200 * time.Millisecond}
	defer func() { awayAfter = was }()
	defer allow()
	r := newRig(t, "http://127.0.0.1:1")
	webNo.Store(func(string) int { panic(http.ErrAbortHandler) })
	r.p.SetQueue([]Item{{ID: "aaaaaaaaaaa"}, {ID: "bbbbbbbbbbb"}}, 0, 0, "", "")
	until(t, "it tries again", 25*time.Second, func() bool { return strings.HasSuffix(r.p.Snapshot().Error, "Trying again") })
	allow()
	until(t, "playing", 12*time.Second, func() bool { s := r.p.Snapshot(); return s.State == Playing && s.Index == 0 })
}

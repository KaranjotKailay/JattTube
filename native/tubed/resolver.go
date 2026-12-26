package main

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

type Item struct {
	ID       string  `json:"id"`
	Title    string  `json:"title"`
	Channel  string  `json:"channel"`
	Duration float64 `json:"duration"`
	Live     bool    `json:"live,omitempty"`
	auto     bool    // autoplay chose it
}

type Stream struct {
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers"`
	Size    int64             `json:"size"`
	W       int               `json:"w"`
	H       int               `json:"h"`
	FPS     float64           `json:"fps"`
	VCodec  string            `json:"vcodec"`
	ACodec  string            `json:"acodec"`
	Rate    float64           `json:"rate"` // kbit/s
	Format  string            `json:"format"`
}

type Resolved struct {
	Item
	Video *Stream   `json:"video"`
	Audio *Stream   `json:"audio"`
	Lower []*Stream `json:"lower"` // the same picture smaller, the best first
	tape  *Tape     // its sound as read for the car's player
}

// like: the stream that st was, among newly asked ones.
func (r *Resolved) like(st *Stream, audio bool) *Stream {
	if audio {
		return r.Audio
	}
	for _, n := range append([]*Stream{r.Video}, r.Lower...) {
		if n != nil && n.H == st.H && n.Format == st.Format {
			return n
		}
	}
	if st.H == 0 && st.Format == "" {
		return r.Video
	}
	return nil
}

type answer struct {
	Resolved
	OK      bool   `json:"ok"`
	Error   string `json:"error"`
	N       int    `json:"n"`
	Items   []Item `json:"items"`
	Version string `json:"version"`
}

const refused = "YouTube asks this connection to sign in" // how resolver.py begins that message
const unreachable = "YouTube cannot be reached"           // the same
const notSent = "YouTube did not send the video"

// Resolver keeps one yt-dlp worker (py/resolver.py) running and asks it one thing at a time.
type Resolver struct {
	python, script, qjs, shipped, engine, cache, ca, proxy string

	sem    chan struct{} // one request at a time
	mu     sync.Mutex
	cmd    *exec.Cmd
	in     io.WriteCloser
	out    chan answer
	n      int
	idle   *time.Timer
	verStr string
	yt     *Innertube // nil: yt-dlp alone
	left   leftover
}

// leftover is an answer that came after its asker had gone: someone skipped to the video that was being made ready.
type leftover struct {
	height int
	r      *Resolved
	at     time.Time
}

// leftFor gives the leftover for this request, once.
func (r *Resolver) leftFor(req map[string]any) *Resolved {
	r.mu.Lock()
	defer r.mu.Unlock()
	x := r.left
	if x.r == nil || req["op"] != "resolve" || req["try"] != 0 || req["id"] != x.r.ID || req["height"] != x.height || time.Since(x.at) > 5*time.Minute {
		return nil
	}
	r.left = leftover{}
	return x.r
}

func NewResolver(cfg *Config, proxy string) *Resolver {
	return &Resolver{python: cfg.Python, script: filepath.Join(cfg.Dir, "py/resolver.py"), qjs: filepath.Join(cfg.Dir, "kk-qjs"),
		shipped: filepath.Join(cfg.Dir, "engine"), engine: filepath.Join(cfg.State, "engine"), cache: filepath.Join(cfg.State, "cache"),
		ca: filepath.Join(cfg.Dir, "cacert.pem"), proxy: proxy, sem: make(chan struct{}, 1)}
}

// another is a second worker with the same parts: a search does not wait for a video that YouTube is slow to give.
func (r *Resolver) another() *Resolver {
	return &Resolver{python: r.python, script: r.script, qjs: r.qjs, shipped: r.shipped, engine: r.engine, cache: r.cache, ca: r.ca, proxy: r.proxy, yt: r.yt, sem: make(chan struct{}, 1)}
}

func wheels(dir string) []string {
	l, _ := filepath.Glob(filepath.Join(dir, "*.whl"))
	return l
}

// engineDir: the updated yt-dlp when there is one and it is newer than the one this version ships.
func (r *Resolver) engineDir() string {
	a, b := engineVersion(r.engine), engineVersion(r.shipped)
	if a != "" && a > b {
		return r.engine
	}
	return r.shipped
}

var wheelVer = regexp.MustCompile(`yt_dlp-([0-9.]+)-`)

func engineVersion(dir string) string {
	for _, w := range wheels(dir) {
		if m := wheelVer.FindStringSubmatch(filepath.Base(w)); m != nil {
			p := strings.Split(m[1], ".")
			for i := range p {
				p[i] = fmt.Sprintf("%06s", p[i])
			}
			return strings.Join(p, ".")
		}
	}
	return ""
}

func (r *Resolver) start(dir string) error {
	c := exec.Command(r.python, "-u", r.script)
	c.Env = []string{"PYTHONPATH=" + strings.Join(wheels(dir), ":"), "PYTHONNOUSERSITE=1", "PYTHONDONTWRITEBYTECODE=1",
		"SSL_CERT_FILE=" + r.ca, "HOME=" + r.cache, "TMPDIR=" + r.cache, "LANG=C.UTF-8", "PATH=/usr/bin:/bin"}
	c.Stderr = logWriter("resolver: ")
	in, err := c.StdinPipe()
	if err != nil {
		return err
	}
	op, err := c.StdoutPipe()
	if err != nil {
		return err
	}
	if err = c.Start(); err != nil {
		return err
	}
	ch := make(chan answer, 1)
	go func() {
		sc := bufio.NewScanner(op)
		sc.Buffer(make([]byte, 64<<10), 8<<20)
		for sc.Scan() {
			var a answer
			if json.Unmarshal(sc.Bytes(), &a) == nil {
				ch <- a
			}
		}
		c.Wait()
		close(ch)
	}()
	r.cmd, r.in, r.out = c, in, ch
	return nil
}

func (r *Resolver) stopLocked() {
	if r.cmd != nil {
		r.in.Close()
		r.cmd.Process.Kill()
		go func(ch chan answer) { // the reader ends
			for range ch {
			}
		}(r.out)
		r.cmd = nil
	}
}
func (r *Resolver) Stop() { r.mu.Lock(); defer r.mu.Unlock(); r.stopLocked() }

func (r *Resolver) ask(ctx context.Context, req map[string]any) (answer, error) {
	select {
	case r.sem <- struct{}{}:
	case <-ctx.Done():
		return answer{}, ctx.Err()
	}
	if x := r.leftFor(req); x != nil {
		<-r.sem
		return answer{Resolved: *x, OK: true}, nil
	}
	type said struct {
		a   answer
		err error
	}
	ch := make(chan said, 1)
	go func() { // whoever asked may go: the worker still gets its moment to finish, as a new one takes seconds to start
		defer func() { <-r.sem }()
		a, err := r.once(ctx, req)
		if errors.Is(err, errStopped) && ctx.Err() == nil { // ended since the last request (the unit short of memory): a new one
			log.Printf("resolver: the worker ended, starting it again")
			a, err = r.once(ctx, req)
		}
		if h, ok := req["height"].(int); ok && err == nil && ctx.Err() != nil && req["try"] == 0 {
			r.mu.Lock()
			r.left = leftover{h, &a.Resolved, time.Now()}
			r.mu.Unlock()
		}
		ch <- said{a, err}
	}()
	select {
	case x := <-ch:
		return x.a, x.err
	case <-ctx.Done():
		return answer{}, ctx.Err()
	}
}

var errStopped = errors.New("the YouTube worker stopped")

func (r *Resolver) once(ctx context.Context, req map[string]any) (answer, error) {
	r.mu.Lock()
	if r.idle != nil {
		r.idle.Stop()
	}
	if r.cmd == nil {
		if err := r.start(r.engineDir()); err != nil {
			r.mu.Unlock()
			return answer{}, fmt.Errorf("the YouTube worker does not start: %w", err)
		}
	}
	r.n++
	n := r.n
	req["n_"], req["proxy"], req["qjs"], req["cache"] = n, r.proxy, r.qjs, r.cache
	b, _ := json.Marshal(req)
	_, err := r.in.Write(append(b, '\n'))
	out := r.out
	r.mu.Unlock()
	fail := func(e error) (answer, error) { r.mu.Lock(); r.stopLocked(); r.mu.Unlock(); return answer{}, e }
	if err != nil {
		return fail(errStopped)
	}
	t := time.NewTimer(75 * time.Second)
	defer t.Stop()
	left := ctx.Done()
	for {
		select {
		case a, ok := <-out:
			if !ok {
				return fail(errStopped)
			}
			if a.N != n {
				continue
			}
			r.mu.Lock()
			r.idle = time.AfterFunc(10*time.Minute, r.Stop) // its memory back when nothing plays
			r.mu.Unlock()
			if !a.OK {
				return a, errors.New(a.Error)
			}
			return a, nil
		case <-left:
			left = nil
			t.Reset(3 * time.Second)
		case <-t.C:
			if ctx.Err() != nil {
				return fail(ctx.Err())
			}
			return fail(errors.New("YouTube did not answer in time"))
		}
	}
}

// Warm starts the worker, which takes seconds on the head unit, before it is needed.
func (r *Resolver) Warm() {
	r.mu.Lock()
	up := r.cmd != nil
	r.mu.Unlock()
	if !up {
		r.ask(context.Background(), map[string]any{"op": "version"})
	}
}

func (r *Resolver) Resolve(ctx context.Context, id string, height, try int) (*Resolved, error) {
	q := map[string]any{"op": "resolve", "id": id, "height": height, "try": try}
	if r.yt != nil {
		q["visitor"] = r.yt.Visitor(ctx, try > 0)
	}
	a, err := r.ask(ctx, q)
	if err != nil {
		return nil, err
	}
	return &a.Resolved, nil
}
func (r *Resolver) Search(ctx context.Context, q string) ([]Item, error) {
	a, err := r.ask(ctx, map[string]any{"op": "search", "q": q, "n": 28})
	return a.Items, err
}

// Related: what to play after it, for autoplay.
func (r *Resolver) Related(ctx context.Context, it Item) ([]Item, error) {
	if r.yt != nil {
		if l, err := r.yt.Mix(ctx, it.ID); err == nil {
			return l, nil
		}
	}
	q := it.Channel
	if q == "" {
		q = it.Title
	}
	a, err := r.ask(ctx, map[string]any{"op": "related", "id": it.ID, "q": q})
	return a.Items, err
}
func (r *Resolver) Version() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if m := wheelVer.FindStringSubmatch(strings.Join(wheels(r.engineDir()), " ")); m != nil {
		return m[1]
	}
	return "?"
}

// Update downloads the newest yt-dlp and the matching yt-dlp-ejs from PyPI, checks their sha256, tries them, and
// only then uses them. YouTube changes often; this keeps the player working without a new release of the app.
func (r *Resolver) Update(ctx context.Context, hc *http.Client) (string, error) {
	type pypi struct {
		Info struct {
			Version  string   `json:"version"`
			Requires []string `json:"requires_dist"`
		} `json:"info"`
		URLs []struct {
			Filename string `json:"filename"`
			URL      string `json:"url"`
			Size     int64  `json:"size"`
			Digests  struct {
				SHA256 string `json:"sha256"`
			} `json:"digests"`
		} `json:"urls"`
	}
	get := func(u string) (p pypi, err error) {
		b, err := fetch(ctx, hc, u, 8<<20)
		if err == nil {
			err = json.Unmarshal(b, &p)
		}
		return
	}
	main, err := get("https://pypi.org/pypi/yt-dlp/json")
	if err != nil {
		return "", err
	}
	if main.Info.Version == r.Version() {
		return main.Info.Version, nil
	}
	list := []pypi{main}
	ejs := regexp.MustCompile(`^yt-dlp-ejs\s*==\s*([0-9.]+)`)
	for _, q := range main.Info.Requires {
		if m := ejs.FindStringSubmatch(q); m != nil {
			p, err := get("https://pypi.org/pypi/yt-dlp-ejs/" + m[1] + "/json")
			if err != nil {
				return "", err
			}
			list = append(list, p)
			break
		}
	}
	if len(list) != 2 {
		return "", errors.New("the new yt-dlp names no yt-dlp-ejs")
	}
	tmp := r.engine + ".new"
	os.RemoveAll(tmp)
	if err := os.MkdirAll(tmp, 0o755); err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	for _, p := range list {
		ok := false
		for _, u := range p.URLs {
			if !strings.HasSuffix(u.Filename, "-py3-none-any.whl") || filepath.Base(u.Filename) != u.Filename {
				continue
			}
			b, err := fetch(ctx, hc, u.URL, 32<<20)
			if err != nil {
				return "", err
			}
			s := sha256.Sum256(b)
			if hex.EncodeToString(s[:]) != u.Digests.SHA256 {
				return "", errors.New(u.Filename + ": wrong checksum")
			}
			if err := os.WriteFile(filepath.Join(tmp, u.Filename), b, 0o644); err != nil {
				return "", err
			}
			ok = true
			break
		}
		if !ok {
			return "", errors.New("no package to download")
		}
	}
	// it must at least load here
	t := &Resolver{python: r.python, script: r.script, qjs: r.qjs, shipped: tmp, engine: "", cache: r.cache, ca: r.ca, proxy: r.proxy, sem: make(chan struct{}, 1)}
	_, err = t.ask(ctx, map[string]any{"op": "version"})
	t.Stop()
	if err != nil {
		return "", fmt.Errorf("the new version does not run here: %w", err)
	}
	r.sem <- struct{}{}
	defer func() { <-r.sem }()
	r.Stop()
	os.RemoveAll(r.engine)
	if err := os.Rename(tmp, r.engine); err != nil {
		return "", err
	}
	log.Printf("yt-dlp %s installed", main.Info.Version)
	return main.Info.Version, nil
}

func fetch(ctx context.Context, hc *http.Client, u string, max int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", u, nil)
	if err != nil {
		return nil, err
	}
	res, err := hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return nil, fmt.Errorf("%s answered %d", req.URL.Host, res.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(res.Body, max+1))
	if err == nil && int64(len(b)) > max {
		err = errors.New("too large")
	}
	return b, err
}

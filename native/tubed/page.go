package main

// The phone page: a phone scans the QR code on the car's Phone page and gets a remote in its browser - search, play,
// queue, pause. Served by the car itself; nothing of it is on the internet. Who may use it is in the code: a random key,
// after the # of the address, which a browser never sends along by itself.

import (
	"context"
	"crypto/subtle"
	_ "embed"
	"encoding/json"
	"log"
	"net"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"
)

const (
	// uplinkPort: mgu-uplink lets the phone whose hotspot (or cable) the car is on reach the car at this port only. The
	// Store's own phone page uses it too, so ours is there only while JattTube is in use.
	uplinkPort  = 8470
	carWifiPort = 8472
)

//go:embed page.html
var pageHTML []byte

type Page struct {
	s   *Server
	cfg *Config
	set func([]Door)

	mu   sync.Mutex
	key  string
	want bool
	lns  map[string]*http.Server
	urls []string
	why  string
}

type pageAt struct {
	addr string
	door Door
}

var pageKey = regexp.MustCompile(`^[0-9a-f]{32}$`)

func NewPage(s *Server, cfg *Config, key string, on bool, set func([]Door)) *Page {
	if !pageKey.MatchString(key) {
		key = token()
	}
	return &Page{s: s, cfg: cfg, key: key, want: on, set: set, lns: map[string]*http.Server{}}
}

// places: where a phone can reach the car now, the likeliest first.
func (g *Page) places() []pageAt {
	var lease struct {
		IP        string `json:"ip"`
		Router    string `json:"router"`
		Interface string `json:"interface"`
	}
	var up struct {
		Device struct {
			Kind string `json:"kind"`
		} `json:"device"`
		PagePort int `json:"pagePort"`
	}
	var a, b []pageAt
	if readJSON(g.cfg.Lease, &lease) && readJSON(g.cfg.Uplink, &up) && up.PagePort == uplinkPort {
		d := Door{Iface: lease.Interface, From: lease.Router, To: lease.IP, Port: uplinkPort}
		if d.ok() {
			a = append(a, pageAt{net.JoinHostPort(lease.IP, "8470"), d})
		}
	}
	if i, err := net.InterfaceByName(g.cfg.CarWifi); err == nil {
		as, _ := i.Addrs()
		for _, x := range as {
			if n, ok := x.(*net.IPNet); ok && n.IP.To4() != nil && !n.IP.IsLoopback() {
				b = append(b, pageAt{net.JoinHostPort(n.IP.String(), "8472"), Door{Iface: g.cfg.CarWifi, To: n.IP.String(), Port: carWifiPort}})
				break
			}
		}
	}
	switch up.Device.Kind {
	case "wifi", "rndis", "ncm", "iphone":
		return append(a, b...)
	}
	return append(b, a...)
}

// sync listens where a phone can reach the car, and nowhere when the page is not wanted.
func (g *Page) sync(on bool) {
	var at []pageAt
	if on {
		at = g.places()
	}
	g.mu.Lock()
	keep, urls, doors, ch := map[string]bool{}, []string{}, []Door{}, false
	why := ""
	for _, p := range at {
		keep[p.addr] = true
		if g.lns[p.addr] == nil {
			ln, err := net.Listen("tcp4", p.addr)
			if err != nil {
				if strings.Contains(err.Error(), "in use") {
					why = "The MGU Store's own phone page is on. Turn it off in the Store, then come back."
				}
				if g.why != why {
					log.Printf("phone page: %v", err)
				}
				continue
			}
			srv := &http.Server{Handler: g, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 16 << 10, ErrorLog: log.New(logWriter("phone page: "), "", 0)}
			g.lns[p.addr], ch = srv, true
			go srv.Serve(ln)
		}
		urls, doors = append(urls, "http://"+p.addr+"/#"+g.key), append(doors, p.door)
	}
	for a, srv := range g.lns {
		if !keep[a] {
			srv.Close() // and the phones on it
			delete(g.lns, a)
			ch = true
		}
	}
	if ch {
		g.set(doors)
	}
	told := ch || g.why != why || strings.Join(g.urls, " ") != strings.Join(urls, " ")
	g.urls, g.why = urls, why
	g.mu.Unlock()
	if told {
		g.s.send(nil, g.said())
	}
}

func (g *Page) said() map[string]any {
	g.mu.Lock()
	defer g.mu.Unlock()
	return map[string]any{"ev": "page", "urls": append([]string{}, g.urls...), "why": g.why}
}

// Want turns it on for good (a scanned phone finds it again), while JattTube is in use.
func (g *Page) Want() {
	g.mu.Lock()
	g.want = true
	g.mu.Unlock()
	g.sync(true)
}

// Renew makes every code scanned so far useless.
func (g *Page) Renew() string {
	g.mu.Lock()
	g.key, g.urls = token(), nil
	k, on := g.key, g.want
	g.mu.Unlock()
	g.sync(on)
	return k
}

func (g *Page) Run() {
	for {
		g.mu.Lock()
		on := g.want
		g.mu.Unlock()
		g.sync(on && g.s.Needed())
		time.Sleep(3 * time.Second)
	}
}

/* ---------------- what the phone asks ---------------- */

func (g *Page) allowed(r *http.Request) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	k := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	if subtle.ConstantTimeCompare([]byte(k), []byte(g.key)) == 1 {
		return true
	}
	return false
}

func (g *Page) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	if r.URL.Path == "/" && r.Method == "GET" {
		h.Set("Content-Type", "text/html; charset=utf-8")
		h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; script-src 'unsafe-inline'; img-src https://i.ytimg.com data:; connect-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
		w.Write(pageHTML)
		return
	}
	if !strings.HasPrefix(r.URL.Path, "/api/") {
		http.NotFound(w, r)
		return
	}
	if !g.allowed(r) {
		time.Sleep(300 * time.Millisecond)
		http.Error(w, `{"error":"scan"}`, http.StatusUnauthorized)
		return
	}
	say := func(v any) { h.Set("Content-Type", "application/json"); json.NewEncoder(w).Encode(v) }
	g.s.used()
	switch r.Method + " " + r.URL.Path {
	case "GET /api/state":
		say(map[string]any{"p": g.s.p.Snapshot(), "queue": g.s.p.Queue(), "online": g.s.net.Online()})
	case "GET /api/code":
		ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
		defer cancel()
		code, err := g.s.l.Code(ctx)
		if err != nil {
			say(map[string]any{"error": plain(err)})
			return
		}
		say(map[string]any{"code": code})
	case "GET /api/search":
		ctx, cancel := context.WithTimeout(r.Context(), 90*time.Second)
		defer cancel()
		items, err := g.s.search(ctx, r.URL.Query().Get("q"), nil)
		if items == nil {
			items = []Item{}
		}
		m := map[string]any{"items": items}
		if err != nil {
			m["error"] = err.Error()
		}
		say(m)
	case "POST /api/do":
		var q request
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10)).Decode(&q) != nil {
			http.Error(w, "{}", http.StatusBadRequest)
			return
		}
		switch q.Op { // these and nothing else of what the app may ask
		case "play", "pause", "next", "prev", "seek", "volume", "open", "add", "jump", "remove", "stop":
			g.s.do(nil, q)
			if q.Op == "open" || q.Op == "jump" {
				g.s.send(nil, map[string]any{"ev": "show"}) // the app turns to the video
			}
		}
		say(map[string]any{"p": g.s.p.Snapshot(), "queue": g.s.p.Queue(), "online": g.s.net.Online()})
	default:
		http.NotFound(w, r)
	}
}

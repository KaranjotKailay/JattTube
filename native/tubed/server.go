package main

import (
	"bufio"
	"context"
	"encoding/json"
	"log"
	"net"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
)

// Server talks to the app on the car's screen: one JSON object per line, both ways, on a unix socket.
type Server struct {
	cfg    *Config
	net    *Net
	p      *Player
	l      *Lounge
	res    *Resolver
	find   *Resolver // searches
	check  func()    // ends the connection check that runs
	gate   *Gate
	thumbs *Thumbs
	sink   *Sink

	mu      sync.Mutex
	conns   map[*conn]bool
	lastUse time.Time
	saved   prefs
}
type prefs struct {
	Volume int `json:"volume"`
}
type conn struct {
	c   net.Conn
	out chan []byte
}

type request struct {
	Op     string   `json:"op"`
	Parked bool     `json:"parked"`
	View   bool     `json:"view"`
	T      float64  `json:"t"`
	I      int      `json:"i"`
	V      int      `json:"v"`
	Muted  bool     `json:"muted"`
	Q      string   `json:"q"`
	N      int      `json:"n"`
	Item   Item     `json:"item"`
	IDs    []string `json:"ids"`
	Cols   int      `json:"cols"`
	Height int      `json:"height"`
	Sound  string   `json:"sound"`
	Auto   string   `json:"auto"` // autoplay: on, off
}

func (s *Server) event(kind string) {
	switch kind {
	case "state", "volume":
		s.send(nil, s.state())
	case "queue":
		s.send(nil, map[string]any{"ev": "queue", "items": s.p.Queue()})
	}
}

func (s *Server) state() map[string]any {
	linked, phones, _ := s.l.Status()
	if phones == nil {
		phones = []string{}
	}
	return map[string]any{"ev": "state", "p": s.p.Snapshot(), "link": linked, "phones": phones, "online": s.net.Online(), "sound": s.sink.Name()}
}

func (s *Server) send(to *conn, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		return
	}
	b = append(b, '\n')
	s.mu.Lock()
	defer s.mu.Unlock()
	for c := range s.conns {
		if to != nil && c != to {
			continue
		}
		select {
		case c.out <- b:
		default: // does not read: gone or hung
			c.c.Close()
		}
	}
}

// Needed: the phone link is up while the app runs or something plays, and ten minutes on.
func (s *Server) Needed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.conns) > 0 {
		s.lastUse = time.Now()
	}
	return time.Since(s.lastUse) < 10*time.Minute
}

func (s *Server) Serve(ln net.Listener) {
	go func() {
		for range time.Tick(time.Second) {
			if st := s.p.Snapshot().State; st != Idle {
				s.mu.Lock()
				s.lastUse = time.Now()
				s.mu.Unlock()
			}
			s.send(nil, s.state())
		}
	}()
	// closing the gate clears the previews too
	go func() {
		for {
			ch := s.gate.Changed()
			if !s.gate.Parked() {
				s.thumbs.Show(nil, 0)
			}
			select {
			case <-ch:
			case <-time.After(500 * time.Millisecond):
			}
		}
	}()
	for {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		cn := &conn{c: c, out: make(chan []byte, 64)}
		s.mu.Lock()
		s.conns[cn] = true
		s.mu.Unlock()
		go func() {
			for b := range cn.out {
				c.SetWriteDeadline(time.Now().Add(5 * time.Second))
				if _, err := c.Write(b); err != nil {
					c.Close()
				}
			}
		}()
		go s.serve(cn)
	}
}

func (s *Server) serve(c *conn) {
	defer func() {
		s.mu.Lock()
		delete(s.conns, c)
		close(c.out)
		s.mu.Unlock()
		c.c.Close()
		s.gate.Close()
	}()
	s.send(c, map[string]any{"ev": "hello", "version": version, "engine": s.res.Version()})
	s.send(c, s.state())
	s.send(c, map[string]any{"ev": "queue", "items": s.p.Queue()})
	sc := bufio.NewScanner(c.c)
	sc.Buffer(make([]byte, 16<<10), 1<<20)
	for sc.Scan() {
		var r request
		if json.Unmarshal(sc.Bytes(), &r) == nil {
			s.do(c, r)
		}
	}
}

func (s *Server) do(c *conn, r request) {
	bg, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	async := func(f func()) { go func() { defer cancel(); f() }() }
	switch r.Op {
	case "search":
		async(func() {
			items, err := s.find.Search(bg, r.Q)
			if items == nil {
				items = []Item{}
			}
			m := map[string]any{"ev": "results", "n": r.N, "q": r.Q, "items": items}
			if err != nil {
				m["error"] = err.Error()
			}
			s.send(c, m)
		})
		return
	case "code":
		async(func() {
			code, err := s.l.Code(bg)
			m := map[string]any{"ev": "code", "code": code}
			if err != nil {
				log.Printf("TV code: %v", err)
				m["error"] = plain(err)
			}
			s.send(c, m)
		})
		return
	case "netcheck":
		cancel()
		ctx, stop := context.WithTimeout(context.Background(), 150*time.Second) // all its steps at their slowest
		s.mu.Lock()
		if s.check != nil { // asked again: only the newest one talks
			s.check()
		}
		s.check = stop
		s.mu.Unlock()
		go func() {
			defer stop()
			s.netCheck(ctx, func(t string) {
				if ctx.Err() == nil {
					s.send(c, map[string]any{"ev": "netcheck", "text": t})
				}
			})
		}()
		return
	case "update":
		async(func() {
			v, err := s.res.Update(bg, s.net.Client)
			s.find.Stop() // the next search starts with the new one
			m := map[string]any{"ev": "updated", "engine": v}
			if err != nil {
				log.Printf("update: %v", err)
				m["error"] = plain(err)
			}
			s.send(c, m)
		})
		return
	}
	defer cancel()
	switch r.Op {
	case "hb":
		s.gate.Beat(r.Parked, r.View)
	case "toggle":
		s.p.Toggle()
	case "play":
		s.p.Play(true)
	case "pause":
		s.p.Play(false)
	case "next":
		s.p.Next()
	case "prev":
		s.p.Prev()
	case "stop":
		s.p.Stop()
	case "seek":
		s.p.Seek(r.T)
	case "volume":
		s.p.SetVolume(r.V, r.Muted)
	case "open", "add":
		if !videoID.MatchString(r.Item.ID) {
			return
		}
		if r.Op == "open" {
			s.p.Open(r.Item)
		} else {
			s.p.Add(r.Item)
		}
	case "jump":
		s.p.Jump(r.I)
	case "remove":
		s.p.Remove(r.I)
	case "thumbs":
		s.thumbs.Show(r.IDs, r.Cols)
	case "unlink":
		s.l.Forget()
	case "set":
		if r.Height != 0 {
			s.p.SetHeight(r.Height)
		}
		if r.Auto != "" {
			s.p.SetAuto(r.Auto == "on")
		}
		if r.Sound != "" {
			s.sink.Set(r.Sound)
		}
	case "soundcheck":
		s.send(c, map[string]any{"ev": "soundcheck", "text": soundReport(s.sink)})
	}
}

// oembed gives a video's title from its id.
func oembed(cfg *Config, n *Net) func(ctx context.Context, id string) (Item, error) {
	return func(ctx context.Context, id string) (Item, error) {
		b, err := fetch(ctx, n.Client, cfg.OEmbed+"?format=json&url="+url.QueryEscape("https://www.youtube.com/watch?v="+id), 1<<20)
		if err != nil {
			return Item{}, err
		}
		var r struct {
			Title  string `json:"title"`
			Author string `json:"author_name"`
		}
		err = json.Unmarshal(b, &r)
		return Item{ID: id, Title: r.Title, Channel: r.Author}, err
	}
}

/* ---------------- log ---------------- */

type lineLog struct {
	prefix string
	buf    []byte
}

// logWriter passes a program's messages on to our log, line by line, without addresses of streams in them.
func logWriter(prefix string) *lineLog { return &lineLog{prefix: prefix} }
func (l *lineLog) Write(b []byte) (int, error) {
	l.buf = append(l.buf, b...)
	for {
		i := strings.IndexByte(string(l.buf), '\n')
		if i < 0 {
			if len(l.buf) > 4096 {
				l.buf = l.buf[:0]
			}
			return len(b), nil
		}
		if t := strings.TrimSpace(string(l.buf[:i])); t != "" && !strings.Contains(t, "Broken pipe") {
			if len(t) > 300 {
				t = t[:300]
			}
			log.Print(l.prefix + t)
		}
		l.buf = l.buf[i+1:]
	}
}

func listen(path string) (net.Listener, error) {
	os.Remove(path)
	return net.Listen("unix", path)
}

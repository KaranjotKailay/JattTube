package main

import (
	"context"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Streams serves the current video's streams to our decoder on loopback, so the decoder needs no TLS, no DNS and
// no way to the internet of its own. YouTube slows long requests down: each is fetched in pieces of chunk bytes.
type Streams struct {
	net     *Net
	base    string
	mu      sync.Mutex
	m       map[string]*source
	chunk   int64
	failed  error // why the last piece did not come
	refresh func(ctx context.Context, id string) (*Resolved, error)
}

type source struct {
	mu    sync.Mutex
	id    string // video
	audio bool
	s     *Stream
	fresh time.Time
	no    error // why its last piece did not come, nil when it did
}

func NewStreams(n *Net) (*Streams, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	s := &Streams{net: n, base: "http://" + ln.Addr().String() + "/", m: map[string]*source{}, chunk: 8 << 20}
	go http.Serve(ln, s)
	return s, nil
}

func (s *Streams) Add(id string, audio bool, st *Stream) string {
	t := token()
	s.mu.Lock()
	s.m[t] = &source{id: id, audio: audio, s: st, fresh: time.Now()}
	s.mu.Unlock()
	return s.base + t
}
func (s *Streams) Drop(u string) {
	s.mu.Lock()
	delete(s.m, strings.TrimPrefix(u, s.base))
	s.mu.Unlock()
}
func (s *Streams) Clear() { s.mu.Lock(); s.m, s.failed = map[string]*source{}, nil; s.mu.Unlock() }

// Failed is why the video server gave nothing, nil when it did.
func (s *Streams) Failed() error { s.mu.Lock(); defer s.mu.Unlock(); return s.failed }

// FailedAt is Failed for one stream, by the address Add gave.
func (s *Streams) FailedAt(u string) error {
	s.mu.Lock()
	src := s.m[strings.TrimPrefix(u, s.base)]
	s.mu.Unlock()
	if src == nil {
		return nil
	}
	src.mu.Lock()
	defer src.mu.Unlock()
	return src.no
}

func (s *Streams) fetch(ctx context.Context, src *source, from, to int64) (*http.Response, error) {
	var last error
	for try := 0; try < 5; try++ {
		if try > 0 {
			select {
			case <-time.After(time.Duration(try*try) * 400 * time.Millisecond):
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		src.mu.Lock()
		st := src.s
		src.mu.Unlock()
		req, err := http.NewRequestWithContext(ctx, "GET", st.URL, nil)
		if err != nil {
			return nil, err
		}
		for k, v := range st.Headers {
			if !strings.EqualFold(k, "Accept-Encoding") {
				req.Header.Set(k, v)
			}
		}
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", from, to))
		res, err := s.net.Client.Do(req)
		if err != nil {
			last = err
			continue
		}
		switch res.StatusCode {
		case 206, 200, 416:
			return res, nil
		}
		res.Body.Close()
		last = fmt.Errorf(notSent+" (%d)", res.StatusCode)
		if c := res.StatusCode; c == 403 || c == 404 || c == 410 {
			// the address ran out (they last some hours) or was refused: a new one, at most every 20 s
			src.mu.Lock()
			old := time.Since(src.fresh) > 20*time.Second
			if old {
				src.fresh = time.Now()
			}
			src.mu.Unlock()
			if !old || s.refresh == nil {
				return nil, last
			}
			if r, err := s.refresh(ctx, src.id); err == nil {
				n := r.Video
				if src.audio {
					n = r.Audio
				}
				if n != nil && n.Size > 0 && st.Size > 0 && n.Size != st.Size {
					return nil, last // another version of the video: the player starts it again where it was
				}
				if n != nil {
					src.mu.Lock()
					src.s = n
					src.mu.Unlock()
				}
			}
		}
	}
	return nil, last
}

func (s *Streams) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	src := s.m[strings.TrimPrefix(r.URL.Path, "/")]
	s.mu.Unlock()
	if src == nil {
		http.NotFound(w, r)
		return
	}
	var at int64
	end := int64(-1)
	if h := strings.TrimPrefix(r.Header.Get("Range"), "bytes="); h != "" {
		a, b, _ := strings.Cut(h, "-")
		at, _ = strconv.ParseInt(a, 10, 64)
		if n, err := strconv.ParseInt(b, 10, 64); err == nil {
			end = n
		}
	}
	started, size := false, int64(0)
	for {
		to := at + s.chunk - 1
		if end >= 0 && to > end {
			to = end
		}
		res, err := s.fetch(r.Context(), src, at, to)
		if r.Context().Err() == nil {
			src.mu.Lock()
			src.no = err
			src.mu.Unlock()
		}
		if err != nil {
			if r.Context().Err() == nil {
				log.Printf("stream: %v", err)
				s.mu.Lock()
				if s.m[strings.TrimPrefix(r.URL.Path, "/")] == src { // not a video already left
					s.failed = err
				}
				s.mu.Unlock()
			}
			if !started {
				http.Error(w, "upstream", http.StatusBadGateway)
			}
			return
		}
		if res.StatusCode == 416 {
			res.Body.Close()
			if !started {
				w.WriteHeader(416)
			}
			return
		}
		if _, t, ok := strings.Cut(res.Header.Get("Content-Range"), "/"); ok {
			if n, err := strconv.ParseInt(t, 10, 64); err == nil {
				size = n
			}
		} else if res.StatusCode == 200 {
			size = res.ContentLength
			io.CopyN(io.Discard, res.Body, at) // a server without ranges
		}
		if end < 0 || end >= size {
			end = size - 1
		}
		if !started {
			started = true
			w.Header().Set("Accept-Ranges", "bytes")
			w.Header().Set("Content-Type", "application/octet-stream")
			w.Header().Set("Content-Length", strconv.FormatInt(end-at+1, 10))
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", at, end, size))
			w.WriteHeader(206)
		}
		n, err := io.Copy(w, res.Body)
		res.Body.Close()
		at += n
		if at > end || r.Context().Err() != nil {
			return
		}
		if n == 0 && err == nil {
			return // nothing more, whatever the size said
		}
	}
}

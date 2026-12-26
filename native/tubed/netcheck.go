package main

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"
)

// netCheck goes the way a video goes, step by step, and says after each what it found: the page to photograph when
// something does not work. It changes nothing.
func (s *Server) netCheck(ctx context.Context, say func(string)) {
	var b strings.Builder
	line := func(ok bool, what, f string, a ...any) {
		mark := "OK      "
		if !ok {
			mark = "FAILED  "
		}
		fmt.Fprintf(&b, "%s%s: %s\n", mark, what, fmt.Sprintf(f, a...))
		say(b.String() + "...")
	}
	why := func(err error) string { return plain(err) }

	fmt.Fprintf(&b, "Player %s, yt-dlp %s\n", version, s.res.Version())
	now := time.Now()
	line(!now.Before(built), "Clock", "%s", now.UTC().Format("2006-01-02 15:04 MST"))
	_, err := os.Stat(s.res.python)
	line(err == nil, "Python", "%s", map[bool]string{true: "installed", false: "missing. Install Python in the MGU Store"}[err == nil])
	if l := s.net.lease(); l != nil {
		line(true, "Internet", "address %s, DNS %s", l.IP, strings.Join(l.DNS, " "))
	} else {
		line(s.net.Online(), "Internet", "no connection in the MGU Store's Wi-Fi settings")
	}
	step := func(what string, d time.Duration, f func(context.Context) (string, error)) bool {
		if ctx.Err() != nil {
			return false
		}
		c, cancel := context.WithTimeout(ctx, d)
		defer cancel()
		t := time.Now()
		got, err := f(c)
		if err != nil {
			got = why(err)
		}
		line(err == nil, what, "%s (%.1f s)", got, time.Since(t).Seconds())
		return err == nil
	}
	get := func(u string) func(context.Context) (string, error) {
		return func(c context.Context) (string, error) {
			n, err := fetch(c, s.net.Client, u, 1<<20)
			return fmt.Sprintf("%d bytes", len(n)), err
		}
	}
	step("Pictures", 15*time.Second, get(s.cfg.Thumbs+"jNQXAC9IVRw/mqdefault.jpg"))
	step("Phone link", 25*time.Second, func(c context.Context) (string, error) {
		_, err := s.l.Code(c)
		return "a TV code came", err
	})
	step("Search", 40*time.Second, func(c context.Context) (string, error) {
		l, err := s.find.Search(c, "music")
		if err == nil && len(l) == 0 {
			return "", fmt.Errorf("YouTube gave no results")
		}
		return fmt.Sprintf("%d results", len(l)), err
	})
	step("Video", 60*time.Second, func(c context.Context) (string, error) {
		r, err := s.find.Resolve(c, "jNQXAC9IVRw", 360, 0) // YouTube's first video
		if err != nil {
			return "", err
		}
		if r.Audio == nil {
			return "found, without sound", nil
		}
		u := s.p.streams.Add("check", true, r.Audio)
		defer s.p.streams.Drop(u)
		res, err := rangeGet(c, u, 0, 65535)
		if err != nil {
			if e := s.p.streams.FailedAt(u); e != nil {
				err = e
			}
			return "", fmt.Errorf("found, but not sent: %s", why(err))
		}
		res.Close()
		t := "found and sent"
		if v := s.p.streams.Speed(); v > 0 {
			t += fmt.Sprintf(". The last videos came at %.1f Mbit/s", v*8/1e6)
		}
		return t, nil
	})
	b.WriteString("Finished")
	say(b.String())
}

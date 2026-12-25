// kk-tubed: JattTube's player. It finds and decodes YouTube videos, is a "TV" for the YouTube app of a phone, and
// hands pictures to the renderer only while the app says the car is parked (gate.go).
package main

import (
	"context"
	"flag"
	"fmt"
	"image"
	"log"
	"net"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"syscall"
)

const version = "0.1.2"

func gid(name string) int {
	g, err := user.LookupGroup(name)
	if err != nil {
		return -1
	}
	n, _ := strconv.Atoi(g.Gid)
	return n
}

// setup, as root: the frame files (the renderer wants root as their owner), our data folder and the app's socket.
// Then the service goes on as its own user, which owns nothing else on the unit.
func setup(cfg *Config) (net.Listener, error) {
	root := os.Getuid() == 0 && cfg.UID > 0
	g := -1
	if root {
		g = cfg.UID
	}
	if err := createFrames(cfg.Video, 1920, 1080, g); err != nil {
		return nil, err
	}
	if err := createFrames(cfg.Sheet, sheetW, sheetH, g); err != nil {
		return nil, err
	}
	for _, d := range []string{cfg.State, filepath.Join(cfg.State, "cache"), filepath.Join(cfg.State, "engine")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return nil, err
		}
	}
	if root {
		filepath.Walk(cfg.State, func(p string, _ os.FileInfo, err error) error {
			if err == nil {
				err = os.Lchown(p, cfg.UID, cfg.UID)
			}
			return err
		})
	}
	if err := os.MkdirAll(filepath.Dir(cfg.Socket), 0o755); err != nil {
		return nil, err
	}
	ln, err := listen(cfg.Socket)
	if err != nil {
		return nil, err
	}
	if !root {
		return ln, os.Chmod(cfg.Socket, 0o600)
	}
	apps := gid(cfg.Group)
	if apps < 0 {
		return nil, fmt.Errorf("no group %s", cfg.Group)
	}
	if err = os.Chown(cfg.Socket, 0, apps); err == nil {
		err = os.Chmod(cfg.Socket, 0o660)
	}
	if err != nil {
		return nil, err
	}
	groups := []int{cfg.UID}
	for _, n := range []string{"audio", "pulse-access", "pipewire"} {
		if g := gid(n); g > 0 {
			groups = append(groups, g)
		}
	}
	if err = syscall.Setgroups(groups); err == nil {
		if err = syscall.Setgid(cfg.UID); err == nil {
			err = syscall.Setuid(cfg.UID)
		}
	}
	return ln, err
}

func main() {
	conf := flag.String("c", "", "configuration file")
	flag.Parse()
	log.SetFlags(0)
	cfg, err := loadConfig(*conf)
	if err != nil {
		log.Fatal(err)
	}
	ln, err := setup(cfg)
	if err != nil {
		log.Fatal(err)
	}
	frames, err := openFrames(cfg.Video)
	if err != nil {
		log.Fatal(err)
	}
	frames.matrix = 1
	sheet, err := openFrames(cfg.Sheet)
	if err != nil {
		log.Fatal(err)
	}
	n := NewNet(cfg.Lease)
	proxy, err := n.StartProxy()
	if err != nil {
		log.Fatal(err)
	}
	streams, err := NewStreams(n)
	if err != nil {
		log.Fatal(err)
	}
	gate, sink := NewGate(), NewSink()
	res := NewResolver(cfg, proxy)
	if cfg.Resolver != "" {
		res.script = cfg.Resolver
	}
	p := NewPlayer(cfg, res, streams, gate, frames, sink)
	p.title = oembed(cfg, n)
	l := NewLounge(cfg, n, p)
	s := &Server{cfg: cfg, net: n, p: p, l: l, res: res, find: res.another(), gate: gate, sink: sink, conns: map[*conn]bool{}, saved: prefs{Volume: 100},
		thumbs: &Thumbs{n: n, host: cfg.Thumbs, gate: gate, out: sheet, cache: map[string]*image.YCbCr{}}}
	readJSON(filepath.Join(cfg.State, "prefs.json"), &s.saved)
	p.SetVolume(s.saved.Volume, false)
	p.Watch(func(kind string) {
		s.event(kind)
		if kind == "volume" {
			writeJSON(filepath.Join(cfg.State, "prefs.json"), prefs{Volume: p.Snapshot().Volume})
		}
	})
	l.needed = s.Needed
	l.changed = func() { s.event("state") }
	go l.Run(context.Background())
	log.Printf("kk-tubed %s, yt-dlp %s, uid %d", version, res.Version(), os.Getuid())
	s.Serve(ln)
}

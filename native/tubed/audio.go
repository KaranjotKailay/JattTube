package main

import (
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Sink takes 48 kHz stereo s16le. Nothing published says how a program of ours reaches the speakers of an iDrive 8,
// so the output is a choice of the common Linux ways; "auto" takes the first whose program is there and stays up.
type Sink struct {
	mu     sync.Mutex
	want   string
	name   string // what plays now; "" = nothing
	none   bool   // nothing but the car's own player
	failed map[string]bool
	cmd    *exec.Cmd
	in     io.WriteCloser
	exited chan struct{}
	since  time.Time
}

type sinkWay struct {
	id   string
	args []string
}

var sinkWays = []sinkWay{
	{"pulse", []string{"pacat", "--playback", "--raw", "--format=s16le", "--rate=48000", "--channels=2", "--latency-msec=150", "--client-name=JattTube"}},
	{"pipewire", []string{"pw-cat", "--playback", "--raw", "--format=s16", "--rate=48000", "--channels=2", "-"}},
	{"alsa", []string{"aplay", "-q", "-t", "raw", "-f", "S16_LE", "-r", "48000", "-c", "2", "--buffer-time=200000", "-"}},
	{"gstreamer", []string{"gst-launch-1.0", "-q", "fdsrc", "fd=0", "!", "audio/x-raw,format=S16LE,rate=48000,channels=2,layout=interleaved", "!", "autoaudiosink"}},
}

func NewSink() *Sink { return &Sink{want: "auto", failed: map[string]bool{}} }

func (s *Sink) Set(want string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if want == s.want {
		return
	}
	s.want, s.failed = want, map[string]bool{}
	s.closeLocked()
}
func (s *Sink) Name() string { s.mu.Lock(); defer s.mu.Unlock(); return s.name }

func (s *Sink) openLocked() bool {
	if s.none {
		return false
	}
	for _, w := range sinkWays {
		if s.failed[w.id] || (s.want != "auto" && s.want != w.id) {
			continue
		}
		p, err := exec.LookPath(w.args[0])
		if err != nil {
			s.failed[w.id] = true
			continue
		}
		c := exec.Command(p, w.args[1:]...)
		c.Stderr = logWriter("sound (" + w.id + "): ")
		in, err := c.StdinPipe()
		if err == nil {
			err = c.Start()
		}
		if err != nil {
			s.failed[w.id] = true
			log.Printf("sound: %s: %v", w.id, err)
			continue
		}
		ex := make(chan struct{})
		go func() { c.Wait(); close(ex) }()
		s.cmd, s.in, s.name, s.exited, s.since = c, in, w.id, ex, time.Now()
		log.Printf("sound: playing through %s", w.id)
		return true
	}
	s.name = ""
	return false
}

func (s *Sink) closeLocked() {
	if s.cmd != nil {
		s.in.Close()
		s.cmd.Process.Kill()
		s.cmd, s.name = nil, ""
	}
}
func (s *Sink) Close() { s.mu.Lock(); defer s.mu.Unlock(); s.closeLocked() }

// Write plays b; false when nothing takes it (the player then keeps time by itself).
func (s *Sink) Write(b []byte) bool {
	s.mu.Lock()
	if s.want == "off" || (s.cmd == nil && !s.openLocked()) {
		s.mu.Unlock()
		return false
	}
	in, ex, name, since := s.in, s.exited, s.name, s.since
	s.mu.Unlock()
	_, err := in.Write(b)
	select {
	case <-ex:
		err = io.ErrClosedPipe
	default:
	}
	if err == nil {
		return true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cmd != nil && s.exited == ex {
		if time.Since(since) < 5*time.Second { // it does not work here: the next one
			s.failed[name] = true
			log.Printf("sound: %s ended at once", name)
		}
		s.closeLocked()
	}
	return false
}

// soundReport is what the Sound check page shows: read-only facts about the unit's sound system.
func soundReport(s *Sink) string {
	var b strings.Builder
	n := s.Name()
	if n == "" {
		n = "none"
	}
	fmt.Fprintf(&b, "Output in use: %s\n", n)
	var have []string
	for _, p := range []string{"pacat", "pactl", "pw-cat", "aplay", "gst-launch-1.0", "jackd", "speaker-test"} {
		if _, err := exec.LookPath(p); err == nil {
			have = append(have, p)
		}
	}
	fmt.Fprintf(&b, "Programs: %s\n", strings.Join(have, ", "))
	for _, f := range []string{"/proc/asound/cards", "/proc/asound/pcm"} {
		t, err := os.ReadFile(f)
		if err != nil {
			fmt.Fprintf(&b, "%s: %v\n", f, err)
			continue
		}
		fmt.Fprintf(&b, "%s:\n%s\n", f, strings.TrimSpace(string(t)))
	}
	for _, g := range []string{"/etc/asound.conf", "/dev/snd/*", "/run/pulse/native", "/run/user/*/pulse/native", "/run/pipewire-0", "/usr/lib/alsa-lib/*", "/usr/lib/libAudioManager*", "/etc/audiomanager*"} {
		l, _ := filepath.Glob(g)
		if len(l) > 0 {
			fmt.Fprintf(&b, "%s\n", strings.Join(l, " "))
		}
	}
	return b.String()
}

package main

// The one part of kk-tubed that stays root, a process of its own started before the service gives root up. It does two
// things for it and nothing else: it runs carsound.js, as only root may ask the car's media player to play, and it lets
// a phone reach the phone page (page.go) through the unit's firewall. JSON lines on stdin and stdout.

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

const ruleComment = "kk-tubed-page"

// Door is one way in: from this interface (and only this address, when given) to our address and port.
type Door struct {
	Iface string `json:"iface"`
	From  string `json:"from,omitempty"`
	To    string `json:"to"`
	Port  int    `json:"port"`
}

var ifaceRe = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,15}$`)

func isIP4(s string) bool {
	ip := net.ParseIP(s)
	return ip != nil && ip.To4() != nil && !strings.Contains(s, ":")
}

func (d Door) ok() bool {
	return ifaceRe.MatchString(d.Iface) && (d.From == "" || isIP4(d.From)) && isIP4(d.To) && (d.Port == uplinkPort || d.Port == carWifiPort)
}

// rule is d as nft takes it, after "insert rule ip filter input".
func (d Door) rule() []string {
	a := []string{"iifname", `"` + d.Iface + `"`}
	if d.From != "" {
		a = append(a, "ip", "saddr", d.From)
	}
	return append(a, "ip", "daddr", d.To, "tcp", "dport", strconv.Itoa(d.Port), "accept", "comment", `"`+ruleComment+`"`)
}

// Doors keeps exactly the wanted rules of ours in the unit's input chain, which drops what it does not know.
type Doors struct {
	mu   sync.Mutex
	want []Door
	said string
	nft  func(args ...string) (string, error)
}

func runNft(args ...string) (string, error) {
	nft := "nft"
	for _, d := range []string{"/usr/sbin/", "/sbin/", "/usr/bin/", "/bin/", "/usr/local/sbin/"} { // whatever PATH the service has
		if _, err := os.Stat(d + "nft"); err == nil {
			nft = d + "nft"
			break
		}
	}
	c := exec.Command(nft, args...)
	b, err := c.CombinedOutput()
	return string(b), err
}

var handleRe = regexp.MustCompile(`# handle (\d+)\s*$`)

func (d *Doors) Set(want []Door) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.want = nil
	for _, x := range want {
		if x.ok() {
			d.want = append(d.want, x)
		}
	}
	d.sync(true)
}
func (d *Doors) Check() { d.mu.Lock(); defer d.mu.Unlock(); d.sync(false) }

func (d *Doors) sync(force bool) {
	out, err := d.nft("-a", "list", "chain", "ip", "filter", "input")
	if err != nil { // no such chain: nothing drops anything
		if m := strings.TrimSpace(err.Error() + " " + out); m != d.said && len(d.want) > 0 {
			d.said = m
			log.Printf("phone page: the firewall was not asked: %s", m)
		}
		return
	}
	var have []string
	for _, l := range strings.Split(out, "\n") {
		if m := handleRe.FindStringSubmatch(l); m != nil && strings.Contains(l, `comment "`+ruleComment+`"`) {
			have = append(have, m[1])
		}
	}
	if !force && len(have) == len(d.want) {
		return
	}
	for _, h := range have {
		if o, err := d.nft("delete", "rule", "ip", "filter", "input", "handle", h); err != nil {
			log.Printf("phone page: rule %s stays: %s", h, strings.TrimSpace(o))
		}
	}
	for _, x := range d.want {
		if o, err := d.nft(append([]string{"insert", "rule", "ip", "filter", "input"}, x.rule()...)...); err != nil {
			log.Printf("phone page: no way in: %s", strings.TrimSpace(o))
		}
	}
}

// soundScript keeps carsound.js running while it is asked for something.
type soundScript struct {
	mu    sync.Mutex
	args  []string
	sock  string // for startApart
	in    io.WriteCloser
	out   io.Writer
	omu   *sync.Mutex
	last  time.Time
	apart bool      // started as a service of its own
	up    bool      // the car's library works in the run now
	vol   time.Time // it began to listen for the volume then
	noVol bool      // that ended it once: not again, the sound comes first
}

func (s *soundScript) line(b []byte) { s.omu.Lock(); s.out.Write(append(b, '\n')); s.omu.Unlock() }
func (s *soundScript) tell(ev, text string) {
	b, _ := json.Marshal(map[string]string{"ev": ev, "text": text, "error": text})
	s.line(b)
}

func (s *soundScript) send(b []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.in == nil {
		if time.Since(s.last) < 2*time.Second { // it ends at once: not in a tight loop
			s.tell("exit", "the car's player ended")
			return
		}
		s.last, s.up, s.vol = time.Now(), false, time.Time{}
		start := s.startChild
		if s.apart {
			start = s.startApart
		}
		in, out, wait, err := start()
		if err != nil {
			s.apart = !s.apart
			s.tell("exit", err.Error())
			return
		}
		s.in = in
		go func() {
			sc := bufio.NewScanner(out)
			for sc.Scan() {
				if !json.Valid(sc.Bytes()) {
					continue
				}
				if bytes.Contains(sc.Bytes(), []byte(`"ev":"up"`)) {
					s.mu.Lock()
					s.up = true
					s.mu.Unlock()
				}
				if bytes.Contains(sc.Bytes(), []byte(`"ev":"volwatch"`)) {
					s.mu.Lock()
					s.vol = time.Now()
					s.mu.Unlock()
					continue
				}
				s.line(append([]byte{}, sc.Bytes()...))
			}
			io.Copy(io.Discard, out)
			out.Close()
			why := wait()
			s.mu.Lock()
			if s.in == in {
				s.in = nil
			}
			if !s.vol.IsZero() && time.Since(s.vol) < 20*time.Second {
				s.noVol = true
			}
			if !s.up { // it did not get as far as the car: the other way of starting it next
				s.apart = !s.apart
				why += map[bool]string{true: "; next as a service of its own", false: "; next as a part of the player"}[s.apart]
			}
			s.mu.Unlock()
			in.Close()
			s.tell("exit", why)
		}()
	}
	s.in.Write(append(b, '\n'))
}

var stackLine = regexp.MustCompile(`^\d+: |^at `)

// lastWords keeps the end of what the helper said on its way out.
type lastWords struct {
	mu sync.Mutex
	b  []byte
}

func (l *lastWords) Write(b []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.b = append(l.b, b...); len(l.b) > 4000 {
		l.b = append([]byte{}, l.b[len(l.b)-4000:]...)
	}
	return len(b), nil
}
func (l *lastWords) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var keep []string
	for _, x := range strings.Split(string(l.b), "\n") {
		if x = strings.TrimSpace(x); x != "" && !stackLine.MatchString(x) {
			keep = append(keep, x)
		}
	}
	t := strings.Join(keep, " ")
	if len(t) > 240 {
		t = t[len(t)-240:]
	}
	return t
}

func (s *soundScript) startChild() (io.WriteCloser, io.ReadCloser, func() string, error) {
	c := exec.Command(s.args[0], s.args[1:]...)
	c.Env = append(soundEnv(), "KK_CARSOUND_OUT=3")
	if s.noVol {
		c.Env = append(c.Env, "KK_CARSOUND_NOVOLUME=1")
	}
	last := &lastWords{}
	c.Stderr = io.MultiWriter(logWriter("car sound: "), last)
	in, err := c.StdinPipe()
	if err != nil {
		return nil, nil, nil, err
	}
	out, end, err := os.Pipe() // a line of its own: the car's library writes to stdout, in the middle of ours
	if err != nil {
		return nil, nil, nil, err
	}
	c.ExtraFiles = []*os.File{end} // descriptor 3
	err = c.Start()
	end.Close()
	if err != nil {
		out.Close()
		return nil, nil, nil, err
	}
	return in, out, func() string {
		why := "exit status 0"
		if err := c.Wait(); err != nil {
			why = err.Error()
		}
		return strings.TrimSpace("the car's library stopped (" + why + ") " + last.String())
	}, nil
}

// startApart has systemd start it: nothing of this process is passed on, as for the head unit's own services.
func (s *soundScript) startApart() (io.WriteCloser, io.ReadCloser, func() string, error) {
	run, err := exec.LookPath("systemd-run")
	if err != nil {
		return nil, nil, nil, errors.New("no systemd-run")
	}
	os.MkdirAll(filepath.Dir(s.sock), 0o755)
	os.Remove(s.sock)
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: s.sock, Net: "unix"})
	if err != nil {
		return nil, nil, nil, err
	}
	defer ln.Close()
	os.Chmod(s.sock, 0o600)
	unit := fmt.Sprintf("kk-carsound-%d", time.Now().UnixNano()/1e6)
	args := []string{"--quiet", "--unit=" + unit, "--setenv=KK_CARSOUND_SOCK=" + s.sock, "--setenv=HOME=/root"}
	if s.noVol {
		args = append(args, "--setenv=KK_CARSOUND_NOVOLUME=1")
	}
	for _, e := range os.Environ() {
		if strings.HasPrefix(e, "KK_CARSOUND_") {
			args = append(args, "--setenv="+e)
		}
	}
	if b, err := exec.Command(run, append(args, s.args...)...).CombinedOutput(); err != nil {
		return nil, nil, nil, fmt.Errorf("systemd-run: %v %.200s", err, strings.TrimSpace(string(b)))
	}
	ln.SetDeadline(time.Now().Add(5 * time.Second))
	c, err := ln.Accept()
	if err != nil {
		return nil, nil, nil, errors.New("the helper's service did not come up")
	}
	return c, c, func() string {
		b, _ := exec.Command("systemctl", "show", "-p", "Result", "-p", "ExecMainStatus", unit).Output()
		exec.Command("systemctl", "reset-failed", unit).Run()
		return strings.TrimSpace("the helper's service ended (" + strings.Join(strings.Fields(string(b)), " ") + ")")
	}, nil
}

// soundEnv: all that the head unit gives its services (what its SOME/IP library is set up with is among it), as root's own.
func soundEnv() []string {
	l := os.Environ()
	for k, v := range map[string]string{"PATH": "/usr/sbin:/usr/bin:/sbin:/bin", "LANG": "C.UTF-8", "HOME": "/root", "USER": "root", "LOGNAME": "root"} {
		if os.Getenv(k) == "" {
			l = append(l, k+"="+v)
		}
	}
	return l
}

func rootSide(cfg *Config, stdin io.Reader, stdout io.Writer, nft func(...string) (string, error)) {
	var omu sync.Mutex
	s := &soundScript{args: []string{cfg.Node, filepath.Join(cfg.Dir, "carsound.js")}, sock: filepath.Join(filepath.Dir(cfg.Socket), "snd.sock"), out: stdout, omu: &omu}
	d := &Doors{nft: nft}
	d.Set(nil) // what a killed run left
	go func() {
		for range time.Tick(30 * time.Second) { // the unit loads its rules anew now and then
			d.Check()
		}
	}()
	sc := bufio.NewScanner(stdin)
	for sc.Scan() {
		var m struct {
			Op    string `json:"op"`
			Doors []Door `json:"doors"`
		}
		if json.Unmarshal(sc.Bytes(), &m) != nil {
			continue
		}
		if m.Op == "doors" {
			d.Set(m.Doors)
		} else {
			s.send(append([]byte{}, sc.Bytes()...))
		}
	}
	d.Set(nil)
	s.mu.Lock()
	in := s.in
	s.mu.Unlock()
	if in != nil { // it gives the car its sound back, then ends
		in.Close()
		for i := 0; i < 40; i++ {
			s.mu.Lock()
			gone := s.in == nil
			s.mu.Unlock()
			if gone {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
}

// startRootSide runs rootSide in a process of its own; both ends of its pipes are the caller's.
func startRootSide(conf string) (io.WriteCloser, io.ReadCloser, error) {
	c := exec.Command("/proc/self/exe", "-c", conf, "-rootside")
	c.Stderr = os.Stderr
	in, err := c.StdinPipe()
	if err != nil {
		return nil, nil, err
	}
	out, err := c.StdoutPipe()
	if err == nil {
		err = c.Start()
	}
	if err != nil {
		return nil, nil, err
	}
	go func() { c.Wait(); log.Printf("the root part ended") }()
	return in, out, nil
}

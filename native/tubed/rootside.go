package main

// The one part of kk-tubed that stays root, a process of its own started before the service gives root up. It does two
// things for it and nothing else: it runs carsound.js, as only root may ask the car's media player to play, and it lets
// a phone reach the phone page (page.go) through the unit's firewall. JSON lines on stdin and stdout.

import (
	"bufio"
	"encoding/json"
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
	mu   sync.Mutex
	args []string
	in   io.WriteCloser
	out  io.Writer
	omu  *sync.Mutex
	last time.Time
}

func (s *soundScript) line(b []byte) { s.omu.Lock(); s.out.Write(append(b, '\n')); s.omu.Unlock() }

func (s *soundScript) send(b []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.in == nil {
		if time.Since(s.last) < 2*time.Second { // it ends at once: not in a tight loop
			s.line([]byte(`{"ev":"exit"}`))
			return
		}
		s.last = time.Now()
		c := exec.Command(s.args[0], s.args[1:]...)
		c.Env = append([]string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LANG=C.UTF-8"}, soundEnv()...)
		c.Stderr = logWriter("car sound: ")
		in, err := c.StdinPipe()
		var out io.ReadCloser
		if err == nil {
			out, err = c.StdoutPipe()
		}
		if err == nil {
			err = c.Start()
		}
		if err != nil {
			log.Printf("car sound: %v", err)
			s.line([]byte(`{"ev":"exit"}`))
			return
		}
		s.in = in
		go func() {
			sc := bufio.NewScanner(out)
			for sc.Scan() {
				if json.Valid(sc.Bytes()) { // anything else is the car's library talking
					s.line(append([]byte{}, sc.Bytes()...))
				}
			}
			io.Copy(io.Discard, out)
			c.Wait()
			s.mu.Lock()
			if s.in == in {
				s.in = nil
			}
			s.mu.Unlock()
			s.line([]byte(`{"ev":"exit"}`))
		}()
	}
	s.in.Write(append(b, '\n'))
}

// soundEnv passes the tests' stand-in for the car on.
func soundEnv() (l []string) {
	for _, e := range os.Environ() {
		if strings.HasPrefix(e, "KK_CARSOUND_") {
			l = append(l, e)
		}
	}
	return
}

func rootSide(cfg *Config, stdin io.Reader, stdout io.Writer, nft func(...string) (string, error)) {
	var omu sync.Mutex
	s := &soundScript{args: []string{cfg.Node, filepath.Join(cfg.Dir, "carsound.js")}, out: stdout, omu: &omu}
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

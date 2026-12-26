package main

// The unit's own resolver and default route do not reach the internet. mgu-uplink routes our uid and writes a
// lease (/run/mgu-uplink/lease.json) with the DNS servers to ask. Everything that needs the internet goes
// through here: our own requests, and yt-dlp through a small authenticated proxy on loopback.

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"crypto/tls"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type Lease struct {
	IP        string   `json:"ip"`
	DNS       []string `json:"dns"`
	DNSSource string   `json:"dnsSource"`
}

type Net struct {
	leasePath string
	dialer    net.Dialer
	Client    *http.Client
	mu        sync.Mutex
	names     map[string]looked // addresses looked up in the last minutes, by DNS server and name
}
type looked struct {
	ips []net.IPAddr
	at  time.Time
}

func NewNet(leasePath string) *Net {
	n := &Net{leasePath: leasePath, names: map[string]looked{}}
	tc := trust(authorities(), time.Now)
	tc.ClientSessionCache = tls.NewLRUClientSessionCache(32) // a server seen before: a shorter hello
	n.dialer = net.Dialer{Timeout: 12 * time.Second, KeepAlive: 30 * time.Second}
	n.Client = &http.Client{Transport: &http.Transport{
		DialContext:           n.Dial,
		TLSClientConfig:       tc,
		TLSHandshakeTimeout:   12 * time.Second,
		ResponseHeaderTimeout: 60 * time.Second,
		IdleConnTimeout:       60 * time.Second,
		MaxIdleConnsPerHost:   4,
		Proxy:                 http.ProxyFromEnvironment, // unset on the unit; used by the tests
	}}
	return n
}

func (n *Net) lease() *Lease {
	b, err := os.ReadFile(n.leasePath)
	if err != nil {
		return nil
	}
	var l Lease
	if json.Unmarshal(b, &l) != nil || len(l.DNS) == 0 {
		return nil
	}
	return &l
}

// Online: the uplink has a lease. A machine without mgu-uplink (a test) counts as online.
func (n *Net) Online() bool {
	if n.lease() != nil {
		return true
	}
	_, err := os.Stat("/var/opt/mgu-uplink")
	return err != nil
}

// Reach: YouTube answers now. One small connection, nothing is asked.
func (n *Net) Reach() bool {
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	c, err := n.Dial(ctx, "tcp", "www.youtube.com:443")
	if err != nil {
		return false
	}
	c.Close()
	return true
}

// lookup is host's addresses. known: from the last minutes, which spares each new connection a question.
func (n *Net) lookup(ctx context.Context, host string, known bool) (ips []net.IPAddr, old bool, err error) {
	l := n.lease()
	key := host
	if l != nil {
		key += " " + l.IP + " " + strings.Join(l.DNS, " ") // another network may have other ones
	}
	n.mu.Lock()
	x, ok := n.names[key]
	n.mu.Unlock()
	if known && ok && time.Since(x.at) < 5*time.Minute {
		return x.ips, true, nil
	}
	ips, err = n.resolver(l).LookupIPAddr(ctx, host)
	n.mu.Lock()
	if err != nil {
		delete(n.names, key)
	} else {
		if len(n.names) > 60 {
			clear(n.names)
		}
		n.names[key] = looked{ips, time.Now()}
	}
	n.mu.Unlock()
	return ips, false, err
}

func (n *Net) resolver(l *Lease) *net.Resolver {
	if l == nil {
		return net.DefaultResolver
	}
	var turn atomic.Uint32
	return &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
		d := net.Dialer{Timeout: 4 * time.Second}
		if ip := net.ParseIP(l.DNSSource); ip != nil {
			if strings.HasPrefix(network, "udp") {
				d.LocalAddr = &net.UDPAddr{IP: ip}
			} else {
				d.LocalAddr = &net.TCPAddr{IP: ip}
			}
		}
		s := l.DNS[int(turn.Add(1)-1)%len(l.DNS)]
		return d.DialContext(ctx, network, net.JoinHostPort(s, "53"))
	}}
}

func (n *Net) Dial(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	if net.ParseIP(host) != nil {
		return n.dialer.DialContext(ctx, network, addr)
	}
	ips, old, err := n.lookup(ctx, host, true)
	if err != nil {
		return nil, err
	}
	c, err := n.dialAny(ctx, network, host, port, ips)
	if err != nil && old && ctx.Err() == nil { // they may have changed
		if ips, _, err = n.lookup(ctx, host, false); err != nil {
			return nil, err
		}
		c, err = n.dialAny(ctx, network, host, port, ips)
	}
	return c, err
}

func (n *Net) dialAny(ctx context.Context, network, host, port string, ips []net.IPAddr) (net.Conn, error) {
	// IPv4 first: the uplink leases IPv4 only
	var v4, v6 []string
	for _, ip := range ips {
		if ip.IP.To4() != nil {
			v4 = append(v4, ip.String())
		} else {
			v6 = append(v6, ip.String())
		}
	}
	err := errors.New("no address for " + host)
	for _, ip := range append(v4, v6...) {
		var c net.Conn
		if c, err = n.dialer.DialContext(ctx, network, net.JoinHostPort(ip, port)); err == nil {
			return c, nil
		}
		if ctx.Err() != nil {
			break
		}
	}
	return nil, err
}

func token() string { b := make([]byte, 16); rand.Read(b); return hex.EncodeToString(b) }

// publicAddr: the proxy is for the internet only, never for the car's own networks.
func publicAddr(ip net.IP) bool {
	return !(ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified())
}

// StartProxy serves CONNECT to port 443 for yt-dlp. A password keeps other programs on the unit off our uplink.
func (n *Net) StartProxy() (string, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", err
	}
	pw := token()
	want := "Basic " + base64.StdEncoding.EncodeToString([]byte("kk:"+pw))
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go n.serveProxy(c, want)
		}
	}()
	return "http://kk:" + pw + "@" + ln.Addr().String(), nil
}

func (n *Net) serveProxy(c net.Conn, want string) {
	defer c.Close()
	c.SetDeadline(time.Now().Add(15 * time.Second))
	br := bufio.NewReader(c)
	req, err := http.ReadRequest(br)
	if err != nil {
		return
	}
	if subtle.ConstantTimeCompare([]byte(req.Header.Get("Proxy-Authorization")), []byte(want)) != 1 {
		io.WriteString(c, "HTTP/1.1 407 Proxy Authentication Required\r\nProxy-Authenticate: Basic realm=\"kk\"\r\nContent-Length: 0\r\n\r\n")
		return
	}
	_, port, err := net.SplitHostPort(req.Host)
	if req.Method != http.MethodConnect || err != nil || port != "443" {
		io.WriteString(c, "HTTP/1.1 403 Forbidden\r\nContent-Length: 0\r\n\r\n")
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 14*time.Second)
	up, err := n.Dial(ctx, "tcp", req.Host)
	cancel()
	if err != nil {
		io.WriteString(c, "HTTP/1.1 502 Bad Gateway\r\nContent-Length: 0\r\n\r\n")
		return
	}
	defer up.Close()
	if a, ok := up.RemoteAddr().(*net.TCPAddr); !ok || !publicAddr(a.IP) {
		io.WriteString(c, "HTTP/1.1 403 Forbidden\r\nContent-Length: 0\r\n\r\n")
		return
	}
	c.SetDeadline(time.Time{})
	io.WriteString(c, "HTTP/1.1 200 Connection established\r\n\r\n")
	done := make(chan struct{}, 2)
	go func() { io.Copy(up, br); done <- struct{}{} }()
	go func() { io.Copy(c, up); done <- struct{}{} }()
	<-done
}

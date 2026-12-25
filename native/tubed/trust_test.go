package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/x509roots/fallback/bundle"
)

// server is a TLS server for www.youtube.com whose certificate holds from..to; it gives its address and its authority.
func server(t *testing.T, from, to time.Time) (string, *x509.CertPool) {
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	ca := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "ca"}, NotBefore: from.AddDate(-5, 0, 0), NotAfter: to.AddDate(5, 0, 0),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	cad, err := x509.CreateCertificate(rand.Reader, ca, ca, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	ca, _ = x509.ParseCertificate(cad)
	leaf := &x509.Certificate{SerialNumber: big.NewInt(2), DNSNames: []string{"www.youtube.com"}, NotBefore: from, NotAfter: to,
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	ld, err := x509.CreateCertificate(rand.Reader, leaf, ca, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{ld}, PrivateKey: key}}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() { c.(*tls.Conn).Handshake(); c.Close() }()
		}
	}()
	pool := x509.NewCertPool()
	pool.AddCert(ca)
	return ln.Addr().String(), pool
}

func TestTrustWithTheCarsClock(t *testing.T) {
	from := time.Date(2027, 3, 1, 0, 0, 0, 0, time.UTC)
	to := from.AddDate(0, 0, 80)
	addr, pool := server(t, from, to)
	day := 24 * time.Hour
	try := func(host string, roots *x509.CertPool, now time.Time) error {
		c := trust(roots, func() time.Time { return now })
		c.ServerName = host
		conn, err := tls.Dial("tcp", addr, c)
		if err == nil {
			conn.Close()
		}
		return err
	}
	for _, x := range []struct {
		what string
		host string
		pool *x509.CertPool
		now  time.Time
		ok   bool
	}{
		{"the right time", "www.youtube.com", pool, from.Add(30 * day), true},
		{"a clock some days behind", "www.youtube.com", pool, from.Add(-5 * day), true},
		{"a clock years behind, early in a start", "www.youtube.com", pool, time.Date(2019, 1, 1, 0, 0, 0, 0, time.UTC), true},
		{"a clock some days ahead", "www.youtube.com", pool, to.Add(5 * day), true},
		{"a certificate long run out", "www.youtube.com", pool, to.Add(60 * day), false},
		{"a certificate far from its start", "www.youtube.com", pool, from.Add(-30 * day), false},
		{"another server's certificate", "www.google.com", pool, from.Add(30 * day), false},
		{"another server's certificate, clock wrong", "www.google.com", pool, from.Add(-5 * day), false},
		{"an unknown authority", "www.youtube.com", authorities(), from.Add(30 * day), false},
		{"an unknown authority, clock wrong", "www.youtube.com", authorities(), from.Add(-5 * day), false},
	} {
		if err := try(x.host, x.pool, x.now); (err == nil) != x.ok {
			t.Errorf("%s: %v", x.what, err)
		}
	}
}

// A head unit has a store, an old one. Go's own fallback list counts only where there is none, so ours is added.
func TestAuthoritiesOnTopOfAnOldStore(t *testing.T) {
	pool, n := authorities(), 0
	for r := range bundle.Roots() {
		c, err := x509.ParseCertificate(r.Certificate)
		if err != nil || r.Constraint != nil {
			continue
		}
		if _, err := c.Verify(x509.VerifyOptions{Roots: pool, CurrentTime: c.NotBefore.Add(time.Hour), KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageAny}}); err != nil {
			t.Errorf("%s: %v", c.Subject, err)
		}
		if strings.HasPrefix(c.Subject.CommonName, "GTS Root") { // YouTube's
			n++
		}
	}
	if n == 0 {
		t.Fatal("Google's authorities are not in the list")
	}
}

func TestPlainErrorsFitTheScreen(t *testing.T) {
	long := "https://www.youtube.com/api/lounge/pairing/generate_screen_id?enable_screen_id_secret_generation=true"
	for _, e := range []error{x509.UnknownAuthorityError{}, &tls.CertificateVerificationError{Err: x509.CertificateInvalidError{Reason: x509.Expired}},
		&net.DNSError{Err: "no such host", Name: "www.youtube.com"}, os.ErrDeadlineExceeded, errors.New("EOF")} {
		s := plain(&url.Error{Op: "Get", URL: long, Err: e})
		if strings.Contains(s, "http") || len(s) > 110 {
			t.Errorf("%v: %q", e, s)
		}
	}
	if s := plain(fmt.Errorf("no TV code")); s != "no TV code" {
		t.Error(s)
	}
}

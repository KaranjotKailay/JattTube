package main

// Which servers to trust. The head unit's own list of authorities is as old as its firmware, and its clock may be days
// off (years, early in a start). So: today's authorities, shipped in this program, on top of the unit's, and a
// certificate's dates checked with some room for the clock.

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"net/url"
	"strings"
	"syscall"
	"time"

	"golang.org/x/crypto/x509roots/fallback/bundle"
)

const clockRoom = 14 * 24 * time.Hour

// built: this program is not older than this, so a clock before it is wrong. Move it on with a release.
var built = time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC)

func authorities() *x509.CertPool {
	pool, err := x509.SystemCertPool()
	if err != nil {
		pool = x509.NewCertPool()
	}
	for r := range bundle.Roots() {
		c, err := x509.ParseCertificate(r.Certificate)
		if err != nil {
			continue
		}
		if r.Constraint == nil {
			pool.AddCert(c)
		} else {
			pool.AddCertWithConstraint(c, r.Constraint)
		}
	}
	return pool
}

// checkTime is the time to check a certificate at: now, or the nearest moment it is valid when the clock can be to blame.
func checkTime(leaf *x509.Certificate, now time.Time) time.Time {
	switch {
	case now.Before(leaf.NotBefore) && (now.Before(built) || leaf.NotBefore.Sub(now) < clockRoom):
		return leaf.NotBefore.Add(time.Minute)
	case now.After(leaf.NotAfter) && now.Sub(leaf.NotAfter) < clockRoom:
		return leaf.NotAfter.Add(-time.Minute)
	}
	return now
}

// trust is a TLS configuration that checks every server's chain and name, as Go does, with the above.
func trust(roots *x509.CertPool, now func() time.Time) *tls.Config {
	return &tls.Config{
		InsecureSkipVerify: true, // VerifyConnection does it, on every connection
		VerifyConnection: func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 0 || cs.ServerName == "" {
				return errors.New("the server did not say who it is")
			}
			leaf, inter := cs.PeerCertificates[0], x509.NewCertPool()
			for _, c := range cs.PeerCertificates[1:] {
				inter.AddCert(c)
			}
			_, err := leaf.Verify(x509.VerifyOptions{Roots: roots, Intermediates: inter, DNSName: cs.ServerName, CurrentTime: checkTime(leaf, now())})
			return err
		},
	}
}

// plain says what went wrong in words that fit the car's screen; the log keeps the whole error.
func plain(err error) string {
	var (
		ua x509.UnknownAuthorityError
		in x509.CertificateInvalidError
		hn x509.HostnameError
		dn *net.DNSError
		ne net.Error
		ue *url.Error
	)
	switch {
	case errors.As(err, &ua), errors.As(err, &hn):
		return "This network does not lead to the real YouTube (certificate not trusted). Try another network"
	case errors.As(err, &in):
		return "YouTube's certificate does not fit the car's clock. Check the date and time"
	case errors.As(err, &dn):
		return "The address of YouTube was not found. Check the phone's hotspot"
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &ne) && ne.Timeout():
		return "YouTube did not answer in time. Check the phone's hotspot"
	case errors.Is(err, syscall.ENETUNREACH), errors.Is(err, syscall.EHOSTUNREACH), errors.Is(err, syscall.ECONNREFUSED):
		return "YouTube cannot be reached. Check the phone's hotspot"
	case errors.As(err, &ue): // without the address, which filled the screen
		return "No connection to YouTube: " + strings.TrimSpace(ue.Err.Error())
	}
	return err.Error()
}

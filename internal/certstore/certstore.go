// Package certstore finds the newest valid Let's Encrypt certificate this machine already has: in the Windows
// certificate store (where win-acme, Certify The Web and similar clients put them), or in certbot's
// /etc/letsencrypt/live elsewhere. On Windows the private key stays in the store: signatures are made by
// Windows (CNG), so non-exportable keys work.
package certstore

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Info describes the certificate in use.
type Info struct {
	Subject  string    `json:"subject"`
	Names    []string  `json:"names"`
	Issuer   string    `json:"issuer"`
	NotAfter time.Time `json:"notAfter"`
	Source   string    `json:"source"`
}

// ErrNone means no usable Let's Encrypt certificate was found.
var ErrNone = errors.New("no valid Let's Encrypt certificate with a usable private key was found")

// IsLetsEncrypt reports a certificate issued by Let's Encrypt (any of its intermediates, staging included).
func IsLetsEncrypt(c *x509.Certificate) bool {
	for _, o := range c.Issuer.Organization {
		if strings.Contains(strings.ToLower(o), "let's encrypt") || strings.Contains(strings.ToLower(o), "(staging)") {
			return true
		}
	}
	return false
}

// usable: Let's Encrypt, valid now, for a server, and covering host when one is given.
func usable(c *x509.Certificate, host string, now time.Time) bool {
	return IsLetsEncrypt(c) && unusableReason(c, host, now) == ""
}

// unusableReason says why a certificate can't be used ("" if it can).
func unusableReason(c *x509.Certificate, host string, now time.Time) string {
	switch {
	case now.Before(c.NotBefore):
		return "not valid yet"
	case now.After(c.NotAfter):
		return "expired " + c.NotAfter.Format("2006-01-02")
	case host != "" && c.VerifyHostname(host) != nil:
		return "not for " + host
	}
	if !serverAuth(c) {
		return "not a server certificate"
	}
	return ""
}

func serverAuth(c *x509.Certificate) bool {
	if len(c.ExtKeyUsage) > 0 {
		ok := false
		for _, u := range c.ExtKeyUsage {
			if u == x509.ExtKeyUsageServerAuth || u == x509.ExtKeyUsageAny {
				ok = true
			}
		}
		return ok
	}
	return true
}

// Load returns the newest usable certificate (latest NotBefore), with its chain.
func Load(host string) (*tls.Certificate, Info, error) {
	return load(strings.TrimSpace(host))
}

func describe(c *x509.Certificate, source string) Info {
	names := append([]string{}, c.DNSNames...)
	for _, ip := range c.IPAddresses {
		names = append(names, ip.String())
	}
	issuer := c.Issuer.CommonName
	if len(c.Issuer.Organization) > 0 {
		issuer = fmt.Sprintf("%s (%s)", c.Issuer.CommonName, c.Issuer.Organization[0])
	}
	return Info{Subject: c.Subject.CommonName, Names: names, Issuer: issuer, NotAfter: c.NotAfter, Source: source}
}

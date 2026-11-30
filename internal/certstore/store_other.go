//go:build !windows

package certstore

import (
	"crypto/tls"
	"crypto/x509"
	"os"
	"path/filepath"
	"time"
)

// LiveDir is where certbot keeps the current certificates.
var LiveDir = "/etc/letsencrypt/live"

func load(host string) (*tls.Certificate, Info, error) {
	dirs, _ := filepath.Glob(filepath.Join(LiveDir, "*"))
	var best *tls.Certificate
	var bestLeaf *x509.Certificate
	var bestDir string
	now := time.Now()
	for _, d := range dirs {
		c, err := tls.LoadX509KeyPair(filepath.Join(d, "fullchain.pem"), filepath.Join(d, "privkey.pem"))
		if err != nil {
			continue
		}
		leaf, err := x509.ParseCertificate(c.Certificate[0])
		if err != nil || !usable(leaf, host, now) {
			continue
		}
		if bestLeaf == nil || leaf.NotBefore.After(bestLeaf.NotBefore) {
			cc := c
			cc.Leaf = leaf
			best, bestLeaf, bestDir = &cc, leaf, d
		}
	}
	if best == nil {
		if _, err := os.Stat(LiveDir); err != nil {
			return nil, Info{}, ErrNone
		}
		return nil, Info{}, ErrNone
	}
	return best, describe(bestLeaf, bestDir), nil
}

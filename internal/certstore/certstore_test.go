//go:build !windows

package certstore

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func writeCert(t *testing.T, dir, name string, issuerOrg string, notBefore time.Time, dns string) {
	t.Helper()
	caKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	ca := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "R11", Organization: []string{issuerOrg}},
		NotBefore: notBefore.Add(-time.Hour), NotAfter: notBefore.AddDate(1, 0, 0), IsCA: true, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageCertSign}
	caDER, _ := x509.CreateCertificate(rand.Reader, ca, ca, &caKey.PublicKey, caKey)
	caCert, _ := x509.ParseCertificate(caDER)
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	leaf := &x509.Certificate{SerialNumber: big.NewInt(notBefore.Unix()), Subject: pkix.Name{CommonName: dns},
		DNSNames: []string{dns}, NotBefore: notBefore, NotAfter: notBefore.AddDate(0, 0, 90),
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, KeyUsage: x509.KeyUsageDigitalSignature}
	der, _ := x509.CreateCertificate(rand.Reader, leaf, caCert, &key.PublicKey, caKey)
	d := filepath.Join(dir, name)
	_ = os.MkdirAll(d, 0o755)
	chain := append(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})...)
	kb, _ := x509.MarshalECPrivateKey(key)
	_ = os.WriteFile(filepath.Join(d, "fullchain.pem"), chain, 0o644)
	_ = os.WriteFile(filepath.Join(d, "privkey.pem"), pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kb}), 0o600)
}

func TestNewestLetsEncrypt(t *testing.T) {
	dir := t.TempDir()
	LiveDir = dir
	now := time.Now()
	writeCert(t, dir, "old", "Let's Encrypt", now.AddDate(0, 0, -60), "scanner.example.com")
	writeCert(t, dir, "new", "Let's Encrypt", now.AddDate(0, 0, -2), "scanner.example.com")
	writeCert(t, dir, "other-ca", "Some Other CA", now.AddDate(0, 0, -1), "scanner.example.com")
	writeCert(t, dir, "expired", "Let's Encrypt", now.AddDate(0, 0, -200), "scanner.example.com")
	writeCert(t, dir, "other-name", "Let's Encrypt", now.AddDate(0, 0, -1), "mesh.example.org")

	c, info, err := Load("scanner.example.com")
	if err != nil {
		t.Fatal(err)
	}
	if info.Source != filepath.Join(dir, "new") || len(c.Certificate) != 2 {
		t.Fatalf("picked %s with %d certs", info.Source, len(c.Certificate))
	}
	// without a name filter the newest of all Let's Encrypt certificates wins
	_, info, _ = Load("")
	if info.Source != filepath.Join(dir, "other-name") {
		t.Fatalf("no filter picked %s", info.Source)
	}
	if _, _, err := Load("nothing.example.net"); err != ErrNone {
		t.Fatalf("no match: %v", err)
	}
}

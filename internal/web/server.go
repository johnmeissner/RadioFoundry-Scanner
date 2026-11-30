package web

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"log"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/johnmeissner/radiofoundry-scanner/internal/app"
	"github.com/johnmeissner/radiofoundry-scanner/internal/certstore"
)

// Server runs the dashboard and restarts it when the address or HTTPS setting changes.
type Server struct {
	a       *app.App
	auth    *Auth
	handler http.Handler

	mu       sync.Mutex
	srv      *http.Server
	addr     string
	https    bool
	bound    string
	cert     atomic.Pointer[tls.Certificate]
	certInfo certstore.Info
	certKey  string // the settings the certificate was chosen with
	refresh  sync.Once

	// Set by main: whether this copy shows a tray icon, and how to quit it.
	HasTray bool
	Quit    func()
}

// NewServer makes the dashboard server.
func NewServer(a *app.App) *Server {
	s := &Server{a: a, auth: NewAuth(a.Store)}
	s.handler = Handler(a, s)
	return s
}

// Start listens with the current settings.
func (s *Server) Start() error {
	cfg := s.a.Store.Get()
	return s.listen(cfg.Listen, cfg.HTTPS)
}

func (s *Server) listen(addr string, https bool) error {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("dashboard on %s: %w", addr, err)
	}
	srv := &http.Server{Handler: s.handler, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute}
	if https {
		if err := s.loadCertificate(); err != nil {
			ln.Close()
			return fmt.Errorf("HTTPS certificate: %w", err)
		}
		srv.TLSConfig = &tls.Config{MinVersion: tls.VersionTLS12,
			GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) { return s.cert.Load(), nil }}
		ln = tls.NewListener(ln, srv.TLSConfig)
		s.refresh.Do(func() { go s.refreshLoop() })
	}
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Printf("dashboard: %v", err)
		}
	}()
	s.mu.Lock()
	s.srv, s.addr, s.https, s.bound = srv, addr, https, ln.Addr().String()
	s.mu.Unlock()
	return nil
}

// loadCertificate picks the certificate the settings ask for: the newest Let's Encrypt certificate this machine
// has (falling back to a self-signed one), or a self-signed one.
func (s *Server) loadCertificate() error {
	cfg := s.a.Store.Get()
	key := cfg.HTTPSCert + "|" + cfg.HTTPSHost
	why := ""
	if cfg.HTTPSCert == "letsencrypt" {
		c, info, err := certstore.Load(cfg.HTTPSHost)
		if err == nil {
			old := s.cert.Load()
			s.cert.Store(c)
			s.mu.Lock()
			s.certInfo, s.certKey = info, key
			s.mu.Unlock()
			if old == nil || old.Leaf == nil || old.Leaf.SerialNumber.Cmp(c.Leaf.SerialNumber) != 0 {
				s.a.Log.Infof("dashboard: HTTPS certificate %s (%s), valid to %s, from %s", info.Subject,
					info.Issuer, info.NotAfter.Format("2006-01-02"), info.Source)
			}
			return nil
		}
		s.a.Log.Warnf("dashboard: %v; using a self-signed certificate", err)
		why = err.Error()
	}
	c, err := s.certificate()
	if err != nil {
		return err
	}
	s.cert.Store(&c)
	leaf, _ := x509.ParseCertificate(c.Certificate[0])
	info := certstore.Info{Subject: leaf.Subject.CommonName, Issuer: "self-signed", NotAfter: leaf.NotAfter,
		Source: filepath.Join(cfg.DataDir, "dashboard-cert.pem")}
	if why != "" {
		info.Source += ". Let's Encrypt certificate not used: " + why
	}
	s.mu.Lock()
	s.certInfo, s.certKey = info, key
	s.mu.Unlock()
	return nil
}

// refreshLoop picks up renewed certificates (clients renew about 30 days before expiry) without a restart.
func (s *Server) refreshLoop() {
	t := time.NewTicker(6 * time.Hour)
	defer t.Stop()
	for range t.C {
		s.mu.Lock()
		on := s.https
		s.mu.Unlock()
		if on {
			if err := s.loadCertificate(); err != nil {
				s.a.Log.Warnf("dashboard: certificate refresh: %v", err)
			}
		}
	}
}

// CertInfo describes the HTTPS certificate in use (zero when HTTPS is off).
func (s *Server) CertInfo() *certstore.Info {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.https {
		return nil
	}
	i := s.certInfo
	return &i
}

// Apply restarts on a new address or HTTPS setting; on failure the old one keeps running.
func (s *Server) Apply() {
	cfg := s.a.Store.Get()
	s.mu.Lock()
	if cfg.HTTPS && s.https && cfg.Listen == s.addr && cfg.HTTPSCert+"|"+cfg.HTTPSHost != s.certKey {
		s.mu.Unlock()
		if err := s.loadCertificate(); err != nil { // a new certificate choice: swap it in place
			s.a.Log.Errorf("dashboard: %v", err)
		}
		return
	}
	same := cfg.Listen == s.addr && cfg.HTTPS == s.https
	old := s.srv
	oldAddr, oldHTTPS := s.addr, s.https
	s.mu.Unlock()
	if same {
		return
	}
	time.Sleep(300 * time.Millisecond) // let the reply that saved the settings go out
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	_ = old.Shutdown(ctx)
	cancel()
	if err := s.listen(cfg.Listen, cfg.HTTPS); err != nil {
		s.a.Log.Errorf("%v; staying on %s", err, oldAddr)
		if err := s.listen(oldAddr, oldHTTPS); err != nil {
			s.a.Log.Errorf("dashboard: %v", err)
		}
		return
	}
	s.a.Log.Infof("dashboard now on %s", s.URLs()[0])
}

// Shutdown stops the server.
func (s *Server) Shutdown(ctx context.Context) error {
	s.mu.Lock()
	srv := s.srv
	s.mu.Unlock()
	if srv == nil {
		return nil
	}
	return srv.Shutdown(ctx)
}

// URLs lists where the dashboard can be reached: this PC first, then each interface address.
func (s *Server) URLs() []string {
	s.mu.Lock()
	bound, https := s.bound, s.https
	s.mu.Unlock()
	scheme := "http"
	if https {
		scheme = "https"
	}
	host, port, err := net.SplitHostPort(bound)
	if err != nil {
		return []string{scheme + "://" + bound}
	}
	ip := net.ParseIP(host)
	if ip != nil && !ip.IsUnspecified() {
		return []string{fmt.Sprintf("%s://%s", scheme, net.JoinHostPort(host, port))}
	}
	out := []string{fmt.Sprintf("%s://127.0.0.1:%s", scheme, port)}
	if ci := s.CertInfo(); ci != nil && ci.Issuer != "self-signed" {
		for _, n := range ci.Names { // the names the certificate is valid for: no browser warning there
			if net.ParseIP(n) == nil && !strings.HasPrefix(n, "*.") {
				out = append(out, fmt.Sprintf("%s://%s", scheme, net.JoinHostPort(n, port)))
			}
		}
	}
	for _, a := range interfaceIPs() {
		out = append(out, fmt.Sprintf("%s://%s", scheme, net.JoinHostPort(a.String(), port)))
	}
	return out
}

func interfaceIPs() []net.IP {
	var out []net.IP
	ifaces, _ := net.Interfaces()
	for _, ifc := range ifaces {
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, _ := ifc.Addrs()
		for _, a := range addrs {
			if ipn, ok := a.(*net.IPNet); ok && ipn.IP.To4() != nil && !ipn.IP.IsLinkLocalUnicast() {
				out = append(out, ipn.IP.To4())
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].String() < out[j].String() })
	return out
}

// certificate loads or makes a self-signed certificate for this PC's names and addresses.
func (s *Server) certificate() (tls.Certificate, error) {
	dir := s.a.Store.Get().DataDir
	certPath, keyPath := filepath.Join(dir, "dashboard-cert.pem"), filepath.Join(dir, "dashboard-key.pem")
	if c, err := tls.LoadX509KeyPair(certPath, keyPath); err == nil {
		if leaf, err := x509.ParseCertificate(c.Certificate[0]); err == nil && time.Now().Before(leaf.NotAfter) &&
			coversAll(leaf) {
			return c, nil
		}
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, err
	}
	serial, _ := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 120))
	host, _ := os.Hostname()
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: "RadioFoundry Scanner " + host},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().AddDate(5, 0, 0),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     []string{"localhost"},
		IPAddresses:  append([]net.IP{net.IPv4(127, 0, 0, 1)}, interfaceIPs()...),
	}
	if host != "" {
		tmpl.DNSNames = append(tmpl.DNSNames, host)
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return tls.Certificate{}, err
	}
	kb, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return tls.Certificate{}, err
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kb})
	_ = os.WriteFile(certPath, certPEM, 0o644)
	_ = os.WriteFile(keyPath, keyPEM, 0o600)
	return tls.X509KeyPair(certPEM, keyPEM)
}

// coversAll reports the certificate names every current interface address (so a new address gets a new one).
func coversAll(c *x509.Certificate) bool {
	for _, ip := range interfaceIPs() {
		found := false
		for _, have := range c.IPAddresses {
			if have.Equal(ip) {
				found = true
			}
		}
		if !found {
			return false
		}
	}
	return true
}

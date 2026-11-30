package web

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/johnmeissner/radiofoundry-scanner/internal/config"
)

const (
	cookieName  = "rfs_session"
	sessionLife = 30 * 24 * time.Hour
	pbkdfIter   = 210000
	minPassword = 8
)

// pbkdf2 is PBKDF2-HMAC-SHA256 (RFC 8018), one 32-byte block.
func pbkdf2(password, salt []byte, iter int) []byte {
	mac := hmac.New(sha256.New, password)
	mac.Write(salt)
	mac.Write([]byte{0, 0, 0, 1})
	u := mac.Sum(nil)
	out := append([]byte{}, u...)
	for i := 1; i < iter; i++ {
		mac.Reset()
		mac.Write(u)
		u = mac.Sum(u[:0])
		for k := range out {
			out[k] ^= u[k]
		}
	}
	return out
}

// HashPassword returns "pbkdf2-sha256$iter$salt$hash".
func HashPassword(pw string) string {
	salt := make([]byte, 16)
	_, _ = rand.Read(salt)
	h := pbkdf2([]byte(pw), salt, pbkdfIter)
	return fmt.Sprintf("pbkdf2-sha256$%d$%s$%s", pbkdfIter, base64.RawStdEncoding.EncodeToString(salt),
		base64.RawStdEncoding.EncodeToString(h))
}

// CheckPassword compares in constant time.
func CheckPassword(stored, pw string) bool {
	p := strings.Split(stored, "$")
	if len(p) != 4 || p[0] != "pbkdf2-sha256" {
		return false
	}
	iter, err := strconv.Atoi(p[1])
	if err != nil || iter < 1000 || iter > 10_000_000 {
		return false
	}
	salt, err1 := base64.RawStdEncoding.DecodeString(p[2])
	want, err2 := base64.RawStdEncoding.DecodeString(p[3])
	if err1 != nil || err2 != nil {
		return false
	}
	return subtle.ConstantTimeCompare(pbkdf2([]byte(pw), salt, iter), want) == 1
}

// Auth guards the dashboard for anything that isn't the PC itself.
type Auth struct {
	store *config.Store
	mu    sync.Mutex
	sess  map[string]time.Time
	fails map[string]*failure
}

type failure struct {
	n     int
	until time.Time
}

// NewAuth makes the guard.
func NewAuth(store *config.Store) *Auth {
	return &Auth{store: store, sess: map[string]time.Time{}, fails: map[string]*failure{}}
}

func clientIP(r *http.Request) net.IP {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	return net.ParseIP(host)
}

// Local reports a request from this PC that may skip the password.
func (au *Auth) Local(r *http.Request) bool {
	ip := clientIP(r)
	return ip != nil && ip.IsLoopback() && au.store.Get().LocalNoPassword
}

func (au *Auth) session(r *http.Request) bool {
	c, err := r.Cookie(cookieName)
	if err != nil {
		return false
	}
	au.mu.Lock()
	defer au.mu.Unlock()
	exp, ok := au.sess[c.Value]
	if !ok || time.Now().After(exp) {
		delete(au.sess, c.Value)
		return false
	}
	return true
}

// Allowed reports the request may use the dashboard.
func (au *Auth) Allowed(r *http.Request) bool { return au.Local(r) || au.session(r) }

func (au *Auth) newSession(w http.ResponseWriter, r *http.Request) {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	tok := hex.EncodeToString(b)
	au.mu.Lock()
	now := time.Now()
	for k, exp := range au.sess {
		if now.After(exp) {
			delete(au.sess, k)
		}
	}
	au.sess[tok] = now.Add(sessionLife)
	au.mu.Unlock()
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: tok, Path: "/", HttpOnly: true,
		SameSite: http.SameSiteStrictMode, Secure: r.TLS != nil, MaxAge: int(sessionLife.Seconds())})
}

// Login checks a password; too many failures from one address lock it out for a while.
func (au *Auth) Login(w http.ResponseWriter, r *http.Request, pw string) error {
	key := clientIP(r).String()
	au.mu.Lock()
	f := au.fails[key]
	if f != nil && time.Now().Before(f.until) {
		au.mu.Unlock()
		return fmt.Errorf("too many attempts: try again in %d s", int(time.Until(f.until).Seconds())+1)
	}
	au.mu.Unlock()
	stored := au.store.Get().PasswordHash
	if stored == "" {
		return errors.New("no password set: set one on the PC running RadioFoundry Scanner (Settings > Remote)")
	}
	if !CheckPassword(stored, pw) {
		au.mu.Lock()
		if f == nil {
			f = &failure{}
			au.fails[key] = f
		}
		f.n++
		if f.n >= 5 {
			f.until = time.Now().Add(time.Duration(f.n-4) * time.Minute)
		}
		au.mu.Unlock()
		return errors.New("wrong password")
	}
	au.mu.Lock()
	delete(au.fails, key)
	au.mu.Unlock()
	au.newSession(w, r)
	return nil
}

// Logout ends the request's session.
func (au *Auth) Logout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(cookieName); err == nil {
		au.mu.Lock()
		delete(au.sess, c.Value)
		au.mu.Unlock()
	}
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: "", Path: "/", MaxAge: -1})
}

// SetPassword changes the password. From another device the current one is needed. Every session ends; the
// caller's continues with a new one.
func (au *Auth) SetPassword(w http.ResponseWriter, r *http.Request, current, next string) error {
	if len(next) < minPassword {
		return fmt.Errorf("use at least %d characters", minPassword)
	}
	cfg := au.store.Get()
	ip := clientIP(r)
	local := ip != nil && ip.IsLoopback()
	if cfg.PasswordHash != "" && !local && !CheckPassword(cfg.PasswordHash, current) {
		return errors.New("the current password is wrong")
	}
	cfg.PasswordHash = HashPassword(next)
	if err := au.store.Set(cfg); err != nil {
		return err
	}
	au.mu.Lock()
	au.sess = map[string]time.Time{}
	au.mu.Unlock()
	if !local {
		au.newSession(w, r)
	}
	return nil
}

package web

import (
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/johnmeissner/radiofoundry-scanner/internal/app"
	"github.com/johnmeissner/radiofoundry-scanner/internal/config"
	"github.com/johnmeissner/radiofoundry-scanner/internal/thinline"
)

func TestPBKDF2Vector(t *testing.T) {
	// RFC 7914 / common PBKDF2-HMAC-SHA256 vectors
	got := hex.EncodeToString(pbkdf2([]byte("password"), []byte("salt"), 1))
	if got != "120fb6cffcf8b32c43e7225256c4f837a86548c92ccc35480805987cb70be17b" {
		t.Fatalf("1 iteration: %s", got)
	}
	got = hex.EncodeToString(pbkdf2([]byte("password"), []byte("salt"), 4096))
	if got != "c5e478d59288c841aa530db6845c4c8d962893a001ce4e11a4963873aa98134a" {
		t.Fatalf("4096 iterations: %s", got)
	}
	h := HashPassword("correct horse")
	if !CheckPassword(h, "correct horse") || CheckPassword(h, "wrong") {
		t.Fatal("hash check")
	}
}

type rig struct {
	h     http.Handler
	store *config.Store
}

func newRig(t *testing.T) *rig {
	store, err := config.Open(filepath.Join(t.TempDir(), "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	c := store.Get()
	c.AutoConnect = false
	c.Servers = []thinline.Server{{Name: "A", URL: "https://x", APIKey: "SECRETKEY", SystemID: 1, Enabled: true}}
	_ = store.Set(c)
	a := app.New(store)
	s := NewServer(a)
	return &rig{h: s.handler, store: store}
}

func (r *rig) do(method, path, from, body, cookie string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.RemoteAddr = from + ":5555"
	req.Host = "scanner:8095"
	if method == http.MethodPost {
		req.Header.Set("X-RFS", "1")
		req.Header.Set("Content-Type", "application/json")
	}
	if cookie != "" {
		req.Header.Set("Cookie", cookie)
	}
	w := httptest.NewRecorder()
	r.h.ServeHTTP(w, req)
	return w
}

func TestLocalOpenRemoteLocked(t *testing.T) {
	r := newRig(t)
	if w := r.do("GET", "/api/state", "127.0.0.1", "", ""); w.Code != 200 {
		t.Fatalf("local state: %d", w.Code)
	}
	if w := r.do("GET", "/api/state", "192.168.1.50", "", ""); w.Code != 401 {
		t.Fatalf("remote without login: %d", w.Code)
	}
	if w := r.do("GET", "/", "192.168.1.50", "", ""); w.Code != 302 || w.Header().Get("Location") != "/login" {
		t.Fatalf("remote page: %d %s", w.Code, w.Header().Get("Location"))
	}
	// no password yet: remote login refused
	if w := r.do("POST", "/api/login", "192.168.1.50", `{"password":"anything1"}`, ""); w.Code != 401 ||
		!strings.Contains(w.Body.String(), "no password set") {
		t.Fatalf("login without password: %d %s", w.Code, w.Body.String())
	}
}

func TestLoginFlowAndMasking(t *testing.T) {
	r := newRig(t)
	if w := r.do("POST", "/api/password", "127.0.0.1", `{"new":"short"}`, ""); w.Code != 400 {
		t.Fatalf("short password accepted: %d", w.Code)
	}
	if w := r.do("POST", "/api/password", "127.0.0.1", `{"new":"s3cret-pass"}`, ""); w.Code != 200 {
		t.Fatalf("set password: %d %s", w.Code, w.Body.String())
	}
	if w := r.do("POST", "/api/login", "10.0.0.9", `{"password":"nope-nope"}`, ""); w.Code != 401 {
		t.Fatalf("wrong password: %d", w.Code)
	}
	w := r.do("POST", "/api/login", "10.0.0.9", `{"password":"s3cret-pass"}`, "")
	if w.Code != 200 {
		t.Fatalf("login: %d %s", w.Code, w.Body.String())
	}
	cookie := strings.Split(w.Header().Get("Set-Cookie"), ";")[0]
	st := r.do("GET", "/api/state", "10.0.0.9", "", cookie)
	if st.Code != 200 {
		t.Fatalf("state with session: %d", st.Code)
	}
	if strings.Contains(st.Body.String(), "SECRETKEY") || strings.Contains(st.Body.String(), "pbkdf2") {
		t.Fatal("API key or password hash sent to the browser")
	}
	// saving the masked settings back keeps the key
	var snap struct{ Config config.Config }
	_ = json.Unmarshal(st.Body.Bytes(), &snap)
	b, _ := json.Marshal(snap.Config)
	if w := r.do("POST", "/api/config", "10.0.0.9", string(b), cookie); w.Code != 200 {
		t.Fatalf("save: %d %s", w.Code, w.Body.String())
	}
	if c := r.store.Get(); c.Servers[0].APIKey != "SECRETKEY" || c.PasswordHash == "" {
		t.Fatalf("after save: key %q, hash set %v", c.Servers[0].APIKey, c.PasswordHash != "")
	}
	// remote password change needs the current one
	if w := r.do("POST", "/api/password", "10.0.0.9", `{"current":"bad","new":"another-pass"}`, cookie); w.Code != 400 {
		t.Fatalf("remote change without current: %d", w.Code)
	}
	// logout ends the session
	r.do("POST", "/api/logout", "10.0.0.9", "", cookie)
	if w := r.do("GET", "/api/state", "10.0.0.9", "", cookie); w.Code != 401 {
		t.Fatalf("after logout: %d", w.Code)
	}
}

func TestLockout(t *testing.T) {
	r := newRig(t)
	r.do("POST", "/api/password", "127.0.0.1", `{"new":"s3cret-pass"}`, "")
	for i := 0; i < 5; i++ {
		r.do("POST", "/api/login", "10.0.0.7", `{"password":"guess"}`, "")
	}
	w := r.do("POST", "/api/login", "10.0.0.7", `{"password":"s3cret-pass"}`, "")
	if w.Code != 401 || !strings.Contains(w.Body.String(), "too many") {
		t.Fatalf("not locked out: %d %s", w.Code, w.Body.String())
	}
	if w := r.do("POST", "/api/login", "10.0.0.8", `{"password":"s3cret-pass"}`, ""); w.Code != 200 {
		t.Fatalf("another address locked out too: %d", w.Code)
	}
}

func TestCrossOriginRefused(t *testing.T) {
	r := newRig(t)
	req := httptest.NewRequest("POST", "/api/connect", nil)
	req.RemoteAddr = "127.0.0.1:1"
	req.Host = "127.0.0.1:8095"
	req.Header.Set("Origin", "http://evil.example")
	req.Header.Set("X-RFS", "1")
	w := httptest.NewRecorder()
	r.h.ServeHTTP(w, req)
	if w.Code != 403 {
		t.Fatalf("cross-origin POST: %d", w.Code)
	}
}

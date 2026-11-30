package thinline

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func parts(t *testing.T, body []byte, ct string) (map[string]string, []byte, string) {
	t.Helper()
	_, params, err := mime.ParseMediaType(ct)
	if err != nil {
		t.Fatal(err)
	}
	mr := multipart.NewReader(bytes.NewReader(body), params["boundary"])
	fields := map[string]string{}
	var audio []byte
	var name string
	for {
		p, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(p)
		if p.FormName() == "audio" {
			audio, name = b, p.FileName()
		} else {
			fields[p.FormName()] = string(b)
		}
	}
	return fields, audio, name
}

func TestBodyFields(t *testing.T) {
	s := Server{URL: "https://x", APIKey: "k3y", SystemID: 12, SystemLabel: "Mesh"}
	start := time.UnixMilli(1764469440123)
	u := Upload{Talkgroup: 3100, TalkgroupLabel: "Statewide", Source: 3123456, SourceTag: "N0CALL",
		FrequencyHz: 441_000_000, Start: start, Duration: 2500 * time.Millisecond,
		Audio: make([]byte, 100), AudioName: "a.wav", AudioType: "audio/wav"}
	b, ct, err := Body(s, u)
	if err != nil {
		t.Fatal(err)
	}
	f, audio, name := parts(t, b, ct)
	want := map[string]string{"key": "k3y", "system": "12", "talkgroup": "3100", "dateTime": "1764469440123",
		"frequency": "441000000", "duration": "2500", "systemLabel": "Mesh", "talkgroupLabel": "Statewide",
		"audioName": "a.wav", "audioType": "audio/wav"}
	for k, v := range want {
		if f[k] != v {
			t.Errorf("%s = %q, want %q", k, f[k], v)
		}
	}
	var src []map[string]any
	if err := json.Unmarshal([]byte(f["sources"]), &src); err != nil || len(src) != 1 ||
		src[0]["src"].(float64) != 3123456 || src[0]["tag"] != "N0CALL" {
		t.Errorf("sources = %s", f["sources"])
	}
	if _, ok := f["source"]; ok {
		t.Error("both source and sources sent: ThinLine would list the unit twice")
	}
	if len(audio) != 100 || name != "a.wav" {
		t.Errorf("audio %d bytes, name %q", len(audio), name)
	}
}

func TestEndpoint(t *testing.T) {
	for in, want := range map[string]string{
		"https://a.b":                 "https://a.b/api/call-upload",
		"https://a.b/":                "https://a.b/api/call-upload",
		"https://a.b/api/call-upload": "https://a.b/api/call-upload",
		" https://a.b/scanner/ ":      "https://a.b/scanner/api/call-upload",
	} {
		if got := (Server{URL: in}).Endpoint(); got != want {
			t.Errorf("%q -> %q, want %q", in, got, want)
		}
	}
}

func TestSendStatuses(t *testing.T) {
	var lastKey string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/call-upload" {
			http.NotFound(w, r)
			return
		}
		_ = r.ParseMultipartForm(1 << 20)
		lastKey = r.FormValue("key")
		switch lastKey {
		case "good":
			w.Write([]byte("Call imported successfully.\n"))
		case "busy":
			w.WriteHeader(http.StatusServiceUnavailable)
			w.Write([]byte("Server busy, please try again\n"))
		default:
			w.WriteHeader(http.StatusUnauthorized)
			w.Write([]byte("Invalid API key\n"))
		}
	}))
	defer srv.Close()
	c := NewClient()
	u := Upload{Talkgroup: 1, Start: time.Now(), Audio: make([]byte, 200), AudioName: "x.wav"}
	if msg, err := c.Send(context.Background(), Server{URL: srv.URL, APIKey: "good", SystemID: 1}, u); err != nil ||
		!strings.Contains(msg, "imported") {
		t.Fatalf("good: %q %v", msg, err)
	}
	_, err := c.Send(context.Background(), Server{URL: srv.URL, APIKey: "busy", SystemID: 1}, u)
	if e, ok := err.(*Error); !ok || e.Permanent || e.Status != 503 {
		t.Fatalf("busy: %v", err)
	}
	_, err = c.Send(context.Background(), Server{URL: srv.URL, APIKey: "bad", SystemID: 1}, u)
	if e, ok := err.(*Error); !ok || !e.Permanent {
		t.Fatalf("bad key: %v", err)
	}
	_, err = c.Send(context.Background(), Server{URL: srv.URL, APIKey: "good", SystemID: 1}, Upload{})
	if e, ok := err.(*Error); !ok || !e.Permanent {
		t.Fatalf("no talkgroup: %v", err)
	}
}

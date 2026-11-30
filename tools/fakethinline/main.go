// fakethinline is a stand-in for a ThinLine Radio server's POST /api/call-upload, for testing.
// It applies the same field names and validity rules as ThinLine's server (parsers.go
// ParseMultipartContent, call.go IsValid): audio > 44 bytes, a timestamp, system >= 1,
// talkgroup >= 1, and the configured API key. Accepted calls are saved with a JSON of their fields.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"mime"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"sync/atomic"
	"time"
)

func main() {
	addr := flag.String("addr", "127.0.0.1:3000", "listen address")
	key := flag.String("key", "test-key", "the API key to accept")
	dir := flag.String("dir", "fakethinline-calls", "where accepted calls are written")
	failFirst := flag.Int("fail-first", 0, "answer 503 to the first N uploads (tests retries)")
	flag.Parse()
	_ = os.MkdirAll(*dir, 0o755)
	var n, accepted int64

	http.HandleFunc("/api/call-upload", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		i := atomic.AddInt64(&n, 1)
		if i <= int64(*failFirst) {
			log.Printf("#%d -> 503 (simulated outage)", i)
			w.WriteHeader(http.StatusServiceUnavailable)
			w.Write([]byte("Server busy, please try again\n"))
			return
		}
		mt, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil || mt != "multipart/form-data" {
			w.WriteHeader(http.StatusBadRequest)
			w.Write([]byte("Not a multipart content\n"))
			return
		}
		mr := multipart.NewReader(r.Body, params["boundary"])
		fields := map[string]string{}
		var audio []byte
		var audioFile string
		for {
			p, err := mr.NextPart()
			if err == io.EOF {
				break
			}
			if err != nil {
				w.WriteHeader(http.StatusExpectationFailed)
				return
			}
			b, _ := io.ReadAll(p)
			if p.FormName() == "audio" {
				audio, audioFile = b, p.FileName()
			} else {
				fields[p.FormName()] = string(b)
			}
		}
		// ThinLine's IsValid
		var ts time.Time
		if regexp.MustCompile(`^[0-9]+$`).MatchString(fields["dateTime"]) {
			v, _ := strconv.ParseInt(fields["dateTime"], 10, 64)
			if len(fields["dateTime"]) >= 13 {
				ts = time.UnixMilli(v)
			} else {
				ts = time.Unix(v, 0)
			}
		} else if t, err := time.Parse(time.RFC3339, fields["dateTime"]); err == nil {
			ts = t
		}
		sys, _ := strconv.Atoi(fields["system"])
		tg, _ := strconv.Atoi(fields["talkgroup"])
		var why string
		switch {
		case len(audio) <= 44:
			why = "no audio"
		case ts.UnixMilli() == 0:
			why = "no timestamp"
		case sys < 1:
			why = "no system"
		case tg < 1:
			why = "no talkgroup"
		}
		if why != "" {
			log.Printf("#%d -> 417 Incomplete call data: %s %v", i, why, fields)
			w.WriteHeader(http.StatusExpectationFailed)
			fmt.Fprintf(w, "Incomplete call data: %s\n", why)
			return
		}
		if fields["key"] != *key {
			log.Printf("#%d -> 401 bad key", i)
			w.WriteHeader(http.StatusUnauthorized)
			w.Write([]byte("Invalid API key\n"))
			return
		}
		if fields["sources"] != "" {
			var s []map[string]any
			if err := json.Unmarshal([]byte(fields["sources"]), &s); err != nil {
				log.Printf("#%d: sources is not JSON: %v", i, err)
			}
		}
		a := atomic.AddInt64(&accepted, 1)
		base := filepath.Join(*dir, fmt.Sprintf("%03d_%s", a, filepath.Base(audioFile)))
		_ = os.WriteFile(base, audio, 0o644)
		fields["_audioBytes"] = strconv.Itoa(len(audio))
		fields["_audioFile"] = audioFile
		fields["_time"] = ts.UTC().Format(time.RFC3339Nano)
		delete(fields, "key")
		j, _ := json.MarshalIndent(fields, "", "  ")
		_ = os.WriteFile(base+".json", j, 0o644)
		log.Printf("#%d -> accepted: system %d talkgroup %d (%s) sources %s freq %s dur %sms audio %d bytes",
			i, sys, tg, fields["talkgroupLabel"], fields["sources"], fields["frequency"], fields["duration"], len(audio))
		w.Write([]byte("Call imported successfully.\n"))
	})
	log.Printf("fake ThinLine on http://%s (key %q)", *addr, *key)
	log.Fatal(http.ListenAndServe(*addr, nil))
}

// Package thinline uploads calls to a ThinLine Radio server (a fork of Rdio Scanner) through its
// POST /api/call-upload endpoint: multipart form, API key in the "key" field.
//
// Fields (ThinLine server/parsers.go ParseMultipartContent): key, system, talkgroup, dateTime
// (Unix ms), frequency (Hz), sources (JSON [{src, pos, tag}]), duration (ms), audio (file),
// audioName, audioType, systemLabel, talkgroupLabel, talkgroupName, talkgroupTag, talkgroupGroup, site.
// The server requires audio, a timestamp, system >= 1 and talkgroup >= 1.
package thinline

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"strconv"
	"strings"
	"time"
)

// Server is one upload target.
type Server struct {
	Name        string `json:"name"`
	URL         string `json:"url"` // base URL, e.g. https://scanner.example.com
	APIKey      string `json:"apiKey"`
	SystemID    int    `json:"systemId"`
	SystemLabel string `json:"systemLabel"`
	Site        string `json:"site"`
	Enabled     bool   `json:"enabled"`
}

// Endpoint is the full upload URL.
func (s Server) Endpoint() string {
	u := strings.TrimRight(strings.TrimSpace(s.URL), "/")
	if strings.HasSuffix(u, "/api/call-upload") {
		return u
	}
	return u + "/api/call-upload"
}

// Upload is one call ready to send.
type Upload struct {
	Talkgroup      uint32
	TalkgroupLabel string
	TalkgroupName  string
	TalkgroupTag   string
	TalkgroupGroup string
	Source         uint32
	SourceTag      string
	FrequencyHz    uint64
	Start          time.Time
	Duration       time.Duration
	Audio          []byte
	AudioName      string
	AudioType      string
}

// Body builds the multipart body; returns it and its content type.
func Body(s Server, u Upload) ([]byte, string, error) {
	var b bytes.Buffer
	w := multipart.NewWriter(&b)
	field := func(k, v string) {
		if v != "" {
			_ = w.WriteField(k, v)
		}
	}
	field("key", s.APIKey)
	field("system", strconv.Itoa(s.SystemID))
	field("systemLabel", s.SystemLabel)
	field("site", s.Site)
	field("talkgroup", strconv.FormatUint(uint64(u.Talkgroup), 10))
	field("talkgroupLabel", u.TalkgroupLabel)
	field("talkgroupName", u.TalkgroupName)
	field("talkgroupTag", u.TalkgroupTag)
	field("talkgroupGroup", u.TalkgroupGroup)
	field("dateTime", strconv.FormatInt(u.Start.UnixMilli(), 10))
	if u.Duration > 0 {
		field("duration", strconv.FormatInt(u.Duration.Milliseconds(), 10))
	}
	if u.FrequencyHz > 0 {
		field("frequency", strconv.FormatUint(u.FrequencyHz, 10))
	}
	if u.Source != 0 {
		src := map[string]any{"pos": 0, "src": u.Source}
		if u.SourceTag != "" {
			src["tag"] = u.SourceTag
		}
		j, _ := json.Marshal([]any{src})
		field("sources", string(j))
	}
	typ := u.AudioType
	if typ == "" {
		typ = "audio/wav"
	}
	field("audioName", u.AudioName)
	field("audioType", typ)
	h := make(textproto.MIMEHeader)
	h.Set("Content-Disposition", fmt.Sprintf(`form-data; name="audio"; filename="%s"`, escape(u.AudioName)))
	h.Set("Content-Type", typ)
	part, err := w.CreatePart(h)
	if err != nil {
		return nil, "", err
	}
	if _, err := part.Write(u.Audio); err != nil {
		return nil, "", err
	}
	if err := w.Close(); err != nil {
		return nil, "", err
	}
	return b.Bytes(), w.FormDataContentType(), nil
}

func escape(s string) string { return strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) }

// Error is a failed upload. Permanent errors won't succeed on retry (bad key, rejected data).
type Error struct {
	Status    int
	Message   string
	Permanent bool
}

func (e *Error) Error() string {
	if e.Status == 0 {
		return e.Message
	}
	return fmt.Sprintf("HTTP %d: %s", e.Status, e.Message)
}

// Client posts uploads.
type Client struct {
	HTTP *http.Client
}

// NewClient returns a client with a sane timeout.
func NewClient() *Client { return &Client{HTTP: &http.Client{Timeout: 60 * time.Second}} }

// Send posts one call; nil means the server answered "Call imported successfully."
func (c *Client) Send(ctx context.Context, s Server, u Upload) (string, error) {
	if s.URL == "" || s.APIKey == "" || s.SystemID < 1 {
		return "", &Error{Message: "server URL, API key and system ID are required", Permanent: true}
	}
	if u.Talkgroup < 1 {
		return "", &Error{Message: "no talkgroup", Permanent: true}
	}
	body, ct, err := Body(s, u)
	if err != nil {
		return "", &Error{Message: err.Error(), Permanent: true}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.Endpoint(), bytes.NewReader(body))
	if err != nil {
		return "", &Error{Message: err.Error(), Permanent: true}
	}
	req.Header.Set("Content-Type", ct)
	req.Header.Set("User-Agent", "RadioFoundry-Scanner/1")
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return "", &Error{Message: err.Error()}
	}
	defer resp.Body.Close()
	msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	text := strings.TrimSpace(string(msg))
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return text, nil
	}
	perm := resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden ||
		resp.StatusCode == http.StatusExpectationFailed || resp.StatusCode == http.StatusBadRequest ||
		resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusRequestEntityTooLarge
	return "", &Error{Status: resp.StatusCode, Message: text, Permanent: perm}
}

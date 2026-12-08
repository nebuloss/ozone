package accesslog

import (
	"bytes"
	"encoding/json"
	"io"
	"math"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/caddyserver/caddy/v2"
)

func init() {
	caddy.RegisterModule(Writer{})
}

// Writer is the caddy.logging.writers.ozone log writer: it adds each
// JSON access log line Caddy writes to the ring. internal/render points
// the http.log.access.ozone logger at it, with the json encoder.
type Writer struct{}

// CaddyModule returns the Caddy module information.
func (Writer) CaddyModule() caddy.ModuleInfo {
	return caddy.ModuleInfo{
		ID:  "caddy.logging.writers.ozone",
		New: func() caddy.Module { return new(Writer) },
	}
}

func (Writer) String() string { return "ozone access log" }

// WriterKey is the same for every config, so reloads reuse the writer.
func (Writer) WriterKey() string { return "ozone_accesslog" }

// OpenWriter returns the writer feeding the ring.
func (Writer) OpenWriter() (io.WriteCloser, error) { return new(lineWriter), nil }

// maxPartial bounds the incomplete line kept between writes.
const maxPartial = 64 << 10

// lineWriter parses whole lines; Caddy writes one entry per Write, but a
// line split across writes is put back together.
type lineWriter struct {
	mu      sync.Mutex
	partial []byte
}

func (w *lineWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	data, prefix := p, len(w.partial)
	if prefix > 0 {
		data = append(w.partial, p...)
		w.partial = nil
	}
	for len(data) > 0 {
		line, rest, found := bytes.Cut(data, []byte{'\n'})
		e, ok := parse(line)
		if !ok && prefix > 0 && len(line) >= prefix {
			// What was kept from before was garbage, not the start
			// of this entry.
			e, ok = parse(line[prefix:])
		}
		prefix = 0
		switch {
		case ok:
			Add(e)
		case !found && len(line) <= maxPartial && bytes.HasPrefix(bytes.TrimSpace(line), []byte{'{'}):
			// The start of an entry, completed by the next write.
			w.partial = append([]byte(nil), line...)
		}
		data = rest
	}
	return len(p), nil
}

func (w *lineWriter) Close() error { return nil }

// accessLine is the part of a Caddy JSON access log line read here.
type accessLine struct {
	TS      *float64 `json:"ts"`
	Msg     string   `json:"msg"`
	Request *struct {
		RemoteIP string              `json:"remote_ip"`
		ClientIP string              `json:"client_ip"`
		Proto    string              `json:"proto"`
		Method   string              `json:"method"`
		Host     string              `json:"host"`
		URI      string              `json:"uri"`
		Headers  map[string][]string `json:"headers"`
		TLS      json.RawMessage     `json:"tls"`
	} `json:"request"`
	Status      int                 `json:"status"`
	Size        int64               `json:"size"`
	BytesRead   int64               `json:"bytes_read"`
	RespHeaders map[string][]string `json:"resp_headers"`
	Duration    float64             `json:"duration"`
	Error       string              `json:"error"`
	ErrID       string              `json:"err_id"`
	WriteError  string              `json:"write_error"`
}

// parse reads one access log line; ok is false for anything else.
func parse(line []byte) (Entry, bool) {
	line = bytes.TrimSpace(line)
	if len(line) == 0 || line[0] != '{' {
		return Entry{}, false
	}
	var l accessLine
	if err := json.Unmarshal(line, &l); err != nil || l.Request == nil {
		return Entry{}, false
	}
	r := l.Request
	e := Entry{
		Kind:       "http",
		Client:     r.ClientIP,
		Host:       stripPort(r.Host),
		Method:     r.Method,
		URI:        r.URI,
		Proto:      r.Proto,
		TLS:        len(r.TLS) > 0 && string(r.TLS) != "null",
		Status:     l.Status,
		Size:       l.Size,
		DurationMs: l.Duration * 1000,
		UserAgent:  first(r.Headers, "User-Agent"),
		Referer:    first(r.Headers, "Referer"),
	}
	if e.Client == "" {
		e.Client = r.RemoteIP
	}
	d := Detail{BytesRead: l.BytesRead}
	d.RequestHeaders, d.RequestHeadersOmitted = keepHeaders(r.Headers)
	d.ResponseHeaders, d.ResponseHeadersOmitted = keepHeaders(l.RespHeaders)
	e.Detail = &d
	if l.TS != nil {
		sec, frac := math.Modf(*l.TS)
		e.Time = time.Unix(int64(sec), int64(frac*1e9))
	}
	switch {
	case l.Error != "":
		e.Error = l.Error
	case l.WriteError != "":
		e.Error = l.WriteError
	}
	if l.ErrID != "" {
		if e.Error == "" {
			e.Error = l.Msg
		}
		e.Error += " (" + l.ErrID + ")"
	}
	return e, true
}

func first(h map[string][]string, key string) string {
	if v := h[key]; len(v) > 0 {
		return v[0]
	}
	return ""
}

// stripPort returns host without its port, lowercased.
func stripPort(host string) string {
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	return strings.ToLower(host)
}

// Interface guards.
var _ caddy.WriterOpener = (*Writer)(nil)

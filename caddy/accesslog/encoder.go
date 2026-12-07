package accesslog

import (
	"math"
	"net"
	"time"

	"github.com/caddyserver/caddy/v2"
	"github.com/caddyserver/caddy/v2/modules/caddyhttp"
	zapbuf "go.uber.org/zap/buffer"
	"go.uber.org/zap/zapcore"
)

func init() {
	caddy.RegisterModule(Encoder{})
}

// Encoder is the caddy.logging.encoders.ozone log encoder: it reads each
// access log entry's fields straight into an Entry and adds it to the
// ring, and writes nothing. internal/render gives it to the
// http.log.access.ozone logger, with Writer, which gets empty lines.
//
// It replaces encoding every request as JSON and parsing the JSON back
// (Writer): under load that round trip was a fifth of the agent's CPU.
// The request is read from Caddy's LoggableHTTPRequest itself, not from
// what it would log, so no header is walked but the two kept.
type Encoder struct {
	e     Entry
	errID string
}

// CaddyModule returns the Caddy module information.
func (Encoder) CaddyModule() caddy.ModuleInfo {
	return caddy.ModuleInfo{
		ID:  "caddy.logging.encoders.ozone",
		New: func() caddy.Module { return new(Encoder) },
	}
}

var pool = zapbuf.NewPool()

// Clone copies the fields gathered so far (Caddy's logger.With).
func (x *Encoder) Clone() zapcore.Encoder {
	c := *x
	return &c
}

// EncodeEntry adds the entry to the ring and returns an empty line.
func (x *Encoder) EncodeEntry(ent zapcore.Entry, fields []zapcore.Field) (*zapbuf.Buffer, error) {
	c := *x
	for _, f := range fields {
		f.AddTo(&c)
	}
	e := c.e
	if e.Method != "" || e.Host != "" {
		e.Kind = "http"
		e.Time = ent.Time
		if c.errID != "" {
			if e.Error == "" {
				e.Error = ent.Message
			}
			e.Error += " (" + c.errID + ")"
		}
		Add(e)
	}
	return pool.Get(), nil
}

// The fields of an access log entry Caddy adds (modules/caddyhttp/server.go
// logRequest); the rest are dropped.

func (x *Encoder) AddObject(key string, m zapcore.ObjectMarshaler) error {
	if key != "request" {
		return nil
	}
	switch r := m.(type) {
	case caddyhttp.LoggableHTTPRequest:
		x.request(r)
	case *caddyhttp.LoggableHTTPRequest:
		x.request(*r)
	default:
		return m.MarshalLogObject(&requestFields{e: &x.e})
	}
	return nil
}

func (x *Encoder) request(r caddyhttp.LoggableHTTPRequest) {
	ip, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		ip = r.RemoteAddr
	}
	if client, ok := caddyhttp.GetVar(r.Context(), caddyhttp.ClientIPVarKey).(string); ok && client != "" {
		ip = client
	}
	x.e.Client = ip
	x.e.Host = stripPort(r.Host)
	x.e.Method = r.Method
	x.e.URI = r.RequestURI
	x.e.Proto = r.Proto
	x.e.TLS = r.TLS != nil
	x.e.UserAgent = r.Header.Get("User-Agent")
	x.e.Referer = r.Header.Get("Referer")
}

func (x *Encoder) AddInt64(key string, v int64) {
	switch key {
	case "status":
		x.e.Status = int(v)
	case "size":
		x.e.Size = v
	}
}

func (x *Encoder) AddDuration(key string, v time.Duration) {
	if key == "duration" {
		x.e.DurationMs = float64(v) / float64(time.Millisecond)
	}
}

func (x *Encoder) AddFloat64(key string, v float64) {
	if key == "duration" && !math.IsNaN(v) {
		x.e.DurationMs = v * 1000
	}
}

func (x *Encoder) AddString(key, v string) {
	switch key {
	case "error":
		x.e.Error = v
	case "write_error":
		if x.e.Error == "" {
			x.e.Error = v
		}
	case "err_id":
		x.errID = v
	}
}

func (x *Encoder) AddInt(k string, v int)                        { x.AddInt64(k, int64(v)) }
func (x *Encoder) AddInt32(k string, v int32)                    { x.AddInt64(k, int64(v)) }
func (x *Encoder) AddInt16(k string, v int16)                    { x.AddInt64(k, int64(v)) }
func (x *Encoder) AddInt8(k string, v int8)                      { x.AddInt64(k, int64(v)) }
func (x *Encoder) AddUint(k string, v uint)                      { x.AddInt64(k, int64(v)) }
func (x *Encoder) AddUint64(k string, v uint64)                  { x.AddInt64(k, int64(v)) }
func (x *Encoder) AddUint32(k string, v uint32)                  { x.AddInt64(k, int64(v)) }
func (x *Encoder) AddUint16(k string, v uint16)                  { x.AddInt64(k, int64(v)) }
func (x *Encoder) AddUint8(k string, v uint8)                    { x.AddInt64(k, int64(v)) }
func (x *Encoder) AddFloat32(k string, v float32)                { x.AddFloat64(k, float64(v)) }
func (x *Encoder) AddByteString(k string, v []byte)              { x.AddString(k, string(v)) }
func (x *Encoder) AddArray(string, zapcore.ArrayMarshaler) error { return nil }
func (x *Encoder) AddBinary(string, []byte)                      {}
func (x *Encoder) AddBool(string, bool)                          {}
func (x *Encoder) AddComplex128(string, complex128)              {}
func (x *Encoder) AddComplex64(string, complex64)                {}
func (x *Encoder) AddTime(string, time.Time)                     {}
func (x *Encoder) AddUintptr(string, uintptr)                    {}
func (x *Encoder) AddReflected(string, any) error                { return nil }
func (x *Encoder) OpenNamespace(string)                          {}

// requestFields reads a request logged some other way than as Caddy's
// LoggableHTTPRequest, by its keys.
type requestFields struct {
	discard
	e *Entry
}

func (r *requestFields) AddString(key, v string) {
	switch key {
	case "remote_ip":
		if r.e.Client == "" {
			r.e.Client = v
		}
	case "client_ip":
		r.e.Client = v
	case "host":
		r.e.Host = stripPort(v)
	case "method":
		r.e.Method = v
	case "uri":
		r.e.URI = v
	case "proto":
		r.e.Proto = v
	}
}

func (r *requestFields) AddObject(key string, m zapcore.ObjectMarshaler) error {
	switch key {
	case "tls":
		r.e.TLS = true
	case "headers":
		return m.MarshalLogObject(&headerFields{e: r.e})
	}
	return nil
}

type headerFields struct {
	discard
	e *Entry
}

func (h *headerFields) AddArray(key string, m zapcore.ArrayMarshaler) error {
	var dst *string
	switch key {
	case "User-Agent":
		dst = &h.e.UserAgent
	case "Referer":
		dst = &h.e.Referer
	default:
		return nil
	}
	return m.MarshalLogArray(&firstString{dst: dst})
}

type firstString struct {
	discardArray
	dst *string
}

func (f *firstString) AppendString(v string) {
	if *f.dst == "" {
		*f.dst = v
	}
}

// discard is an ObjectEncoder that keeps nothing.
type discard struct{}

func (discard) AddArray(string, zapcore.ArrayMarshaler) error   { return nil }
func (discard) AddObject(string, zapcore.ObjectMarshaler) error { return nil }
func (discard) AddBinary(string, []byte)                        {}
func (discard) AddByteString(string, []byte)                    {}
func (discard) AddBool(string, bool)                            {}
func (discard) AddComplex128(string, complex128)                {}
func (discard) AddComplex64(string, complex64)                  {}
func (discard) AddDuration(string, time.Duration)               {}
func (discard) AddFloat64(string, float64)                      {}
func (discard) AddFloat32(string, float32)                      {}
func (discard) AddInt(string, int)                              {}
func (discard) AddInt64(string, int64)                          {}
func (discard) AddInt32(string, int32)                          {}
func (discard) AddInt16(string, int16)                          {}
func (discard) AddInt8(string, int8)                            {}
func (discard) AddString(string, string)                        {}
func (discard) AddTime(string, time.Time)                       {}
func (discard) AddUint(string, uint)                            {}
func (discard) AddUint64(string, uint64)                        {}
func (discard) AddUint32(string, uint32)                        {}
func (discard) AddUint16(string, uint16)                        {}
func (discard) AddUint8(string, uint8)                          {}
func (discard) AddUintptr(string, uintptr)                      {}
func (discard) AddReflected(string, any) error                  { return nil }
func (discard) OpenNamespace(string)                            {}

// discardArray is an ArrayEncoder that keeps nothing.
type discardArray struct{}

func (discardArray) AppendBool(bool)                            {}
func (discardArray) AppendByteString([]byte)                    {}
func (discardArray) AppendComplex128(complex128)                {}
func (discardArray) AppendComplex64(complex64)                  {}
func (discardArray) AppendFloat64(float64)                      {}
func (discardArray) AppendFloat32(float32)                      {}
func (discardArray) AppendInt(int)                              {}
func (discardArray) AppendInt64(int64)                          {}
func (discardArray) AppendInt32(int32)                          {}
func (discardArray) AppendInt16(int16)                          {}
func (discardArray) AppendInt8(int8)                            {}
func (discardArray) AppendString(string)                        {}
func (discardArray) AppendUint(uint)                            {}
func (discardArray) AppendUint64(uint64)                        {}
func (discardArray) AppendUint32(uint32)                        {}
func (discardArray) AppendUint16(uint16)                        {}
func (discardArray) AppendUint8(uint8)                          {}
func (discardArray) AppendUintptr(uintptr)                      {}
func (discardArray) AppendDuration(time.Duration)               {}
func (discardArray) AppendTime(time.Time)                       {}
func (discardArray) AppendArray(zapcore.ArrayMarshaler) error   { return nil }
func (discardArray) AppendObject(zapcore.ObjectMarshaler) error { return nil }
func (discardArray) AppendReflected(any) error                  { return nil }

// Interface guards
var (
	_ zapcore.Encoder       = (*Encoder)(nil)
	_ zapcore.ObjectEncoder = (*requestFields)(nil)
	_ zapcore.ArrayEncoder  = (*firstString)(nil)
)

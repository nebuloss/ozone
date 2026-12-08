// Package agentcmd implements the agent's own commands, added to Caddy's
// command line in cmd/ozone:
//
//	ozone check   validate the configuration and render it
//	ozone apply   validate, render and load it into the running agent
//	ozone status  check what the agent actually serves
//	ozone import  move config.yaml's zones, dns and sites into the database
//
// The configuration is config.yaml (what provisioning owns) and the
// database the web UI edits; check, apply and status only read them.
// Caddy is reached through its local admin endpoint only.
package agentcmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/nebuloss/ozone/internal/agentcfg"
)

// DefaultAdminListen is Caddy's admin endpoint before any config is loaded.
const DefaultAdminListen = "localhost:2019"

// Check validates the configuration and renders it.
func Check(path string, out io.Writer) error {
	c, err := agentcfg.Load(path)
	if err != nil {
		return err
	}
	_, skipped, err := Render(c)
	if err != nil {
		return err
	}
	warnSkipped(out, c, skipped)
	dns := "no DNS"
	if c.DNS != nil {
		dns = fmt.Sprintf("DNS on %s, %d DNS server(s), %d record(s)", strings.Join(c.DNS.Listen, ", "), len(c.DNS.Servers), len(c.Records))
	}
	fmt.Fprintf(out, "%s + %s: agent %s at %s, %d zone(s), %d site(s), %d certificate(s), %s: valid\n",
		path, c.Database, c.Name, c.Address, len(c.Zones), len(c.Sites), len(c.Certificates), dns)
	return nil
}

// Apply validates the configuration, renders it and loads it into the
// running agent. Caddy applies it whole or keeps the running config.
func Apply(ctx context.Context, path string, out io.Writer) error {
	c, err := agentcfg.Load(path)
	if err != nil {
		return err
	}
	return ApplyConfig(ctx, c, out)
}

// ApplyConfig renders c and loads it into the running agent, without the
// certificates whose files can't be loaded (see Render).
func ApplyConfig(ctx context.Context, c *agentcfg.Config, out io.Writer) error {
	cfg, skipped, err := Render(c)
	if err != nil {
		return err
	}
	warnSkipped(out, c, skipped)
	a := newAdmin(c.AdminListen)
	running, err := a.get(ctx, "/config/")
	if err != nil && c.AdminListen != DefaultAdminListen {
		// A freshly installed agent has no config yet and listens on
		// Caddy's default endpoint; the loaded config moves it.
		if r, err2 := newAdmin(DefaultAdminListen).get(ctx, "/config/"); err2 == nil {
			a, running, err = newAdmin(DefaultAdminListen), r, nil
		}
	}
	if err == nil {
		if same, _ := sameJSON(running, cfg); same {
			fmt.Fprintf(out, "agent %s: already running this configuration\n", c.Name)
			return nil
		}
	}
	if err := a.post(ctx, "/load", cfg); err != nil {
		return fmt.Errorf("loading the config: %w", err)
	}
	fmt.Fprintf(out, "agent %s: applied (%d site(s))\n", c.Name, len(c.Sites))
	return nil
}

func sameJSON(a, b []byte) (bool, error) {
	var va, vb any
	if err := json.Unmarshal(a, &va); err != nil {
		return false, err
	}
	if err := json.Unmarshal(b, &vb); err != nil {
		return false, err
	}
	return reflect.DeepEqual(va, vb), nil
}

// Answer is what the agent's resolver, or one of its DNS servers,
// answers for a name.
type Answer struct {
	Rcode  string   `json:"rcode"`
	Result string   `json:"result"` // local, forwarded, cache, nxdomain, rejected, ...
	Server string   `json:"server,omitempty"`
	Values []string `json:"values"`
	// Rejected: asked directly, the server answered with an address in
	// its reject list.
	Rejected bool `json:"rejected,omitempty"`
	// When one upstream was asked: which, how long it took, and why it
	// gave no answer (Rcode is then empty).
	Upstream string `json:"upstream,omitempty"`
	Ms       int64  `json:"ms,omitempty"`
	Error    string `json:"error,omitempty"`
}

// ErrUnknownServer is a DNS server the running agent doesn't have.
var ErrUnknownServer = errors.New("the running agent has no such DNS server")

// Lookup asks the running agent's resolver, as a client on loopback
// would be answered. With server, that DNS server (by name) is asked
// directly instead, from the agent.
func Lookup(ctx context.Context, c *agentcfg.Config, server, name, qtype string) (*Answer, error) {
	q := url.Values{"name": {name}, "type": {qtype}}
	if server != "" {
		q.Set("server", server)
	}
	var ans Answer
	if err := newAdmin(c.AdminListen).getJSON(ctx, "/ozone/lookup?"+q.Encode(), &ans); err != nil {
		var he *HTTPError
		if server != "" && errors.As(err, &he) && he.Status == http.StatusNotFound {
			return nil, fmt.Errorf("%w: %s", ErrUnknownServer, err)
		}
		return nil, err
	}
	return &ans, nil
}

// LogEntry and LogPage mirror caddy/accesslog's JSON (agentcmd doesn't
// import Caddy modules).
type LogEntry struct {
	Seq        uint64     `json:"seq"`
	ID         string     `json:"id"`
	Time       time.Time  `json:"time"`
	Kind       string     `json:"kind"`   // "http" or "dns"
	Client     string     `json:"client"` // client IP (no port)
	Host       string     `json:"host"`   // HTTP Host (no port), or the DNS name asked (no trailing dot, lowercase)
	Method     string     `json:"method,omitempty"`
	URI        string     `json:"uri,omitempty"`
	Proto      string     `json:"proto,omitempty"`
	TLS        bool       `json:"tls,omitempty"`
	Status     int        `json:"status,omitempty"` // HTTP status
	Size       int64      `json:"size,omitempty"`   // response bytes
	DurationMs float64    `json:"duration_ms"`
	UserAgent  string     `json:"user_agent,omitempty"`
	Referer    string     `json:"referer,omitempty"`
	QType      string     `json:"qtype,omitempty"`  // DNS
	Result     string     `json:"result,omitempty"` // DNS: zonedns result label (local, nxdomain, nodata, cache, forwarded, servfail, refused, ratelimit, formerr)
	Rcode      string     `json:"rcode,omitempty"`  // DNS
	Server     string     `json:"server,omitempty"` // DNS: the DNS server that answered, when forwarded
	Error      string     `json:"error,omitempty"`
	Detail     *LogDetail `json:"detail,omitempty"` // only from LogEntryByID
}

// LogDetail is an entry's detail: see caddy/accesslog's Detail.
type LogDetail struct {
	RequestHeaders         []LogHeader `json:"request_headers,omitempty"`
	RequestHeadersOmitted  int         `json:"request_headers_omitted,omitempty"`
	ResponseHeaders        []LogHeader `json:"response_headers,omitempty"`
	ResponseHeadersOmitted int         `json:"response_headers_omitted,omitempty"`
	BytesRead              int64       `json:"bytes_read,omitempty"`
	Upstream               string      `json:"upstream,omitempty"`
	UpstreamStatus         int         `json:"upstream_status,omitempty"`
	UpstreamMs             float64     `json:"upstream_ms,omitempty"`
	Answer                 []LogRecord `json:"answer,omitempty"`
	AnswerOmitted          int         `json:"answer_omitted,omitempty"`
	Truncated              bool        `json:"truncated,omitempty"`
}

// LogHeader is one header line, its value masked when sensitive.
type LogHeader struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// LogRecord is one record of a DNS answer.
type LogRecord struct {
	Name  string `json:"name"`
	Type  string `json:"type"`
	TTL   uint32 `json:"ttl"`
	Value string `json:"value"`
}

// ErrLogGone is an entry the agent's log no longer holds (or never did).
var ErrLogGone = errors.New("the agent no longer holds this entry")

// LogEntryByID returns one entry of the agent's live log, with its
// detail; ErrLogGone when the agent no longer holds it.
func LogEntryByID(ctx context.Context, c *agentcfg.Config, id string) (*LogEntry, error) {
	var e LogEntry
	if err := newAdmin(c.AdminListen).getJSON(ctx, "/ozone/logs/"+url.PathEscape(id), &e); err != nil {
		var he *HTTPError
		if errors.As(err, &he) && he.Status == http.StatusNotFound {
			return nil, fmt.Errorf("%w: %s", ErrLogGone, err)
		}
		return nil, err
	}
	return &e, nil
}

// LogPage is a page of the agent's live log.
type LogPage struct {
	Boot    string     `json:"boot"`
	Entries []LogEntry `json:"entries"`
	Last    uint64     `json:"last"` // the newest Seq in the agent's ring (0 if empty)
}

// LogQuery says which of the agent's log entries Logs asks for.
type LogQuery struct {
	After uint64 // only entries after this Seq
	Limit int    // at most this many, oldest first (0: the agent's default, 500)
	Tail  int    // instead of Limit: the newest Tail entries, still oldest first
	Host  string // only this name's entries, filtered by the agent before Limit or Tail
	Wait  time.Duration
}

// Logs returns the running agent's live log entries that q asks for,
// oldest first. When there is none yet it waits up to q.Wait (at most
// 30s) for one. A Boot different from the previous page's means the
// agent restarted and Seq started over.
func Logs(ctx context.Context, c *agentcfg.Config, q LogQuery) (*LogPage, error) {
	ctx, cancel := context.WithTimeout(ctx, q.Wait+5*time.Second)
	defer cancel()
	// The admin client's 30s timeout would cut a 30s wait short, so each
	// call has its own deadline instead; the transport is the agent's
	// shared one, so repeated polls reuse their connection.
	a := &admin{base: "http://" + c.AdminListen, client: &http.Client{Transport: transportFor(c.AdminListen)}}
	v := url.Values{"after": {strconv.FormatUint(q.After, 10)}}
	if q.Tail > 0 {
		v.Set("tail", strconv.Itoa(q.Tail))
	} else if q.Limit > 0 {
		v.Set("limit", strconv.Itoa(q.Limit))
	}
	if q.Host != "" {
		v.Set("host", q.Host)
	}
	if q.Wait > 0 {
		v.Set("wait", q.Wait.String())
	}
	var p LogPage
	if err := a.getJSON(ctx, "/ozone/logs?"+v.Encode(), &p); err != nil {
		return nil, err
	}
	return &p, nil
}

// Count is a named counter, as the agent reports it.
type Count struct {
	Key   string `json:"key"`
	Value uint64 `json:"value"`
}

// Runtime mirrors the agent's /ozone/runtime: the process, its resolver
// and its request log.
type Runtime struct {
	Started    time.Time `json:"started"`
	GoVersion  string    `json:"go_version"`
	Goroutines int       `json:"goroutines"`
	HeapBytes  uint64    `json:"heap_bytes"`
	SysBytes   uint64    `json:"sys_bytes"`
	GCRuns     uint32    `json:"gc_runs"`
	DNS        *struct {
		Results          []Count `json:"results"`
		UpstreamFailures []Count `json:"upstream_failures"`
		CacheEntries     int     `json:"cache_entries"`
	} `json:"dns"`
	Log struct {
		Held     int       `json:"held"`
		Capacity int       `json:"capacity"`
		Total    uint64    `json:"total"`
		Oldest   time.Time `json:"oldest,omitzero"`
	} `json:"log"`
}

// AgentRuntime reads the running agent's process figures.
func AgentRuntime(ctx context.Context, c *agentcfg.Config) (*Runtime, error) {
	var r Runtime
	if err := newAdmin(c.AdminListen).getJSON(ctx, "/ozone/runtime", &r); err != nil {
		return nil, err
	}
	return &r, nil
}

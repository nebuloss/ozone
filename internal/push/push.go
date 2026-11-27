// Package push talks to the agents' remote admin endpoints over mTLS:
// reading the config an agent runs, and loading a new one.
package push

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"time"

	"github.com/nebuloss/ozone/internal/pki"
)

// Client pushes to agents. Its zero value is not usable; use New.
type Client struct {
	http *http.Client
}

// New returns a client presenting the controller's certificate and
// trusting only the CA's root.
func New(ca *pki.CA) *Client {
	return &Client{http: &http.Client{
		Timeout: 30 * time.Second,
		Transport: &http.Transport{
			TLSClientConfig:     ca.ClientTLS(),
			TLSHandshakeTimeout: 10 * time.Second,
			ForceAttemptHTTP2:   true,
		},
	}}
}

// Running returns the config the agent at adminAPI runs.
func (c *Client) Running(ctx context.Context, adminAPI string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint(adminAPI, "/config/"), nil)
	if err != nil {
		return nil, err
	}
	body, err := c.do(req)
	if err != nil {
		return nil, fmt.Errorf("reading the running config: %w", err)
	}
	return body, nil
}

// Load sends cfg to the agent at adminAPI. The agent applies it whole or
// rejects it and keeps the running config; a rejection is returned as an
// error carrying Caddy's message.
func (c *Client) Load(ctx context.Context, adminAPI string, cfg []byte) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint(adminAPI, "/load"), bytes.NewReader(cfg))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if _, err := c.do(req); err != nil {
		return fmt.Errorf("loading the config: %w", err)
	}
	return nil
}

// Lookup is an agent's DNS answer for one name.
type Lookup struct {
	Rcode  string   `json:"rcode"`
	Result string   `json:"result"`
	Values []string `json:"values"`
}

// Dial is whether an agent could open TCP to an address.
type Dial struct {
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
	Ms    int64  `json:"ms"`
}

// Certificate is what an agent serves for a name.
type Certificate struct {
	Subject  string    `json:"subject"`
	Issuer   string    `json:"issuer"`
	DNSNames []string  `json:"dns_names"`
	NotAfter time.Time `json:"not_after"`
	Covers   bool      `json:"covers"`
	Error    string    `json:"error,omitempty"`
}

// Count is one counter of Stats.
type Count struct {
	Key   string `json:"key"`
	Value uint64 `json:"value"`
}

// Stats are an agent's DNS counters.
type Stats struct {
	Results          []Count `json:"results"`
	UpstreamFailures []Count `json:"upstream_failures"`
}

// LookupName asks the agent's DNS for name (type A unless qtype is set).
func (c *Client) LookupName(ctx context.Context, adminAPI, name, qtype string) (Lookup, error) {
	var out Lookup
	err := c.getJSON(ctx, adminAPI, "/ozone/lookup?"+url.Values{"name": {name}, "type": {qtype}}.Encode(), &out)
	return out, err
}

// DialFrom asks the agent whether it can open TCP to addr.
func (c *Client) DialFrom(ctx context.Context, adminAPI, addr string) (Dial, error) {
	var out Dial
	err := c.getJSON(ctx, adminAPI, "/ozone/dial?"+url.Values{"addr": {addr}}.Encode(), &out)
	return out, err
}

// ServedCertificate asks the agent which certificate it serves for sni.
func (c *Client) ServedCertificate(ctx context.Context, adminAPI, sni string) (Certificate, error) {
	var out Certificate
	err := c.getJSON(ctx, adminAPI, "/ozone/certificate?"+url.Values{"sni": {sni}}.Encode(), &out)
	return out, err
}

// DNSStats reads the agent's DNS counters.
func (c *Client) DNSStats(ctx context.Context, adminAPI string) (Stats, error) {
	var out Stats
	err := c.getJSON(ctx, adminAPI, "/ozone/stats", &out)
	return out, err
}

func (c *Client) getJSON(ctx context.Context, adminAPI, path string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint(adminAPI, path), nil)
	if err != nil {
		return err
	}
	body, err := c.do(req)
	if err != nil {
		return err
	}
	return json.Unmarshal(body, out)
}

// Outcome of Sync.
const (
	UpToDate  = "up to date"
	WouldPush = "would push"
	Pushed    = "pushed"
)

// Sync brings the agent at adminAPI to want: nothing if it already runs
// it, otherwise a load (or, with dry, just the report).
func (c *Client) Sync(ctx context.Context, adminAPI string, want []byte, dry bool) (string, error) {
	running, err := c.Running(ctx, adminAPI)
	if err != nil {
		return "", err
	}
	same, err := Same(running, want)
	if err != nil {
		return "", err
	}
	switch {
	case same:
		return UpToDate, nil
	case dry:
		return WouldPush, nil
	}
	if err := c.Load(ctx, adminAPI, want); err != nil {
		return "", err
	}
	return Pushed, nil
}

// Same reports whether two configs are the same JSON value, whatever their
// formatting and key order.
func Same(a, b []byte) (bool, error) {
	var va, vb any
	if err := json.Unmarshal(a, &va); err != nil {
		return false, err
	}
	if err := json.Unmarshal(b, &vb); err != nil {
		return false, err
	}
	return reflect.DeepEqual(va, vb), nil
}

// Error is a refusal from an agent's admin endpoint.
type Error struct {
	Status  int
	Message string
}

func (e *Error) Error() string { return fmt.Sprintf("agent answered %d: %s", e.Status, e.Message) }

func (c *Client) do(req *http.Request) ([]byte, error) {
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode/100 != 2 {
		msg := strings.TrimSpace(string(body))
		var caddyErr struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(body, &caddyErr) == nil && caddyErr.Error != "" {
			msg = caddyErr.Error
		}
		return nil, &Error{Status: resp.StatusCode, Message: msg}
	}
	return body, nil
}

func endpoint(adminAPI, path string) string {
	return strings.TrimSuffix(adminAPI, "/") + path
}

// IsRefusal reports whether err is the agent refusing (as opposed to the
// agent being unreachable).
func IsRefusal(err error) bool {
	var e *Error
	return errors.As(err, &e)
}

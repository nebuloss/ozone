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

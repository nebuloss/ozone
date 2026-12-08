package agentcmd

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

// admin talks to Caddy's local admin endpoint.
type admin struct {
	base   string
	client *http.Client
}

func newAdmin(listen string) *admin {
	return &admin{base: "http://" + listen, client: &http.Client{Timeout: 30 * time.Second, Transport: transportFor(listen)}}
}

// transports holds one transport per address (host:port), for the life of
// the process. The UI runs the status checks every 30 seconds and calls
// the agent on every page: a transport made per call never reused a
// connection, and each one left its idle sockets open for 90 seconds.
var transports sync.Map // address -> *http.Transport

// transportFor is the shared transport to addr: an agent's admin
// endpoint, or the web UI's listener.
func transportFor(addr string) *http.Transport {
	if t, ok := transports.Load(addr); ok {
		return t.(*http.Transport)
	}
	t := http.DefaultTransport.(*http.Transport).Clone()
	// Status opens a connection per check at once; keep them for reuse.
	t.MaxIdleConnsPerHost = 16
	// Local addresses only: never through an HTTP_PROXY from the
	// environment.
	t.Proxy = nil
	actual, _ := transports.LoadOrStore(addr, t)
	return actual.(*http.Transport)
}

// HTTPError is an error status from the agent's admin endpoint.
type HTTPError struct {
	Status int
	Msg    string
}

func (e *HTTPError) Error() string { return e.Msg }

func (a *admin) do(req *http.Request) ([]byte, error) {
	resp, err := a.client.Do(req)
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
		var e struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(body, &e) == nil && e.Error != "" {
			msg = e.Error
		}
		return nil, &HTTPError{Status: resp.StatusCode, Msg: msg}
	}
	return body, nil
}

func (a *admin) get(ctx context.Context, path string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.base+path, nil)
	if err != nil {
		return nil, err
	}
	return a.do(req)
}

func (a *admin) getJSON(ctx context.Context, path string, out any) error {
	body, err := a.get(ctx, path)
	if err != nil {
		return err
	}
	return json.Unmarshal(body, out)
}

func (a *admin) post(ctx context.Context, path string, body []byte) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.base+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	_, err = a.do(req)
	return err
}

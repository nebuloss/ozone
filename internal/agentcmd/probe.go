package agentcmd

import (
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"net/http"
	"time"

	"github.com/nebuloss/ozone/internal/agentcfg"
	"github.com/nebuloss/ozone/internal/store"
)

// ProbeTimeout bounds one site check: connecting, the answer's headers
// and reading its first 64 KiB.
const ProbeTimeout = 5 * time.Second

// Probe asks the running agent for a site's path, as a browser would ask
// the site, and returns the answer's status. It connects to the agent's
// own address (port 443 on an HTTPS site, 80 on a plain one), names the
// site in TLS and Host, and follows no redirect. The certificate isn't
// verified: the status checks it apart. The request comes from the
// agent's own address, which a site's allow list must let in.
func Probe(ctx context.Context, c *agentcfg.Config, s *agentcfg.Site, path string) (int, error) {
	scheme, port := "http", "80"
	if s.HTTPS() {
		scheme, port = "https", "443"
	}
	addr := net.JoinHostPort(c.Address, port)
	d := &net.Dialer{Timeout: ProbeTimeout}
	tr := &http.Transport{
		Proxy: nil,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return d.DialContext(ctx, "tcp", addr)
		},
		TLSClientConfig:       &tls.Config{ServerName: s.Name, InsecureSkipVerify: true}, //nolint:gosec // checked apart
		DisableKeepAlives:     true,
		ResponseHeaderTimeout: ProbeTimeout,
	}
	defer tr.CloseIdleConnections()
	client := &http.Client{
		Transport:     tr,
		Timeout:       ProbeTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, scheme+"://"+s.Name+path, nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("User-Agent", "ozone-check")
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	resp.Body.Close()
	return resp.StatusCode, nil
}

// CheckPassed says whether an answer (status, or the error that took its
// place) is what check k wants.
func CheckPassed(k store.HealthCheck, status int, err error) bool {
	if err != nil {
		return false
	}
	if k.Status == 0 {
		return status < 500
	}
	return status == k.Status
}

// CheckLine describes a check and its answer, for a report: "GET /health:
// 200", "GET /health: answered 502, want 200".
func CheckLine(k store.HealthCheck, status int, err error) string {
	want := "an answer below 500"
	if k.Status != 0 {
		want = fmt.Sprint(k.Status)
	}
	switch {
	case err != nil:
		return fmt.Sprintf("GET %s: %v", k.Path, err)
	case CheckPassed(k, status, nil):
		return fmt.Sprintf("GET %s: %d", k.Path, status)
	default:
		return fmt.Sprintf("GET %s: answered %d, want %s", k.Path, status, want)
	}
}

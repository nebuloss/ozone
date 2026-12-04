package agentapi

import (
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/caddyserver/caddy/v2"
)

func call(t *testing.T, method, target string) (*httptest.ResponseRecorder, error) {
	t.Helper()
	for _, r := range (API{}).Routes() {
		req := httptest.NewRequest(method, target, nil)
		if req.URL.Path == r.Pattern {
			w := httptest.NewRecorder()
			return w, r.Handler.ServeHTTP(w, req)
		}
	}
	t.Fatalf("no route for %s", target)
	return nil, nil
}

func status(err error) int {
	var api caddy.APIError
	if errors.As(err, &api) {
		return api.HTTPStatus
	}
	return 0
}

func TestModule(t *testing.T) {
	if id := (API{}).CaddyModule().ID; id != "admin.api.ozone" {
		t.Errorf("module ID %s", id)
	}
}

func TestGetOnly(t *testing.T) {
	if _, err := call(t, http.MethodPost, "/ozone/dial?addr=127.0.0.1:1"); status(err) != http.StatusMethodNotAllowed {
		t.Errorf("POST: %v", err)
	}
}

func TestDial(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	w, err := call(t, http.MethodGet, "/ozone/dial?addr="+addr)
	if err != nil {
		t.Fatal(err)
	}
	var d DialResult
	if err := json.Unmarshal(w.Body.Bytes(), &d); err != nil || !d.OK {
		t.Errorf("dial to a listener: %s %v", w.Body, err)
	}
	ln.Close()
	w, _ = call(t, http.MethodGet, "/ozone/dial?addr="+addr)
	if err := json.Unmarshal(w.Body.Bytes(), &d); err != nil || d.OK || d.Error == "" {
		t.Errorf("dial to nothing: %s", w.Body)
	}
	if _, err := call(t, http.MethodGet, "/ozone/dial?addr=nohost"); status(err) != http.StatusBadRequest {
		t.Errorf("bad addr: %v", err)
	}
}

func TestBadRequests(t *testing.T) {
	for _, target := range []string{"/ozone/lookup", "/ozone/lookup?name=x&type=BOGUS", "/ozone/certificate", "/ozone/certificate?sni=x&addr=nohost"} {
		if _, err := call(t, http.MethodGet, target); status(err) != http.StatusBadRequest {
			t.Errorf("%s: %v", target, err)
		}
	}
}

func TestNoDNS(t *testing.T) {
	// No config is running, so there is no zonedns app.
	for _, target := range []string{"/ozone/stats", "/ozone/lookup?name=x.example"} {
		if _, err := call(t, http.MethodGet, target); status(err) != http.StatusNotFound {
			t.Errorf("%s: %v", target, err)
		}
	}
}

func TestCertificateNothingServed(t *testing.T) {
	// Nothing listens on 127.0.0.1:443 in the test (or something else
	// does); either way the endpoint answers with a result, not an error.
	w, err := call(t, http.MethodGet, "/ozone/certificate?sni=x.example")
	if err != nil {
		t.Fatal(err)
	}
	var c CertificateResult
	if err := json.Unmarshal(w.Body.Bytes(), &c); err != nil {
		t.Fatal(err)
	}
}

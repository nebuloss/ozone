package main

import (
	"bytes"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func ctl(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var out, errOut bytes.Buffer
	code := run(args, &out, &errOut)
	return code, out.String(), errOut.String()
}

// stateDir is a controller directory holding the example sites.yaml.
func stateDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	data, err := os.ReadFile("../../deploy/sites.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "sites.yaml"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestRunVersion(t *testing.T) {
	code, out, errOut := ctl(t, "version")
	if code != 0 || !strings.HasPrefix(out, "ozonectl ") {
		t.Fatalf("exit %d, out %q, err %q", code, out, errOut)
	}
}

func TestRunUsage(t *testing.T) {
	for _, args := range [][]string{nil, {"bogus"}, {"render"}, {"ca"}} {
		if code, _, errOut := ctl(t, args...); code != 2 || !strings.Contains(errOut, "usage") {
			t.Errorf("%v: exit %d, stderr %q", args, code, errOut)
		}
	}
}

func TestCheck(t *testing.T) {
	dir := stateDir(t)
	code, out, errOut := ctl(t, "-dir", dir, "check")
	if code != 0 || !strings.Contains(out, "4 zones, 4 agents, 5 sites, valid") {
		t.Fatalf("exit %d, out %q, err %q", code, out, errOut)
	}

	if err := os.WriteFile(filepath.Join(dir, "sites.yaml"), []byte("agents: {}\nzones: {}\nsites: []\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, _, errOut := ctl(t, "-dir", dir, "check"); code != 1 || !strings.Contains(errOut, "no agents") {
		t.Errorf("invalid file: exit %d, err %q", code, errOut)
	}
}

func TestCAEnrollRender(t *testing.T) {
	dir := stateDir(t)
	t.Setenv("OZONECTL_DIR", dir)

	if code, _, errOut := ctl(t, "render", "srv"); code != 1 || !strings.Contains(errOut, "ca init") {
		t.Errorf("render without a CA: exit %d, err %q", code, errOut)
	}
	if code, out, errOut := ctl(t, "ca", "init"); code != 0 || !strings.Contains(out, "root sha256") {
		t.Fatalf("ca init: exit %d, out %q, err %q", code, out, errOut)
	}
	if code, _, _ := ctl(t, "ca", "init"); code != 1 {
		t.Error("second ca init succeeded")
	}

	code, out, errOut := ctl(t, "render", "srv")
	if code != 0 {
		t.Fatalf("render: exit %d, err %q", code, errOut)
	}
	var cfg map[string]any
	if err := json.Unmarshal([]byte(out), &cfg); err != nil {
		t.Fatalf("render output is not JSON: %v", err)
	}
	if !strings.Contains(out, `"10.0.10.1:2021"`) {
		t.Error("rendered config has no remote admin")
	}

	enrolled := filepath.Join(t.TempDir(), "srv")
	code, out, errOut = ctl(t, "enroll", "srv", enrolled)
	if code != 0 || !strings.Contains(out, "systemctl restart ozone") {
		t.Fatalf("enroll: exit %d, out %q, err %q", code, out, errOut)
	}
	for _, f := range []string{"pki/root.crt", "pki/intermediate.crt", "pki/intermediate.key", "autosave.json"} {
		if _, err := os.Stat(filepath.Join(enrolled, f)); err != nil {
			t.Errorf("enroll did not write %s", f)
		}
	}
	if _, err := os.Stat(filepath.Join(enrolled, "pki", "root.key")); err == nil {
		t.Error("enroll copied the root key")
	}
	if code, _, _ := ctl(t, "enroll", "ghost", enrolled); code != 1 {
		t.Error("enrolled an unknown agent")
	}
}

func TestPushUnreachable(t *testing.T) {
	dir := t.TempDir()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := strconv.Itoa(l.Addr().(*net.TCPAddr).Port)
	l.Close() // nothing listens there any more
	yml := `zones: {lab: {agent: lab, suffixes: [lab.test], dns: none}}
agents: {lab: {address: 127.0.0.1, admin_api: "https://127.0.0.1:` + port + `"}}
sites: []
`
	if err := os.WriteFile(filepath.Join(dir, "sites.yaml"), []byte(yml), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, _, errOut := ctl(t, "-dir", dir, "ca", "init"); code != 0 {
		t.Fatal(errOut)
	}
	code, out, _ := ctl(t, "-dir", dir, "push", "-n", "-timeout", "2s")
	if code != 1 || !strings.Contains(out, "lab      FAILED") {
		t.Errorf("push to a dead agent: exit %d, out %q", code, out)
	}
	if code, out, _ := ctl(t, "-dir", dir, "push", "ghost"); code != 1 || !strings.Contains(out, "unknown agent") {
		t.Errorf("push to an unknown agent: exit %d, out %q", code, out)
	}
}

func TestPasswd(t *testing.T) {
	dir := t.TempDir()
	var out, errOut bytes.Buffer
	e := &env{dir: dir, stdout: &out, stderr: &errOut}
	if err := e.passwd([]string{"-user", "guillaume"}, strings.NewReader("a long enough password\n")); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "password"))
	if err != nil || !strings.HasPrefix(string(data), "guillaume:$argon2id$") {
		t.Fatalf("password file: %q %v", data, err)
	}
	if info, _ := os.Stat(filepath.Join(dir, "password")); info.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", info.Mode())
	}
	if err := e.passwd(nil, strings.NewReader("short\n")); err == nil {
		t.Error("short password accepted")
	}
}

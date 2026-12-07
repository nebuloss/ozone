package agentcfg

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A hand-written file from before the database: comments everywhere,
// aligned trailing comments, blank lines, a block entry.
const handWritten = `# dev-agent: the lab.

name: dev
address: 10.0.50.1        # DEV
zones:
  - {suffix: dev.x.test, dns: authoritative}
dns:
  allow: [10.0.50.0/24]        # the lab
  upstreams:
    - {addr: 10.0.10.1}

certificates:
  # Certimate's files.
  - {name: dev, cert: /certs/dev/fullchain.pem, key: /certs/dev/privkey.pem}     # bind-mounted
  - name: spare
    cert: /certs/spare/fullchain.pem
    key: /certs/spare/privkey.pem

# The sites.
sites:
  # The forge.
  - {name: forgejo.dev.x.test, upstream: "http://10.0.50.7:3000", certificate: dev}   # git
  - name: wiki.dev.x.test
    upstream: "http://10.0.50.9"
proxy_protocol: [10.0.60.2]

ui: {name: proxy.dev.x.test, certificate: dev}   # published
`

func TestStripLegacy(t *testing.T) {
	out, err := StripLegacy([]byte(handWritten))
	if err != nil {
		t.Fatal(err)
	}
	want := `# dev-agent: the lab.

name: dev
address: 10.0.50.1        # DEV

certificates:
  # Certimate's files.
  - {name: dev, cert: /certs/dev/fullchain.pem, key: /certs/dev/privkey.pem}     # bind-mounted
  - name: spare
    cert: /certs/spare/fullchain.pem
    key: /certs/spare/privkey.pem

ui: {name: proxy.dev.x.test, certificate: dev}   # published
`
	if string(out) != want {
		t.Fatalf("stripped:\n%s\nwant:\n%s", out, want)
	}
	f, err := ParseFile(out)
	if err != nil || len(f.Legacy.Sections()) != 0 || f.Name != "dev" || len(f.Certificates) != 2 {
		t.Fatalf("stripped file: %+v %v", f, err)
	}
	// Nothing to strip: the bytes are kept as they are.
	again, err := StripLegacy(out)
	if err != nil || string(again) != string(out) {
		t.Fatalf("second strip changed the file:\n%s", again)
	}
}

func TestStripLegacyNotAMapping(t *testing.T) {
	if _, err := StripLegacy([]byte("- a\n- b\n")); err == nil {
		t.Fatal("a list was stripped")
	}
	if out, err := StripLegacy(nil); err != nil || len(out) != 0 {
		t.Fatalf("empty file: %q %v", out, err)
	}
}

func TestKeepLines(t *testing.T) {
	orig := "a: 1     # one\n\nb: 2\n"
	out := "a: 1 # one\nb: 2\n"
	if got := string(keepLines([]byte(orig), []byte(out))); got != orig {
		t.Fatalf("%q", got)
	}
	// A different meaning: the encoder's text wins.
	if got := string(keepLines([]byte("a: 1\n"), []byte("a: 2\n"))); got != "a: 2\n" {
		t.Fatalf("%q", got)
	}
	_ = strings.TrimSpace
}

func TestWriteFile(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(p, []byte("old\n"), 0o664); err != nil {
		t.Fatal(err)
	}
	// Whatever the umask: the mode kept is the file's own.
	if err := os.Chmod(p, 0o664); err != nil {
		t.Fatal(err)
	}
	if err := WriteFile(p, []byte("new\n")); err != nil {
		t.Fatal(err)
	}
	st, _ := os.Stat(p)
	b, _ := os.ReadFile(p)
	if string(b) != "new\n" || st.Mode().Perm() != 0o664 {
		t.Fatalf("%q %v", b, st.Mode())
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Fatalf("temporary file left: %v", entries)
	}
	// A directory that can't take the temporary file: rewritten in place.
	if os.Geteuid() != 0 {
		_ = os.Chmod(dir, 0o555)
		defer os.Chmod(dir, 0o755)
		if err := WriteFile(p, []byte("in place\n")); err != nil {
			t.Fatal(err)
		}
		if b, _ := os.ReadFile(p); string(b) != "in place\n" {
			t.Fatalf("%q", b)
		}
	}
}

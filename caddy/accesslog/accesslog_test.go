package accesslog

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func seqs(p Page) []uint64 {
	var s []uint64
	for _, e := range p.Entries {
		s = append(s, e.Seq)
	}
	return s
}

func equal(a, b []uint64) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestEmpty(t *testing.T) {
	b := newBuffer(4)
	p := b.since(context.Background(), 0, 10, 0)
	if p.Last != 0 || p.Entries == nil || len(p.Entries) != 0 || p.Boot == "" {
		t.Errorf("empty ring: %+v", p)
	}
	raw, _ := json.Marshal(p)
	if !strings.Contains(string(raw), `"entries":[]`) {
		t.Errorf("entries must encode as []: %s", raw)
	}
}

// TestHostAndNewest: a quiet host's entries are found among a busy one's,
// before the limit applies, and Newest takes the tail, still oldest first.
func TestHostAndNewest(t *testing.T) {
	b := newBuffer(10)
	for i := range 9 {
		host := "busy.test"
		if i == 1 || i == 4 || i == 6 {
			host = "Quiet.test"
		}
		b.add(Entry{Kind: "http", Host: host})
	}
	ctx := context.Background()
	if p := b.query(ctx, Query{Host: "quiet.test", Limit: 2}); !equal(seqs(p), []uint64{2, 5}) || p.Last != 9 {
		t.Errorf("oldest 2: %v last %d", seqs(p), p.Last)
	}
	if p := b.query(ctx, Query{Host: "quiet.test", Limit: 2, Newest: true}); !equal(seqs(p), []uint64{5, 7}) {
		t.Errorf("newest 2: %v", seqs(p))
	}
	if p := b.query(ctx, Query{Limit: 3, Newest: true}); !equal(seqs(p), []uint64{7, 8, 9}) {
		t.Errorf("newest 3 of all: %v", seqs(p))
	}
	if p := b.query(ctx, Query{Host: "quiet.test", After: 7}); len(p.Entries) != 0 || p.Last != 9 {
		t.Errorf("nothing after 7: %v", seqs(p))
	}
	// A waiting reader isn't woken by another host's entry.
	done := make(chan Page, 1)
	go func() { done <- b.query(ctx, Query{Host: "quiet.test", After: 9, Wait: 5 * time.Second}) }()
	time.Sleep(20 * time.Millisecond)
	b.add(Entry{Kind: "http", Host: "busy.test"})
	b.add(Entry{Kind: "http", Host: "quiet.test"})
	select {
	case p := <-done:
		if !equal(seqs(p), []uint64{11}) {
			t.Errorf("woken with %v", seqs(p))
		}
	case <-time.After(3 * time.Second):
		t.Fatal("waiting reader never woke")
	}
}

func TestRingPaging(t *testing.T) {
	b := newBuffer(4)
	for i := range 6 {
		b.add(Entry{Kind: "dns", Host: string(rune('a' + i))})
	}
	ctx := context.Background()
	// 1 and 2 were overwritten: an old after starts from the oldest kept.
	p := b.since(ctx, 0, 0, 0)
	if !equal(seqs(p), []uint64{3, 4, 5, 6}) || p.Last != 6 {
		t.Fatalf("after 0: %v last %d", seqs(p), p.Last)
	}
	if p.Entries[0].Host != "c" || p.Entries[3].Host != "f" || p.Entries[0].Time.IsZero() {
		t.Errorf("wrong entries: %+v", p.Entries)
	}
	// Paging forward returns the oldest first.
	if p := b.since(ctx, 1, 2, 0); !equal(seqs(p), []uint64{3, 4}) {
		t.Errorf("limit 2 after 1: %v", seqs(p))
	}
	if p := b.since(ctx, 4, 1, 0); !equal(seqs(p), []uint64{5}) {
		t.Errorf("limit 1 after 4: %v", seqs(p))
	}
	if p := b.since(ctx, 6, 10, 0); len(p.Entries) != 0 || p.Last != 6 {
		t.Errorf("after last: %v", seqs(p))
	}
	// A reader from a previous boot may be ahead.
	if p := b.since(ctx, 100, 10, 0); len(p.Entries) != 0 {
		t.Errorf("after 100: %v", seqs(p))
	}
	// Time given is kept.
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	b.add(Entry{Time: at})
	if p := b.since(ctx, 6, 10, 0); len(p.Entries) != 1 || !p.Entries[0].Time.Equal(at) {
		t.Errorf("time: %+v", p.Entries)
	}
}

func TestWaitWakes(t *testing.T) {
	b := newBuffer(4)
	b.add(Entry{})
	go func() {
		time.Sleep(50 * time.Millisecond)
		b.add(Entry{Host: "late"})
	}()
	start := time.Now()
	p := b.since(context.Background(), 1, 10, 5*time.Second)
	if !equal(seqs(p), []uint64{2}) || p.Entries[0].Host != "late" {
		t.Fatalf("woken with %v", seqs(p))
	}
	if time.Since(start) > 2*time.Second {
		t.Error("not woken by add")
	}
}

func TestWaitTimeout(t *testing.T) {
	b := newBuffer(4)
	start := time.Now()
	p := b.since(context.Background(), 0, 10, 50*time.Millisecond)
	if len(p.Entries) != 0 || time.Since(start) < 50*time.Millisecond {
		t.Errorf("timeout: %v after %s", seqs(p), time.Since(start))
	}
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(20 * time.Millisecond)
		cancel()
	}()
	start = time.Now()
	if p := b.since(ctx, 0, 10, 5*time.Second); len(p.Entries) != 0 || time.Since(start) > 2*time.Second {
		t.Errorf("cancel: %v after %s", seqs(p), time.Since(start))
	}
}

func TestManyWaiters(t *testing.T) {
	b := newBuffer(4)
	done := make(chan Page)
	for range 5 {
		go func() { done <- b.since(context.Background(), 0, 10, 5*time.Second) }()
	}
	time.Sleep(20 * time.Millisecond)
	b.add(Entry{})
	for range 5 {
		if p := <-done; !equal(seqs(p), []uint64{1}) {
			t.Errorf("waiter got %v", seqs(p))
		}
	}
}

// A line as Caddy 2.11's json encoder writes it for http.log.access.ozone.
const caddyLine = `{"level":"info","ts":1767312000.5,"logger":"http.log.access.ozone","msg":"handled request","request":{"remote_ip":"10.0.10.7","remote_port":"53122","client_ip":"10.0.10.7","proto":"HTTP/2.0","method":"GET","host":"Wiki.patapouf.club:443","uri":"/index.php?title=Main","headers":{"User-Agent":["Mozilla/5.0 (X11; Linux x86_64)"],"Accept":["text/html"],"Referer":["https://wiki.patapouf.club/"]},"tls":{"resumed":false,"version":772,"cipher_suite":4865,"proto":"h2","server_name":"wiki.patapouf.club"}},"bytes_read":0,"user_id":"","duration":0.012345,"size":5120,"status":200,"resp_headers":{"Content-Type":["text/html"]}}`

func TestParse(t *testing.T) {
	e, ok := parse([]byte(caddyLine))
	if !ok {
		t.Fatal("not parsed")
	}
	want := Entry{
		Time: time.Unix(1767312000, 5e8), Kind: "http", Client: "10.0.10.7", Host: "wiki.patapouf.club",
		Method: "GET", URI: "/index.php?title=Main", Proto: "HTTP/2.0", TLS: true, Status: 200, Size: 5120,
		DurationMs: 12.345, UserAgent: "Mozilla/5.0 (X11; Linux x86_64)", Referer: "https://wiki.patapouf.club/",
	}
	if e.DurationMs < 12.344 || e.DurationMs > 12.346 {
		t.Errorf("duration %v", e.DurationMs)
	}
	e.DurationMs = want.DurationMs
	if !e.Time.Equal(want.Time) {
		t.Errorf("time %v", e.Time)
	}
	e.Time = want.Time
	// The detail: every header, sorted, the request body's size.
	if d := e.Detail; d == nil || len(d.RequestHeaders) != 3 || d.RequestHeaders[0] != (Header{"Accept", "text/html"}) ||
		len(d.ResponseHeaders) != 1 || d.ResponseHeaders[0] != (Header{"Content-Type", "text/html"}) {
		t.Errorf("detail: %+v", e.Detail)
	}
	e.Detail = nil
	if e != want {
		t.Errorf("parsed\n%+v\nwant\n%+v", e, want)
	}

	plain := `{"ts":1,"msg":"handled request","request":{"remote_ip":"::1","host":"intranet","method":"POST","uri":"/","proto":"HTTP/1.1"},"status":502,"size":0,"duration":1.5,"write_error":"broken pipe"}`
	e, ok = parse([]byte(plain))
	if !ok || e.TLS || e.Client != "::1" || e.Host != "intranet" || e.Status != 502 || e.Error != "broken pipe" || e.DurationMs != 1500 {
		t.Errorf("plain http: %+v", e)
	}

	for _, bad := range []string{"", "garbage", "{", `{"msg":"not an access log"}`, `[1,2]`, `{"request":"x"}`} {
		if _, ok := parse([]byte(bad)); ok {
			t.Errorf("parsed %q", bad)
		}
	}
}

func TestWriter(t *testing.T) {
	w, err := Writer{}.OpenWriter()
	if err != nil {
		t.Fatal(err)
	}
	before := Since(context.Background(), 0, 0, 0).Last
	write := func(s string) {
		t.Helper()
		if n, err := w.Write([]byte(s)); n != len(s) || err != nil {
			t.Fatalf("write: %d %v", n, err)
		}
	}
	// Two lines and garbage at once, then a line split in two writes.
	write(caddyLine + "\nnot json\n" + caddyLine + "\n")
	half := len(caddyLine) / 2
	write("junk without newline")
	write(caddyLine[:half])
	write(caddyLine[half:] + "\n")
	// No trailing newline at all.
	write(caddyLine)
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	p := Since(context.Background(), before, 0, 0)
	if len(p.Entries) != 4 {
		t.Fatalf("got %d entries: %+v", len(p.Entries), p.Entries)
	}
	for _, e := range p.Entries {
		if e.Host != "wiki.patapouf.club" || e.Kind != "http" {
			t.Errorf("entry %+v", e)
		}
	}
	if (Writer{}).WriterKey() != "ozone_accesslog" {
		t.Error("writer key")
	}
}

func TestStats(t *testing.T) {
	b := newBuffer(2)
	if s := b.stats(); s.Held != 0 || s.Capacity != 2 || !s.Oldest.IsZero() {
		t.Fatalf("empty: %+v", s)
	}
	t0 := time.Now()
	for i := range 3 {
		b.add(Entry{Time: t0.Add(time.Duration(i) * time.Second)})
	}
	if s := b.stats(); s.Held != 2 || s.Total != 3 || !s.Oldest.Equal(t0.Add(time.Second)) {
		t.Fatalf("full: %+v", s)
	}
}

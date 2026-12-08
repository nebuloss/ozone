package accesslog

import (
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"strings"
	"testing"
)

func TestSensitive(t *testing.T) {
	for _, name := range []string{
		"Authorization", "proxy-authorization", "Cookie", "Set-Cookie", "X-Auth-Token", "X-CSRF-TOKEN",
		"X-Api-Key", "Apikey", "X-API_KEY", "X-Client-Secret", "X-Password", "Db-Password-Hint",
	} {
		if !Sensitive(name) {
			t.Errorf("%s isn't masked", name)
		}
	}
	for _, name := range []string{"Accept", "User-Agent", "Content-Type", "X-Forwarded-For", "Www-Authenticate", "Cookies-Policy"} {
		if Sensitive(name) {
			t.Errorf("%s is masked", name)
		}
	}
}

func TestKeepHeadersMasks(t *testing.T) {
	h := http.Header{
		"Authorization": {"Bearer abc"},
		"Cookie":        {"session=1", "theme=dark"},
		"X-Api-Key":     {"k"},
		"Accept":        {"*/*"},
	}
	got, omitted := keepHeaders(h)
	want := []Header{{"Accept", "*/*"}, {"Authorization", Masked}, {"Cookie", Masked}, {"Cookie", Masked}, {"X-Api-Key", Masked}}
	if omitted != 0 || len(got) != len(want) {
		t.Fatalf("kept %+v, %d omitted", got, omitted)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("header %d: %+v, want %+v", i, got[i], want[i])
		}
	}
	if raw, _ := json.Marshal(got); strings.Contains(string(raw), "abc") || strings.Contains(string(raw), "session") {
		t.Errorf("a secret is kept: %s", raw)
	}
	if got, omitted := keepHeaders(nil); got != nil || omitted != 0 {
		t.Errorf("no headers: %+v %d", got, omitted)
	}
}

func TestKeepHeadersCaps(t *testing.T) {
	// A long value is cut, on a character, and says so.
	long := strings.Repeat("é", maxHeaderValue)
	got, _ := keepHeaders(http.Header{"X-Long": {long}})
	v := got[0].Value
	if len(v) > maxHeaderValue || !strings.HasSuffix(v, Cut) || !strings.HasPrefix(long, strings.TrimSuffix(v, Cut)) {
		t.Errorf("cut value: %d bytes, %q…", len(v), v[len(v)-8:])
	}

	// Past the budget, values are left out and counted, the shorter ones
	// after a long one still kept.
	h := http.Header{}
	for _, c := range "ABCDEFGH" {
		h.Set("X-"+string(c), strings.Repeat("v", 600))
	}
	h.Set("X-Z", "short")
	got, omitted := keepHeaders(h)
	size := 0
	for _, x := range got {
		size += len(x.Name) + len(x.Value)
	}
	if size > maxHeaderBytes || omitted == 0 || len(got)+omitted != 9 || got[len(got)-1].Name != "X-Z" {
		t.Errorf("capped: %d bytes in %d headers, %d omitted", size, len(got), omitted)
	}

	// Many small ones: at most maxHeaders lines.
	h = http.Header{}
	for i := range 100 {
		h.Set("X-"+strings.Repeat("a", i%10)+string(rune('a'+i/10)), "1")
	}
	got, omitted = keepHeaders(h)
	if len(got) != maxHeaders || omitted != 100-maxHeaders {
		t.Errorf("many: %d kept, %d omitted", len(got), omitted)
	}
}

func TestKeepAnswer(t *testing.T) {
	var rs []Record
	for range 25 {
		rs = append(rs, Record{Name: "x.example.", Type: "A", TTL: 300, Value: "192.0.2.1"})
	}
	got, omitted := KeepAnswer(rs)
	if len(got) != MaxRecords || omitted != 5 || got[0] != rs[0] {
		t.Errorf("capped: %d kept, %d omitted", len(got), omitted)
	}
	txt := strings.Repeat("t", 1000)
	got, omitted = KeepAnswer([]Record{{Name: "t.example.", Type: "TXT", Value: txt}})
	if omitted != 0 || len(got[0].Value) > maxRecordValue || !strings.HasSuffix(got[0].Value, Cut) {
		t.Errorf("long value: %d bytes", len(got[0].Value))
	}
}

var idFormat = regexp.MustCompile(`^[A-Za-z0-9_-]{22}$`)

func TestIDs(t *testing.T) {
	b := newBuffer(3000)
	seen := map[string]bool{}
	for i := range 3000 {
		b.add(Entry{Kind: "dns", Host: "id.test", Detail: &Detail{BytesRead: int64(i)}})
	}
	p := b.query(context.Background(), Query{})
	for _, e := range p.Entries {
		if !idFormat.MatchString(e.ID) || seen[e.ID] {
			t.Fatalf("id %q of %d: malformed or repeated", e.ID, e.Seq)
		}
		seen[e.ID] = true
		if e.Detail != nil {
			t.Fatalf("a list carries the detail: %+v", e)
		}
	}
	// Another ring (another process) has other ids for the same Seqs.
	if other := newBuffer(1); idOf(other.ids, 1) == idOf(b.ids, 1) {
		t.Error("two keys, one id")
	}
}

func TestGet(t *testing.T) {
	b := newBuffer(2)
	b.add(Entry{Kind: "http", Host: "a.test", Detail: &Detail{BytesRead: 1}})
	first := b.query(context.Background(), Query{}).Entries[0]
	e, ok := b.get(first.ID)
	if !ok || e.Seq != 1 || e.Host != "a.test" || e.Detail == nil || e.Detail.BytesRead != 1 {
		t.Fatalf("get: %+v %v", e, ok)
	}
	for _, id := range []string{"", "nope", strings.Repeat("A", idLen), first.ID + "A", idOf(newBuffer(1).ids, 1)} {
		if _, ok := b.get(id); ok {
			t.Errorf("found %q", id)
		}
	}
	// Not yet written: a Seq past the newest.
	if _, ok := b.get(idOf(b.ids, 2)); ok {
		t.Error("found an entry not added yet")
	}
	// Pushed out of the ring: gone.
	b.add(Entry{Host: "b.test"})
	b.add(Entry{Host: "c.test"})
	if _, ok := b.get(first.ID); ok {
		t.Error("found an entry the ring dropped")
	}
	if e, ok := b.get(idOf(b.ids, 3)); !ok || e.Host != "c.test" {
		t.Errorf("newest: %+v %v", e, ok)
	}
}

package accesslog

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"maps"
	"net/http"
	"slices"
	"strings"
	"unicode/utf8"
)

// Detail is the part of an entry only its own page shows (Get, GET
// /ozone/logs/{id}): the headers, the upstream, the DNS answer. Lists
// leave it out, so a page of 500 rows stays as light as before. It is
// never changed once the entry is added, so readers share it.
//
// No body is kept, request or response: they would cost far more memory
// than the rest together and hold what the headers' masking keeps out.
type Detail struct {
	// The request's headers (Host aside: it is the entry's Host), sorted
	// by name, one line per value, the sensitive ones masked (see
	// Masked) and the whole capped (maxHeaderBytes, maxHeaders):
	// RequestHeadersOmitted counts the values dropped.
	RequestHeaders        []Header `json:"request_headers,omitempty"`
	RequestHeadersOmitted int      `json:"request_headers_omitted,omitempty"`
	// The same for the response's headers, as the client got them.
	ResponseHeaders        []Header `json:"response_headers,omitempty"`
	ResponseHeadersOmitted int      `json:"response_headers_omitted,omitempty"`
	// BytesRead is the request body's size, as read by the agent.
	BytesRead int64 `json:"bytes_read,omitempty"`
	// The upstream the agent proxied to (host:port), its status and how
	// long it took to send its headers. Empty when nothing was proxied (a
	// redirect, a refusal) or it couldn't be reached (status 0).
	Upstream       string  `json:"upstream,omitempty"`
	UpstreamStatus int     `json:"upstream_status,omitempty"`
	UpstreamMs     float64 `json:"upstream_ms,omitempty"`

	// DNS: the answer section the client got, capped (MaxRecords,
	// maxAnswerBytes): AnswerOmitted counts the records dropped.
	// Truncated: it didn't fit in UDP and went out empty with TC set, for
	// the client to ask again over TCP.
	Answer        []Record `json:"answer,omitempty"`
	AnswerOmitted int      `json:"answer_omitted,omitempty"`
	Truncated     bool     `json:"truncated,omitempty"`
}

// Header is one header line.
type Header struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// Record is one resource record of a DNS answer.
type Record struct {
	Name  string `json:"name"`
	Type  string `json:"type"`
	TTL   uint32 `json:"ttl"`
	Value string `json:"value"`
}

/*
 * What the detail may hold. Bounded so the 5000-entry ring stays bounded:
 * an HTTP entry holds at most 2 × 2 KiB of header text plus 2 × 32 header
 * lines (32 bytes each), about 6 KiB with the rest; a DNS entry at most
 * 2 KiB of record text plus 20 records (56 bytes each), about 3.5 KiB.
 * Worst case, every entry at its cap, ~31 MiB for the ring; typical
 * requests (a dozen headers each way) ~2 KiB, ~10 MiB for 5000.
 */
const (
	maxHeaderBytes = 2 << 10 // header text kept per side (request, response): names and values
	maxHeaders     = 32      // header lines kept per side
	maxHeaderValue = 1 << 10 // a longer value is cut, ending with Cut
	MaxRecords     = 20      // answer records kept
	maxAnswerBytes = 2 << 10 // their text: names and values
	maxRecordValue = 256     // a longer value (a TXT record) is cut, ending with Cut
)

// Masked replaces the value of a sensitive header: its name stays, so
// a reader still sees that one was sent.
const Masked = "•••"

// Cut ends a value cut short.
const Cut = "…"

// Sensitive reports whether a header carries a credential, whose value is
// never kept: Authorization and Cookie and their kin, and any name with
// token, secret, api-key (apikey, api_key) or password in it.
func Sensitive(name string) bool {
	switch {
	case strings.EqualFold(name, "Authorization"),
		strings.EqualFold(name, "Proxy-Authorization"),
		strings.EqualFold(name, "Cookie"),
		strings.EqualFold(name, "Set-Cookie"):
		return true
	}
	for _, word := range []string{"token", "secret", "api-key", "apikey", "api_key", "password"} {
		if containsFold(name, word) {
			return true
		}
	}
	return false
}

// containsFold is strings.Contains, case aside, word being lowercase: no
// lowered copy of name for every header of every request.
func containsFold(s, word string) bool {
	for i := 0; i+len(word) <= len(s); i++ {
		if strings.EqualFold(s[i:i+len(word)], word) {
			return true
		}
	}
	return false
}

// cut shortens v to at most n bytes (whole UTF-8 characters), ending with
// Cut when something was left out.
func cut(v string, n int) string {
	if len(v) <= n {
		return v
	}
	n -= len(Cut)
	for n > 0 && !utf8.RuneStart(v[n]) {
		n--
	}
	return v[:n] + Cut
}

// keepHeaders returns h as Detail keeps it: sorted, masked, capped, and
// how many values were left out. The text kept is copied into one string,
// so the entry holds that and nothing of the request's own memory.
func keepHeaders(h http.Header) ([]Header, int) {
	if len(h) == 0 {
		return nil, 0
	}
	var kept []Header
	used, omitted := 0, 0
	for _, name := range slices.Sorted(maps.Keys(h)) {
		for _, v := range h[name] {
			if Sensitive(name) {
				v = Masked
			} else {
				v = cut(v, maxHeaderValue)
			}
			// A line too long for what is left is skipped, not cut: the
			// shorter ones after it may still fit.
			if len(kept) == maxHeaders || used+len(name)+len(v) > maxHeaderBytes {
				omitted++
				continue
			}
			used += len(name) + len(v)
			kept = append(kept, Header{Name: name, Value: v})
		}
	}
	if len(kept) == 0 {
		return nil, omitted
	}
	var b strings.Builder
	b.Grow(used)
	for _, x := range kept {
		b.WriteString(x.Name)
		b.WriteString(x.Value)
	}
	all, at := b.String(), 0
	out := make([]Header, len(kept))
	for i, x := range kept {
		n, v := len(x.Name), len(x.Value)
		out[i] = Header{Name: all[at : at+n], Value: all[at+n : at+n+v]}
		at += n + v
	}
	return out, omitted
}

// KeepAnswer returns records as Detail keeps them: in order, values cut
// to maxRecordValue, capped, and how many were left out. caddy/zonedns
// gives the answer section it sent.
func KeepAnswer(records []Record) ([]Record, int) {
	var out []Record
	used := 0
	for i, r := range records {
		r.Value = cut(r.Value, maxRecordValue)
		if len(out) == MaxRecords || used+len(r.Name)+len(r.Value) > maxAnswerBytes {
			return out, len(records) - i
		}
		used += len(r.Name) + len(r.Value)
		out = append(out, r)
	}
	return out, 0
}

/*
 * Entry ids. An id is the entry's Seq encrypted with AES under a key drawn
 * when the ring is made, base64url (22 characters): unguessable without the
 * key, unique by construction (AES is a permutation, and Seq never repeats
 * within a process), and read back to the Seq by decrypting it, so finding
 * an entry by id is an index into the ring, with no map to keep. The key
 * dies with the process: an id from before a restart decrypts to nonsense
 * and is not found.
 */

const idLen = 22 // base64url of 16 bytes, unpadded

func newIDCipher() cipher.Block {
	key := make([]byte, 16)
	_, _ = rand.Read(key)
	block, err := aes.NewCipher(key)
	if err != nil {
		panic(err) // a 16-byte key is always valid
	}
	return block
}

// idOf is Seq's id.
func idOf(c cipher.Block, seq uint64) string {
	var b [16]byte
	binary.BigEndian.PutUint64(b[8:], seq)
	c.Encrypt(b[:], b[:])
	return base64.RawURLEncoding.EncodeToString(b[:])
}

// seqOf is the Seq an id stands for; false for anything that isn't an id
// of this key (its first half must decrypt to zeroes: 2^-64 for a guess).
func seqOf(c cipher.Block, id string) (uint64, bool) {
	if len(id) != idLen {
		return 0, false
	}
	var b [16]byte
	if n, err := base64.RawURLEncoding.Decode(b[:], []byte(id)); err != nil || n != 16 {
		return 0, false
	}
	c.Decrypt(b[:], b[:])
	if binary.BigEndian.Uint64(b[:8]) != 0 {
		return 0, false
	}
	return binary.BigEndian.Uint64(b[8:]), true
}

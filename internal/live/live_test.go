package live

import (
	"os"
	"regexp"
	"strings"
	"testing"
	"time"
)

func recv(t *testing.T, s *Sub) Notice {
	t.Helper()
	select {
	case n, ok := <-s.C:
		if !ok {
			t.Fatal("subscription closed")
		}
		return n
	case <-time.After(2 * time.Second):
		t.Fatal("no notice")
	}
	return Notice{}
}

func TestNoticesOnlyForSubscribedTopics(t *testing.T) {
	h := New()
	stop := make(chan struct{})
	defer close(stop)
	go h.Run(stop)
	s := h.Subscribe([]Topic{Sites})
	h.Changed(Checks)
	h.Changed(Sites)
	if n := recv(t, s); n.Topic != Sites || n.Version != 1 {
		t.Fatalf("got %+v", n)
	}
	if !h.Watched(Sites) || h.Watched(Logs) {
		t.Fatal("Watched is wrong")
	}
	h.Unsubscribe(s)
	if h.Watched(Sites) {
		t.Fatal("still watched after Unsubscribe")
	}
}

func TestBurstIsOneNotice(t *testing.T) {
	h := New()
	s := h.Subscribe([]Topic{Logs})
	for range 50 {
		h.Changed(Logs)
	}
	now := time.Now()
	h.flush(now)
	h.Changed(Logs)
	h.flush(now.Add(10 * time.Millisecond)) // inside the interval: held
	if len(s.C) != 1 {
		t.Fatalf("%d notices, want 1", len(s.C))
	}
	h.flush(now.Add(time.Second))
	if len(s.C) != 2 {
		t.Fatalf("%d notices, want 2 once the interval passed", len(s.C))
	}
}

func TestFullSubscriberResyncs(t *testing.T) {
	h := New()
	s := h.Subscribe([]Topic{Sites})
	now := time.Now()
	for i := range cap(s.C) + 5 {
		h.Changed(Sites)
		h.flush(now.Add(time.Duration(i) * time.Second))
	}
	for len(s.C) > 0 {
		<-s.C
	}
	h.flush(now.Add(time.Hour))
	if n := recv(t, s); !n.Resync {
		t.Fatalf("got %+v, want a resync", n)
	}
}

func TestStopClosesStreams(t *testing.T) {
	h := New()
	stop := make(chan struct{})
	done := make(chan struct{})
	s := h.Subscribe([]Topic{Sites})
	go func() { h.Run(stop); close(done) }()
	close(stop)
	<-done
	if _, ok := <-s.C; ok {
		t.Fatal("subscription still open")
	}
	if _, ok := <-h.Subscribe([]Topic{Sites}).C; ok {
		t.Fatal("a subscription after stop is open")
	}
}

// The app lists the same topics in the same order.
func TestTopicsMirrored(t *testing.T) {
	b, err := os.ReadFile("../../web/src/live.ts")
	if err != nil {
		t.Skip("web/src/live.ts:", err)
	}
	m := regexp.MustCompile(`(?s)export const TOPICS = \[(.*?)\]`).FindSubmatch(b)
	if m == nil {
		t.Fatal("no TOPICS in web/src/live.ts")
	}
	var got []string
	for _, q := range regexp.MustCompile(`'([a-z]+)'`).FindAllSubmatch(m[1], -1) {
		got = append(got, string(q[1]))
	}
	var want []string
	for _, x := range Topics {
		want = append(want, string(x.Topic))
	}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("web/src/live.ts lists %v, the hub %v", got, want)
	}
}

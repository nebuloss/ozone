package ui

import (
	"errors"
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"
)

// Wrong passwords sent at once from one client: no more than
// loginFailures are checked, the others are refused before their check,
// and the client is then locked out, its right password included.
func TestConcurrentLoginsCantExceedLimit(t *testing.T) {
	f := newFixture(t)
	failureBackoff = 100 * time.Millisecond
	t.Cleanup(func() { failureBackoff = 0 })
	const attempts = 15
	var wg sync.WaitGroup
	codes := make(chan int, attempts)
	for range attempts {
		wg.Add(1)
		go func() {
			defer wg.Done()
			code, _ := f.do("POST", "/api/login", map[string]string{"user": "admin", "password": "wrong password!"}, nil)
			codes <- code
		}()
	}
	wg.Wait()
	close(codes)
	count := map[int]int{}
	for c := range codes {
		count[c]++
	}
	if count[http.StatusUnauthorized] > loginFailures || count[http.StatusUnauthorized]+count[http.StatusTooManyRequests] != attempts {
		t.Fatalf("answers %v: more than %d passwords checked", count, loginFailures)
	}
	if code, _ := f.do("POST", "/api/login", map[string]string{"user": "admin", "password": password}, nil); code != http.StatusTooManyRequests {
		t.Fatalf("not locked out: %d", code)
	}
}

func TestLoginAttemptCounting(t *testing.T) {
	ss := newSessions()
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	ss.now = func() time.Time { return now }

	// Attempts in progress count as failures until they end.
	for i := range loginFailures {
		if err := ss.begin("10.0.0.1"); err != nil {
			t.Fatalf("attempt %d: %v", i+1, err)
		}
	}
	if err := ss.begin("10.0.0.1"); !errors.Is(err, errLockedOut) {
		t.Fatalf("attempts in progress past the limit: %v", err)
	}
	ss.end("10.0.0.1", false) // a success frees its place
	if err := ss.begin("10.0.0.1"); err != nil {
		t.Fatalf("after a success: %v", err)
	}
	for range loginFailures {
		ss.end("10.0.0.1", true)
	}
	if err := ss.begin("10.0.0.1"); !errors.Is(err, errLockedOut) {
		t.Fatalf("after %d failures: %v", loginFailures, err)
	}
	if len(ss.pending) != 0 {
		t.Errorf("pending left: %v", ss.pending)
	}

	// Every client together: loginsPerMinute a minute.
	now = now.Add(time.Hour)
	ss = newSessions()
	ss.now = func() time.Time { return now }
	for i := range loginsPerMinute {
		client := fmt.Sprintf("10.0.1.%d", i)
		if err := ss.begin(client); err != nil {
			t.Fatalf("client %d: %v", i, err)
		}
		ss.end(client, true)
	}
	if err := ss.begin("10.0.2.1"); !errors.Is(err, errTooManyTries) {
		t.Fatalf("past the global cap: %v", err)
	}
	now = now.Add(61 * time.Second)
	if err := ss.begin("10.0.2.1"); err != nil {
		t.Fatalf("a minute later: %v", err)
	}
}

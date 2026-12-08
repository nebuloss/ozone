// Package live tells the web UI's open tabs that something changed, after
// claudication's hub: a fixed list of topics, each with a version that a
// change bumps, and one server-sent event stream per tab carrying only
// "this topic changed" notices. A tab reads the data again through the
// ordinary API, so a notice never carries anything a reader could miss.
//
// Publishing never blocks: Changed bumps a counter and wakes the hub, which
// sends at most one notice per topic per interval, so a burst of changes is
// one notice.
package live

import (
	"sync"
	"sync/atomic"
	"time"
)

// Topic is a kind of data a tab may be showing.
type Topic string

// The topics, in the order web/src/live.ts lists them.
const (
	Sites        Topic = "sites"        // sites, added, edited or removed
	Certificates Topic = "certificates" // declared certificates, or their files
	Checks       Topic = "checks"       // a new status report
	Config       Topic = "config"       // the configuration changed (config.yaml or the database)
	Logs         Topic = "logs"         // the agent logged requests or queries
	Notices      Topic = "notices"      // a notification was marked read
)

// Topics lists every topic with the least time between two of its notices.
var Topics = []struct {
	Topic Topic
	Every time.Duration
}{
	{Sites, 0},
	{Certificates, 0},
	{Checks, 0},
	{Config, 0},
	{Logs, 500 * time.Millisecond},
	{Notices, 0},
}

// Notice is one message of a stream: Topic changed and is now at Version,
// or, with Resync, the subscriber missed notices and should read everything.
type Notice struct {
	Seq     uint64
	Topic   Topic
	Version uint64
	Resync  bool
}

// Sub is one stream's subscription. C is closed when the hub stops.
type Sub struct {
	C      chan Notice
	topics map[Topic]bool
	behind bool
}

// Hub fans changes out to subscribers. The zero value is not usable: New.
type Hub struct {
	idx     map[Topic]int
	version []atomic.Uint64
	wake    chan struct{}

	mu      sync.Mutex
	subs    map[*Sub]bool
	told    []uint64
	notices []uint64 // per topic, how many notices went out
	last    []time.Time
	seq     uint64
	closed  bool
}

// New returns a hub; Run sends its notices.
func New() *Hub {
	h := &Hub{
		idx:     map[Topic]int{},
		version: make([]atomic.Uint64, len(Topics)),
		wake:    make(chan struct{}, 1),
		subs:    map[*Sub]bool{},
		told:    make([]uint64, len(Topics)),
		notices: make([]uint64, len(Topics)),
		last:    make([]time.Time, len(Topics)),
	}
	for i, t := range Topics {
		h.idx[t.Topic] = i
	}
	return h
}

// Changed records that topics changed. Cheap, never blocks; safe on a nil
// hub.
func (h *Hub) Changed(topics ...Topic) {
	if h == nil {
		return
	}
	for _, t := range topics {
		if i, ok := h.idx[t]; ok {
			h.version[i].Add(1)
		}
	}
	select {
	case h.wake <- struct{}{}:
	default:
	}
}

// Version is how many times t changed: a reader holding something derived
// from t knows it is stale when this moved. 0 for an unknown topic.
func (h *Hub) Version(t Topic) uint64 {
	if i, ok := h.idx[t]; ok {
		return h.version[i].Load()
	}
	return 0
}

// Known reports whether t is a topic.
func (h *Hub) Known(t Topic) bool {
	_, ok := h.idx[t]
	return ok
}

// Subscribe opens a subscription to topics.
func (h *Hub) Subscribe(topics []Topic) *Sub {
	s := &Sub{C: make(chan Notice, 32), topics: map[Topic]bool{}}
	for _, t := range topics {
		s.topics[t] = true
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		close(s.C)
		return s
	}
	h.subs[s] = true
	return s
}

// Unsubscribe ends a subscription.
func (h *Hub) Unsubscribe(s *Sub) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.subs[s] {
		delete(h.subs, s)
		close(s.C)
	}
}

// Watched reports whether any open stream follows t: work that only feeds
// a topic can stop when nobody is looking.
func (h *Hub) Watched(t Topic) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	for s := range h.subs {
		if s.topics[t] {
			return true
		}
	}
	return false
}

// Run sends notices until stop is closed, then closes every subscription,
// which ends every stream: the tabs reconnect, to the next process if this
// one is going away.
func (h *Hub) Run(stop <-chan struct{}) {
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-stop:
			h.close()
			return
		case <-h.wake:
		case <-tick.C:
		}
		h.flush(time.Now())
	}
}

func (h *Hub) flush(now time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for i, t := range Topics {
		v := h.version[i].Load()
		if v == h.told[i] || now.Sub(h.last[i]) < t.Every {
			continue
		}
		h.told[i], h.last[i] = v, now
		h.notices[i]++
		h.seq++
		n := Notice{Seq: h.seq, Topic: t.Topic, Version: v}
		for s := range h.subs {
			if !s.topics[t.Topic] {
				continue
			}
			h.send(s, n)
		}
	}
	// A subscriber that fell behind gets one resync once it has room.
	for s := range h.subs {
		if s.behind {
			h.seq++
			if len(s.C) < cap(s.C) {
				s.behind = false
				s.C <- Notice{Seq: h.seq, Resync: true}
			}
		}
	}
}

func (h *Hub) send(s *Sub, n Notice) {
	if s.behind {
		return
	}
	select {
	case s.C <- n:
	default:
		s.behind = true
	}
}

func (h *Hub) close() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.closed = true
	for s := range h.subs {
		close(s.C)
		delete(h.subs, s)
	}
}

// TopicStats is one topic's figures since the hub started.
type TopicStats struct {
	Topic   Topic  `json:"topic"`
	Changes uint64 `json:"changes"` // times it changed
	Notices uint64 `json:"notices"` // times the streams were told: changes folded by the interval are told once
	Streams int    `json:"streams"` // streams following it now
}

// Stats is how changes reach the tabs, now.
type Stats struct {
	Streams int          `json:"streams"`
	Topics  []TopicStats `json:"topics"`
}

// Stats reports the hub's figures.
func (h *Hub) Stats() Stats {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := Stats{Streams: len(h.subs)}
	for i, t := range Topics {
		ts := TopicStats{Topic: t.Topic, Changes: h.version[i].Load(), Notices: h.notices[i]}
		for s := range h.subs {
			if s.topics[t.Topic] {
				ts.Streams++
			}
		}
		out.Topics = append(out.Topics, ts)
	}
	return out
}

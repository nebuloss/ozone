package zonedns

import (
	"sort"
	"sync"
	"sync/atomic"
)

// Result labels counted per query.
const (
	resultLocal     = "local"     // answered from owned records
	resultNXDomain  = "nxdomain"  // owned zone, no such name
	resultNoData    = "nodata"    // owned name, no record of that type
	resultCache     = "cache"     // forwarded answer served from cache
	resultForwarded = "forwarded" // forwarded and answered by an upstream
	resultUpstream  = "servfail"  // every upstream failed
	resultRefused   = "refused"   // client not allowed, or nowhere to forward
	resultLimited   = "ratelimit" // client over its rate limit
	resultBad       = "formerr"   // malformed or unsupported query
	resultRejected  = "rejected"  // LookupServer: the answer has an address the server must not give
)

// stats counts queries by result and upstream failures, in process. It has
// no exporter: the controller reads a snapshot through the agent.
type stats struct {
	mu       sync.Mutex
	results  map[string]*atomic.Uint64
	failures map[string]*atomic.Uint64
}

func newStats() *stats {
	return &stats{results: map[string]*atomic.Uint64{}, failures: map[string]*atomic.Uint64{}}
}

func (s *stats) query(result string) { s.counter(s.results, result).Add(1) }

func (s *stats) upstreamFailure(label string) { s.counter(s.failures, label).Add(1) }

func (s *stats) counter(m map[string]*atomic.Uint64, key string) *atomic.Uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := m[key]
	if !ok {
		c = new(atomic.Uint64)
		m[key] = c
	}
	return c
}

// Count is one counter of a Snapshot.
type Count struct {
	Key   string `json:"key"`
	Value uint64 `json:"value"`
}

// Snapshot is a point-in-time copy of the counters, sorted by key.
type Snapshot struct {
	Results          []Count `json:"results"`
	UpstreamFailures []Count `json:"upstream_failures"`
}

func (s *stats) snapshot() Snapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	return Snapshot{Results: sorted(s.results), UpstreamFailures: sorted(s.failures)}
}

func sorted(m map[string]*atomic.Uint64) []Count {
	out := make([]Count, 0, len(m))
	for k, v := range m {
		out = append(out, Count{Key: k, Value: v.Load()})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out
}

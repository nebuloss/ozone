// dnsblast sends DNS queries over UDP as fast as -c workers get answers:
// a load test of an agent's resolver (tools/loadtest/run.sh).
//
//	dnsblast -s 10.0.50.63:53 -c 32 -d 10s name [name...]
package main

import (
	"encoding/binary"
	"flag"
	"fmt"
	"math/rand/v2"
	"net"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

func query(id uint16, name string) []byte {
	b := make([]byte, 12, 64)
	binary.BigEndian.PutUint16(b[0:], id)
	b[2] = 1 // RD
	binary.BigEndian.PutUint16(b[4:], 1)
	for _, l := range strings.Split(strings.TrimSuffix(name, "."), ".") {
		b = append(b, byte(len(l)))
		b = append(b, l...)
	}
	return append(b, 0, 0, 1, 0, 1) // A, IN
}

func main() {
	server := flag.String("s", "10.0.50.63:53", "server")
	conc := flag.Int("c", 32, "workers")
	dur := flag.Duration("d", 10*time.Second, "how long")
	flag.Parse()
	names := flag.Args()
	var ok, lost atomic.Int64
	var mu sync.Mutex
	rcodes := map[int]int{}
	var lat []time.Duration
	deadline := time.Now().Add(*dur)
	start := time.Now()
	var wg sync.WaitGroup
	for i := 0; i < *conc; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			conn, err := net.Dial("udp", *server)
			if err != nil {
				panic(err)
			}
			defer conn.Close()
			buf := make([]byte, 1500)
			var mine []time.Duration
			mrc := map[int]int{}
			for n := 0; time.Now().Before(deadline); n++ {
				id := uint16(rand.Uint32())
				t0 := time.Now()
				conn.Write(query(id, names[n%len(names)]))
				conn.SetReadDeadline(time.Now().Add(time.Second))
				for {
					m, err := conn.Read(buf)
					if err != nil {
						lost.Add(1)
						break
					}
					if m >= 12 && binary.BigEndian.Uint16(buf) == id {
						mine = append(mine, time.Since(t0))
						mrc[int(buf[3]&15)]++
						ok.Add(1)
						break
					}
				}
			}
			mu.Lock()
			lat = append(lat, mine...)
			for k, v := range mrc {
				rcodes[k] += v
			}
			mu.Unlock()
		}()
	}
	wg.Wait()
	el := time.Since(start).Seconds()
	sort.Slice(lat, func(i, j int) bool { return lat[i] < lat[j] })
	p := func(f float64) time.Duration {
		if len(lat) == 0 {
			return 0
		}
		return lat[min(len(lat)-1, int(float64(len(lat))*f))].Round(10 * time.Microsecond)
	}
	fmt.Printf("dns c=%-3d %7.0f q/s  p50 %-9v p99 %-9v lost %d rcodes %v  %v\n", *conc, float64(ok.Load())/el, p(.5), p(.99), lost.Load(), rcodes, names)
}

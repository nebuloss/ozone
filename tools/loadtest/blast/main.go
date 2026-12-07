// blast drives load at a site and reports what it got: a load test of
// an agent (tools/loadtest/run.sh).
//
//	blast -mode req  -c 64 -d 15s URL   small requests: rate and latency
//	blast -mode down -c 6  -d 15s URL   parallel downloads: throughput
//	blast -mode up   -c 6  -d 15s URL   parallel uploads: throughput
//	blast -mode get URL                 one GET, the body to stdout
//
// -connect host:port dials there whatever the URL's host, so a site is
// reached by its name (Host and SNI) at a chosen address.
package main

import (
	"context"
	"crypto/tls"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"sort"
	"sync"
	"sync/atomic"
	"time"
)

type zeros struct{ left int64 }

func (z *zeros) Read(p []byte) (int, error) {
	if z.left <= 0 {
		return 0, io.EOF
	}
	n := int64(len(p))
	if n > z.left {
		n = z.left
	}
	clear(p[:n])
	z.left -= n
	return int(n), nil
}

func main() {
	mode := flag.String("mode", "req", "req, down, up or get")
	conc := flag.Int("c", 32, "concurrent connections")
	dur := flag.Duration("d", 15*time.Second, "how long")
	connect := flag.String("connect", "", "dial this host:port instead of the URL's")
	upMB := flag.Int("upmb", 25, "MiB per upload")
	newConn := flag.Bool("new", false, "a new connection per request (no keep-alive)")
	flag.Parse()
	url := flag.Arg(0)

	dialer := &net.Dialer{Timeout: 5 * time.Second}
	tr := &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			if *connect != "" {
				addr = *connect
			}
			return dialer.DialContext(ctx, network, addr)
		},
		TLSClientConfig:     &tls.Config{InsecureSkipVerify: true},
		MaxIdleConnsPerHost: *conc * 2,
		DisableKeepAlives:   *newConn,
		DisableCompression:  true,
		ForceAttemptHTTP2:   false,
		TLSNextProto:        map[string]func(string, *tls.Conn) http.RoundTripper{},
	}
	client := &http.Client{Transport: tr, Timeout: 120 * time.Second}

	if *mode == "get" {
		resp, err := client.Get(url)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		io.Copy(os.Stdout, resp.Body)
		resp.Body.Close()
		return
	}

	var (
		reqs, errs, bytes atomic.Int64
		mu                sync.Mutex
		lat               []time.Duration
		codes             = map[int]int{}
	)
	deadline := time.Now().Add(*dur)
	start := time.Now()
	var wg sync.WaitGroup
	for i := 0; i < *conc; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var mine []time.Duration
			for time.Now().Before(deadline) {
				var req *http.Request
				if *mode == "up" {
					size := int64(*upMB) << 20
					req, _ = http.NewRequest("POST", url, &zeros{left: size})
					req.ContentLength = size
				} else {
					req, _ = http.NewRequest("GET", url, nil)
				}
				t0 := time.Now()
				resp, err := client.Do(req)
				if err != nil {
					errs.Add(1)
					continue
				}
				n, _ := io.Copy(io.Discard, resp.Body)
				resp.Body.Close()
				mine = append(mine, time.Since(t0))
				reqs.Add(1)
				if *mode == "up" {
					bytes.Add(int64(*upMB) << 20)
				} else {
					bytes.Add(n)
				}
				mu.Lock()
				codes[resp.StatusCode]++
				mu.Unlock()
			}
			mu.Lock()
			lat = append(lat, mine...)
			mu.Unlock()
		}()
	}
	wg.Wait()
	el := time.Since(start).Seconds()
	sort.Slice(lat, func(i, j int) bool { return lat[i] < lat[j] })
	pct := func(p float64) time.Duration {
		if len(lat) == 0 {
			return 0
		}
		return lat[min(len(lat)-1, int(float64(len(lat))*p))]
	}
	fmt.Printf("%-4s c=%-3d %6.0f req/s  %7.2f Gbit/s  p50 %-9v p90 %-9v p99 %-9v max %-9v errors %d codes %v\n",
		*mode, *conc, float64(reqs.Load())/el, float64(bytes.Load())*8/el/1e9,
		pct(.5).Round(10*time.Microsecond), pct(.9).Round(10*time.Microsecond), pct(.99).Round(10*time.Microsecond),
		pct(1).Round(10*time.Microsecond), errs.Load(), codes)
}

package main

import (
	"context"
	"errors"
	"net"
	"sync"
	"syscall"
	"time"
)

type ProbeResult struct {
	Name  string        `json:"name"`
	OK    bool          `json:"ok"`
	RTT   time.Duration `json:"-"`
	RTTMs float64       `json:"rtt_ms"`
	Err   string        `json:"err,omitempty"`
}

func newResult(name string, rtt time.Duration, err error) ProbeResult {
	r := ProbeResult{Name: name, OK: err == nil, RTT: rtt, RTTMs: float64(rtt) / float64(time.Millisecond)}
	if err != nil {
		r.Err = err.Error()
	}
	return r
}

// Sample is one round of all probes. Time is when the round started.
type Sample struct {
	Time   time.Time     `json:"time"`
	Router ProbeResult   `json:"router"`
	WAN    []ProbeResult `json:"wan"`
	DNS    ProbeResult   `json:"dns"`
}

func (s Sample) all() []ProbeResult {
	out := []ProbeResult{s.Router}
	out = append(out, s.WAN...)
	return append(out, s.DNS)
}

// tcpProbe measures TCP connect time. With refusedOK, an RST (connection
// refused) still proves the host is reachable, which suits the router probe.
func tcpProbe(name, addr string, timeout time.Duration, refusedOK bool) ProbeResult {
	start := time.Now()
	conn, err := net.DialTimeout("tcp", addr, timeout)
	rtt := time.Since(start)
	if err == nil {
		conn.Close()
		return newResult(name, rtt, nil)
	}
	if refusedOK && errors.Is(err, syscall.ECONNREFUSED) {
		return newResult(name, rtt, nil)
	}
	return newResult(name, rtt, err)
}

// dnsProbe succeeds if at least one name resolves.
func dnsProbe(names []string, server string, timeout time.Duration) ProbeResult {
	res := &net.Resolver{PreferGo: true}
	if server != "" {
		res.Dial = func(ctx context.Context, _, _ string) (net.Conn, error) {
			d := net.Dialer{Timeout: timeout}
			return d.DialContext(ctx, "udp", server)
		}
	}
	type out struct {
		rtt time.Duration
		err error
	}
	results := make([]out, len(names))
	var wg sync.WaitGroup
	for i, n := range names {
		wg.Add(1)
		go func(i int, n string) {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), timeout)
			defer cancel()
			start := time.Now()
			// Trailing dot: absolute name, skips search-domain expansion.
			_, err := res.LookupHost(ctx, n+".")
			results[i] = out{time.Since(start), err}
		}(i, n)
	}
	wg.Wait()

	var best time.Duration
	var firstErr error
	ok := false
	for _, r := range results {
		if r.err == nil && (!ok || r.rtt < best) {
			ok, best = true, r.rtt
		}
		if r.err != nil && firstErr == nil {
			firstErr = r.err
		}
	}
	if ok {
		return newResult("dns", best, nil)
	}
	if firstErr == nil {
		firstErr = errors.New("no DNS names configured")
	}
	return newResult("dns", timeout, firstErr)
}

// Collect runs every probe concurrently and returns one Sample.
func Collect(cfg Config, now time.Time) Sample {
	s := Sample{Time: now, WAN: make([]ProbeResult, len(cfg.WANTargets))}
	var wg sync.WaitGroup
	wg.Add(2 + len(cfg.WANTargets))
	go func() {
		defer wg.Done()
		s.Router = tcpProbe("router", cfg.RouterAddr, cfg.ProbeTimeout, true)
	}()
	go func() {
		defer wg.Done()
		s.DNS = dnsProbe(cfg.DNSNames, cfg.DNSServer, cfg.DNSTimeout)
	}()
	for i, t := range cfg.WANTargets {
		go func(i int, t string) {
			defer wg.Done()
			s.WAN[i] = tcpProbe("wan:"+t, t, cfg.ProbeTimeout, false)
		}(i, t)
	}
	wg.Wait()
	return s
}

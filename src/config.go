package main

import (
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"time"
)

// Config is loaded from NETMON_* environment variables.
type Config struct {
	RouterAddr string   // host:port; a refused connection counts as "reachable"
	WANTargets []string // host:port, use IP literals
	DNSNames   []string
	DNSServer  string // host:port, empty = system resolver

	ProbeInterval time.Duration
	ProbeTimeout  time.Duration
	DNSTimeout    time.Duration

	Persist          time.Duration
	RecoverySamples  int
	LatencyThreshold time.Duration
	LatencyWindow    int
	StartupGrace     time.Duration

	NtfyURL           string
	NtfyToken         string
	AlertTopic        string
	HeartbeatTopic    string
	HeartbeatInterval time.Duration
	NotifyStartup     bool

	DataDir   string
	Retention time.Duration
	HTTPAddr  string
}

func loadConfig() (Config, error) {
	var errs []error
	dur := func(key string, def time.Duration) time.Duration {
		v := os.Getenv("NETMON_" + key)
		if v == "" {
			return def
		}
		d, err := time.ParseDuration(v)
		if err != nil {
			errs = append(errs, fmt.Errorf("NETMON_%s: %w", key, err))
			return def
		}
		return d
	}
	num := func(key string, def int) int {
		v := os.Getenv("NETMON_" + key)
		if v == "" {
			return def
		}
		n, err := strconv.Atoi(v)
		if err != nil {
			errs = append(errs, fmt.Errorf("NETMON_%s: %w", key, err))
			return def
		}
		return n
	}
	str := func(key, def string) string {
		if v := os.Getenv("NETMON_" + key); v != "" {
			return v
		}
		return def
	}
	list := func(key, def string) []string {
		var out []string
		for _, p := range strings.Split(str(key, def), ",") {
			if p = strings.TrimSpace(p); p != "" {
				out = append(out, p)
			}
		}
		return out
	}
	flag := func(key string, def bool) bool {
		v := os.Getenv("NETMON_" + key)
		if v == "" {
			return def
		}
		b, err := strconv.ParseBool(v)
		if err != nil {
			errs = append(errs, fmt.Errorf("NETMON_%s: %w", key, err))
			return def
		}
		return b
	}

	c := Config{
		RouterAddr:        withPort(str("ROUTER", ""), "80"),
		DNSNames:          list("DNS_NAMES", "cloudflare.com,google.com"),
		DNSServer:         str("DNS_SERVER", ""),
		ProbeInterval:     dur("PROBE_INTERVAL", time.Second),
		ProbeTimeout:      dur("PROBE_TIMEOUT", time.Second),
		DNSTimeout:        dur("DNS_TIMEOUT", 2*time.Second),
		Persist:           dur("PERSIST", 3*time.Second),
		RecoverySamples:   num("RECOVERY_SAMPLES", 3),
		LatencyThreshold:  dur("LATENCY_THRESHOLD", 300*time.Millisecond),
		LatencyWindow:     num("LATENCY_WINDOW", 10),
		StartupGrace:      dur("STARTUP_GRACE", 120*time.Second),
		NtfyURL:           strings.TrimRight(str("NTFY_URL", ""), "/"),
		NtfyToken:         str("NTFY_TOKEN", ""),
		AlertTopic:        str("ALERT_TOPIC", "network-alerts"),
		HeartbeatTopic:    str("HEARTBEAT_TOPIC", "monitor-heartbeat"),
		HeartbeatInterval: dur("HEARTBEAT_INTERVAL", 60*time.Second),
		NotifyStartup:     flag("NOTIFY_STARTUP", true),
		DataDir:           str("DATA_DIR", "/data"),
		Retention:         time.Duration(num("RETENTION_DAYS", 90)) * 24 * time.Hour,
		HTTPAddr:          str("HTTP_ADDR", ":8099"),
	}
	for _, t := range list("WAN_TARGETS", "1.1.1.1:443,8.8.8.8:443") {
		c.WANTargets = append(c.WANTargets, withPort(t, "443"))
	}
	if c.DNSServer != "" {
		c.DNSServer = withPort(c.DNSServer, "53")
	}

	if os.Getenv("NETMON_ROUTER") == "" {
		errs = append(errs, errors.New("NETMON_ROUTER is required (router IP, optionally :port)"))
	}
	if c.NtfyURL == "" {
		errs = append(errs, errors.New("NETMON_NTFY_URL is required"))
	}
	if len(c.WANTargets) == 0 {
		errs = append(errs, errors.New("NETMON_WAN_TARGETS is empty"))
	}
	if c.ProbeInterval <= 0 || c.ProbeTimeout <= 0 || c.DNSTimeout <= 0 {
		errs = append(errs, errors.New("probe interval and timeouts must be > 0"))
	}
	if c.RecoverySamples < 1 {
		errs = append(errs, errors.New("NETMON_RECOVERY_SAMPLES must be >= 1"))
	}
	return c, errors.Join(errs...)
}

func withPort(addr, port string) string {
	if addr == "" {
		return ""
	}
	if _, _, err := net.SplitHostPort(addr); err == nil {
		return addr
	}
	return net.JoinHostPort(addr, port)
}

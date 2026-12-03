package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"time"
)

type Message struct {
	Topic    string
	Title    string // ASCII only: it travels in an HTTP header
	Body     string
	Priority string // ntfy: min, low, default, high, max
	Tags     string
	Retry    bool // retry with backoff; heartbeats are not retried
}

// Notifier publishes to ntfy from a single queue so alerts keep their order
// and the probe loop never blocks on the network.
type Notifier struct {
	base, token string
	client      *http.Client
	queue       chan Message
}

func NewNotifier(cfg Config) *Notifier {
	return &Notifier{
		base:   cfg.NtfyURL,
		token:  cfg.NtfyToken,
		client: &http.Client{Timeout: 5 * time.Second},
		queue:  make(chan Message, 64),
	}
}

func (n *Notifier) Send(m Message) {
	select {
	case n.queue <- m:
	default:
		slog.Warn("notify queue full, dropping message", "title", m.Title)
	}
}

func (n *Notifier) Run(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case m := <-n.queue:
			n.deliver(ctx, m)
		}
	}
}

func (n *Notifier) deliver(ctx context.Context, m Message) {
	attempts := 1
	if m.Retry {
		attempts = 6
	}
	backoff := time.Second
	for i := 1; i <= attempts; i++ {
		err := n.post(ctx, m)
		if err == nil {
			return
		}
		slog.Warn("ntfy publish failed", "topic", m.Topic, "attempt", i, "err", err)
		if i == attempts {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		if backoff < 30*time.Second {
			backoff *= 2
		}
	}
}

func (n *Notifier) post(ctx context.Context, m Message) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, n.base+"/"+m.Topic, strings.NewReader(m.Body))
	if err != nil {
		return err
	}
	if m.Title != "" {
		req.Header.Set("Title", m.Title)
	}
	if m.Priority != "" {
		req.Header.Set("Priority", m.Priority)
	}
	if m.Tags != "" {
		req.Header.Set("Tags", m.Tags)
	}
	if n.token != "" {
		req.Header.Set("Authorization", "Bearer "+n.token)
	}
	resp, err := n.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, resp.Body)
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("ntfy returned %s", resp.Status)
	}
	return nil
}

const timeFmt = "02 Jan 15:04:05"

func fmtDur(d time.Duration) string { return d.Round(time.Second).String() }

func failing(inc Incident) string {
	var names []string
	for n := range inc.FailCounts {
		names = append(names, n)
	}
	sort.Strings(names)
	parts := make([]string, 0, len(names))
	for _, n := range names {
		if e := inc.LastErrors[n]; e != "" {
			parts = append(parts, fmt.Sprintf("%s (%s)", n, e))
		} else {
			parts = append(parts, n)
		}
	}
	return strings.Join(parts, "; ")
}

func titleFor(inc Incident) string {
	switch inc.Kind {
	case KindWANDown:
		if !inc.RouterReachable {
			return "LAN down: router unreachable"
		}
		return "Internet down"
	case KindDNS:
		return "DNS failure"
	case KindLatency:
		return "High latency"
	}
	return "Network problem"
}

func router(inc Incident) string {
	if inc.RouterReachable {
		return "reachable"
	}
	return "UNREACHABLE"
}

// messageFor renders an event as an ntfy message.
func messageFor(topic string, ev Event, now time.Time) Message {
	inc := ev.Incident
	switch ev.Type {
	case EventDown:
		return Message{
			Topic:    topic,
			Title:    titleFor(inc),
			Priority: "high",
			Tags:     "rotating_light",
			Retry:    true,
			Body: fmt.Sprintf("Since %s (%s ago)\nRouter: %s\nFailing: %s",
				inc.Start.Format(timeFmt), fmtDur(now.Sub(inc.Start)), router(inc), failing(inc)),
		}
	case EventEscalated:
		return Message{
			Topic:    topic,
			Title:    "Worse: " + titleFor(inc),
			Priority: "high",
			Tags:     "warning",
			Retry:    true,
			Body: fmt.Sprintf("Started %s, now %s\nRouter: %s\nFailing: %s",
				inc.Start.Format(timeFmt), inc.Kind, router(inc), failing(inc)),
		}
	default: // EventRecovered
		kinds := make([]string, len(inc.Kinds))
		for i, k := range inc.Kinds {
			kinds[i] = string(k)
		}
		end := now
		if inc.End != nil {
			end = *inc.End
		}
		body := fmt.Sprintf("Outage %s to %s (%s)\nType: %s\nRouter unreachable in %d of %d samples",
			inc.Start.Format(timeFmt), end.Format(timeFmt), fmtDur(time.Duration(inc.DurationSec*float64(time.Second))),
			strings.Join(kinds, " > "), inc.RouterDownSamples, inc.TotalSamples)
		if inc.MaxRTTMs > 0 {
			body += fmt.Sprintf("\nPeak latency: %.0f ms", inc.MaxRTTMs)
		}
		body += "\nFailed probes: " + failing(inc)
		return Message{Topic: topic, Title: "Back online", Priority: "default", Tags: "white_check_mark", Retry: true, Body: body}
	}
}

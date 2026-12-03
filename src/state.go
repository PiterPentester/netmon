package main

import (
	"fmt"
	"sync"
	"time"
)

type Kind string

const (
	KindNone    Kind = ""
	KindLatency Kind = "latency"
	KindDNS     Kind = "dns"
	KindWANDown Kind = "wan_down"
)

func (k Kind) severity() int {
	switch k {
	case KindLatency:
		return 1
	case KindDNS:
		return 2
	case KindWANDown:
		return 3
	}
	return 0
}

type EventType string

const (
	EventDown      EventType = "down"      // incident persisted past the threshold
	EventEscalated EventType = "escalated" // alerted incident got worse
	EventRecovered EventType = "recovered" // alerted incident ended
	EventBlip      EventType = "blip"      // incident ended before alerting
)

type Event struct {
	Type     EventType
	Incident Incident
}

type Incident struct {
	ID                string            `json:"id"`
	Kind              Kind              `json:"kind"`  // worst kind seen
	Kinds             []Kind            `json:"kinds"` // all kinds, in order of appearance
	Start             time.Time         `json:"start"`
	End               *time.Time        `json:"end,omitempty"`
	DurationSec       float64           `json:"duration_s"`
	Alerted           bool              `json:"alerted"`
	TotalSamples      int               `json:"total_samples"`
	FaultSamples      int               `json:"fault_samples"`
	RouterDownSamples int               `json:"router_down_samples"`
	RouterReachable   bool              `json:"router_reachable"` // as of the latest faulty sample
	MaxRTTMs          float64           `json:"max_rtt_ms"`
	FailCounts        map[string]int    `json:"fail_counts"`
	LastErrors        map[string]string `json:"last_errors"`
}

func (i *Incident) observe(s Sample, k Kind, meanRTT time.Duration) {
	i.TotalSamples++
	i.FaultSamples++
	if k.severity() > i.Kind.severity() {
		i.Kind = k
	}
	seen := false
	for _, x := range i.Kinds {
		if x == k {
			seen = true
		}
	}
	if !seen {
		i.Kinds = append(i.Kinds, k)
	}
	i.RouterReachable = s.Router.OK
	if !s.Router.OK {
		i.RouterDownSamples++
	}
	if ms := float64(meanRTT) / float64(time.Millisecond); ms > i.MaxRTTMs {
		i.MaxRTTMs = ms
	}
	for _, p := range s.all() {
		if !p.OK {
			i.FailCounts[p.Name]++
			i.LastErrors[p.Name] = p.Err
		}
	}
}

func (i Incident) snapshot() Incident {
	c := i
	c.Kinds = append([]Kind(nil), i.Kinds...)
	c.FailCounts = make(map[string]int, len(i.FailCounts))
	for k, v := range i.FailCounts {
		c.FailCounts[k] = v
	}
	c.LastErrors = make(map[string]string, len(i.LastErrors))
	for k, v := range i.LastErrors {
		c.LastErrors[k] = v
	}
	if i.End != nil {
		e := *i.End
		c.End = &e
	}
	return c
}

type MachineConfig struct {
	Persist          time.Duration // how long a fault must last before alerting
	RecoverySamples  int           // consecutive good samples needed to close an incident
	LatencyThreshold time.Duration // 0 disables latency detection
	LatencyWindow    int           // samples in the rolling mean
}

// Machine turns a stream of samples into incident events.
//
// An incident opens on the first faulty sample. It alerts once it has been
// open for Persist and the latest sample is still faulty. It closes after
// RecoverySamples consecutive good samples; brief flaps stay one incident.
type Machine struct {
	mu           sync.Mutex
	cfg          MachineConfig
	rtts         []time.Duration
	cur          *Incident
	alertedKind  Kind
	okStreak     int
	okStreakFrom time.Time
	seq          int
}

func NewMachine(cfg MachineConfig) *Machine { return &Machine{cfg: cfg} }

func okWAN(s Sample) []ProbeResult {
	var up []ProbeResult
	for _, p := range s.WAN {
		if p.OK {
			up = append(up, p)
		}
	}
	return up
}

// classify returns the fault kind for a sample and the mean WAN RTT.
func (m *Machine) classify(s Sample) (Kind, time.Duration) {
	up := okWAN(s)
	if len(up) == 0 {
		m.rtts = m.rtts[:0] // latency is judged on consecutive reachable samples only
		return KindWANDown, 0
	}
	var sum time.Duration
	for _, p := range up {
		sum += p.RTT
	}
	mean := sum / time.Duration(len(up))
	if m.cfg.LatencyWindow > 0 {
		m.rtts = append(m.rtts, mean)
		if len(m.rtts) > m.cfg.LatencyWindow {
			m.rtts = m.rtts[1:]
		}
	}
	if !s.DNS.OK {
		return KindDNS, mean
	}
	if m.latencyHigh() {
		return KindLatency, mean
	}
	return KindNone, mean
}

func (m *Machine) latencyHigh() bool {
	if m.cfg.LatencyThreshold <= 0 || m.cfg.LatencyWindow <= 0 || len(m.rtts) < m.cfg.LatencyWindow {
		return false
	}
	var sum time.Duration
	for _, d := range m.rtts {
		sum += d
	}
	return sum/time.Duration(len(m.rtts)) > m.cfg.LatencyThreshold
}

func (m *Machine) Feed(s Sample) []Event {
	m.mu.Lock()
	defer m.mu.Unlock()

	kind, mean := m.classify(s)

	if kind != KindNone {
		m.okStreak = 0
		if m.cur == nil {
			m.seq++
			m.cur = &Incident{
				ID:         fmt.Sprintf("%s-%d", s.Time.UTC().Format("20060102T150405Z"), m.seq),
				Start:      s.Time,
				FailCounts: map[string]int{},
				LastErrors: map[string]string{},
			}
		}
		m.cur.observe(s, kind, mean)

		switch {
		case !m.cur.Alerted && s.Time.Sub(m.cur.Start) >= m.cfg.Persist:
			m.cur.Alerted = true
			m.alertedKind = m.cur.Kind
			return []Event{{EventDown, m.cur.snapshot()}}
		case m.cur.Alerted && m.cur.Kind.severity() > m.alertedKind.severity():
			m.alertedKind = m.cur.Kind
			return []Event{{EventEscalated, m.cur.snapshot()}}
		}
		return nil
	}

	if m.cur == nil {
		return nil
	}
	m.cur.TotalSamples++
	if m.okStreak == 0 {
		m.okStreakFrom = s.Time
	}
	m.okStreak++
	if m.okStreak < m.cfg.RecoverySamples {
		return nil
	}

	end := m.okStreakFrom
	m.cur.End = &end
	m.cur.DurationSec = end.Sub(m.cur.Start).Seconds()
	typ := EventBlip
	if m.cur.Alerted {
		typ = EventRecovered
	}
	ev := Event{typ, m.cur.snapshot()}
	m.cur, m.okStreak, m.alertedKind = nil, 0, KindNone
	return []Event{ev}
}

// Status returns "ok", "suspect" (fault not yet alerted) or "down".
func (m *Machine) Status() (string, *Incident) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.cur == nil {
		return "ok", nil
	}
	c := m.cur.snapshot()
	if m.cur.Alerted {
		return "down", &c
	}
	return "suspect", &c
}

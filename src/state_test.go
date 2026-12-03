package main

import (
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)

func testMachine() *Machine {
	return NewMachine(MachineConfig{
		Persist:          3 * time.Second,
		RecoverySamples:  3,
		LatencyThreshold: 100 * time.Millisecond,
		LatencyWindow:    3,
	})
}

// sample builds a Sample `sec` seconds after t0.
func sample(sec int, wanOK, dnsOK, routerOK bool, rtt time.Duration) Sample {
	pr := func(name string, ok bool) ProbeResult {
		var err error
		if !ok {
			err = errTest
		}
		return newResult(name, rtt, err)
	}
	return Sample{
		Time:   t0.Add(time.Duration(sec) * time.Second),
		Router: pr("router", routerOK),
		WAN:    []ProbeResult{pr("wan:a", wanOK), pr("wan:b", wanOK)},
		DNS:    pr("dns", dnsOK),
	}
}

type testErr struct{}

func (testErr) Error() string { return "test failure" }

var errTest = testErr{}

func good(sec int) Sample { return sample(sec, true, true, true, 10*time.Millisecond) }
func wanDown(sec int) Sample {
	return sample(sec, false, false, true, 0)
}

func feed(m *Machine, ss ...Sample) []Event {
	var out []Event
	for _, s := range ss {
		out = append(out, m.Feed(s)...)
	}
	return out
}

func types(evs []Event) []EventType {
	var out []EventType
	for _, e := range evs {
		out = append(out, e.Type)
	}
	return out
}

func expect(t *testing.T, got []Event, want ...EventType) {
	t.Helper()
	g := types(got)
	if len(g) != len(want) {
		t.Fatalf("events = %v, want %v", g, want)
	}
	for i := range g {
		if g[i] != want[i] {
			t.Fatalf("events = %v, want %v", g, want)
		}
	}
}

func TestShortBlipDoesNotAlert(t *testing.T) {
	m := testMachine()
	evs := feed(m, good(0), wanDown(1), wanDown(2), good(3), good(4), good(5))
	expect(t, evs, EventBlip)
	if evs[0].Incident.Alerted {
		t.Fatal("blip must not be marked alerted")
	}
}

func TestDownAfterPersistThenRecovered(t *testing.T) {
	m := testMachine()
	evs := feed(m, wanDown(0), wanDown(1), wanDown(2))
	expect(t, evs) // 2s of failure: still suspect
	if st, _ := m.Status(); st != "suspect" {
		t.Fatalf("status = %s, want suspect", st)
	}

	evs = feed(m, wanDown(3))
	expect(t, evs, EventDown)
	if evs[0].Incident.Kind != KindWANDown || !evs[0].Incident.RouterReachable {
		t.Fatalf("unexpected incident: %+v", evs[0].Incident)
	}

	evs = feed(m, wanDown(4), wanDown(5), good(6), good(7), good(8))
	expect(t, evs, EventRecovered)
	inc := evs[0].Incident
	if inc.End == nil || !inc.End.Equal(t0.Add(6*time.Second)) {
		t.Fatalf("end = %v, want t0+6s", inc.End)
	}
	if inc.DurationSec != 6 {
		t.Fatalf("duration = %v, want 6", inc.DurationSec)
	}
	if st, _ := m.Status(); st != "ok" {
		t.Fatalf("status = %s, want ok", st)
	}
}

func TestRecoveryNeedsConsecutiveGoodSamples(t *testing.T) {
	m := testMachine()
	feed(m, wanDown(0), wanDown(1), wanDown(2), wanDown(3))
	evs := feed(m, good(4), good(5), wanDown(6), good(7), good(8))
	expect(t, evs) // streak was broken at t=6, still one open incident
	evs = feed(m, good(9))
	expect(t, evs, EventRecovered)
}

func TestRouterDownMarksLANScope(t *testing.T) {
	m := testMachine()
	var evs []Event
	for i := 0; i <= 3; i++ {
		evs = append(evs, m.Feed(sample(i, false, false, false, 0))...)
	}
	expect(t, evs, EventDown)
	if evs[0].Incident.RouterReachable {
		t.Fatal("router should be marked unreachable")
	}
}

func TestDNSFailure(t *testing.T) {
	m := testMachine()
	dns := func(sec int) Sample { return sample(sec, true, false, true, 10*time.Millisecond) }
	evs := feed(m, dns(0), dns(1), dns(2), dns(3))
	expect(t, evs, EventDown)
	if evs[0].Incident.Kind != KindDNS {
		t.Fatalf("kind = %s, want dns", evs[0].Incident.Kind)
	}
}

func TestHighLatency(t *testing.T) {
	m := testMachine()
	slow := func(sec int) Sample { return sample(sec, true, true, true, 400*time.Millisecond) }
	// Window of 3 fills at t=2; fault starts at t=2; alert at t=5.
	evs := feed(m, slow(0), slow(1), slow(2), slow(3), slow(4))
	expect(t, evs)
	evs = feed(m, slow(5))
	expect(t, evs, EventDown)
	if evs[0].Incident.Kind != KindLatency {
		t.Fatalf("kind = %s, want latency", evs[0].Incident.Kind)
	}
}

func TestEscalation(t *testing.T) {
	m := testMachine()
	dns := func(sec int) Sample { return sample(sec, true, false, true, 10*time.Millisecond) }
	evs := feed(m, dns(0), dns(1), dns(2), dns(3))
	expect(t, evs, EventDown)
	evs = feed(m, wanDown(4))
	expect(t, evs, EventEscalated)
	if evs[0].Incident.Kind != KindWANDown || len(evs[0].Incident.Kinds) != 2 {
		t.Fatalf("unexpected incident: %+v", evs[0].Incident)
	}
	// No repeat alert while the same severity continues.
	expect(t, feed(m, wanDown(5), wanDown(6)))
}

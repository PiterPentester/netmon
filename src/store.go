package main

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"
)

type Record struct {
	Time     time.Time `json:"time"`
	Event    EventType `json:"event"`
	Incident Incident  `json:"incident"`
}

// Store is an append-only JSON Lines file of incident events.
type Store struct {
	mu        sync.Mutex
	path      string
	retention time.Duration
}

func NewStore(dir string, retention time.Duration) (*Store, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	return &Store{path: filepath.Join(dir, "incidents.jsonl"), retention: retention}, nil
}

func (s *Store) Append(ev Event, now time.Time) error {
	b, err := json.Marshal(Record{Time: now, Event: ev.Type, Incident: ev.Incident})
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := os.OpenFile(s.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err := f.Write(append(b, '\n')); err != nil {
		return err
	}
	return f.Sync() // the Pi gets powered off at night
}

// readAll returns every readable record; a torn last line is ignored.
func (s *Store) readAll() ([]Record, error) {
	f, err := os.Open(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []Record
	dec := json.NewDecoder(f)
	for {
		var r Record
		if err := dec.Decode(&r); err != nil {
			if err == io.EOF {
				return out, nil
			}
			return out, nil
		}
		out = append(out, r)
	}
}

// Recent returns up to limit finished incidents (recovered and blip), newest
// first. If typ is non-empty only that event type is returned.
func (s *Store) Recent(limit int, typ string) ([]Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	all, err := s.readAll()
	if err != nil {
		return nil, err
	}
	var out []Record
	for i := len(all) - 1; i >= 0 && len(out) < limit; i-- {
		e := all[i].Event
		if e != EventRecovered && e != EventBlip {
			continue
		}
		if typ != "" && string(e) != typ {
			continue
		}
		out = append(out, all[i])
	}
	return out, nil
}

// Prune drops records older than the retention period.
func (s *Store) Prune(now time.Time) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	all, err := s.readAll()
	if err != nil || len(all) == 0 {
		return 0, err
	}
	cutoff := now.Add(-s.retention)
	kept := all[:0:0]
	for _, r := range all {
		if !r.Time.Before(cutoff) {
			kept = append(kept, r)
		}
	}
	removed := len(all) - len(kept)
	if removed == 0 {
		return 0, nil
	}
	tmp := s.path + ".tmp"
	f, err := os.Create(tmp)
	if err != nil {
		return 0, err
	}
	enc := json.NewEncoder(f)
	for _, r := range kept {
		if err := enc.Encode(r); err != nil {
			f.Close()
			return 0, err
		}
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return 0, err
	}
	if err := f.Close(); err != nil {
		return 0, err
	}
	return removed, os.Rename(tmp, s.path)
}

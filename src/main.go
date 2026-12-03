package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"sync"
	"syscall"
	"time"
	_ "time/tzdata" // so TZ works in the minimal image
)

type App struct {
	cfg      Config
	machine  *Machine
	store    *Store
	notifier *Notifier
	started  time.Time

	mu       sync.Mutex
	last     Sample
	lastTick time.Time
}

func main() {
	cfg, err := loadConfig()
	if err != nil {
		fmt.Fprintln(os.Stderr, "config error:", err)
		os.Exit(2)
	}
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stdout, nil)))

	store, err := NewStore(cfg.DataDir, cfg.Retention)
	if err != nil {
		slog.Error("cannot open data dir", "err", err)
		os.Exit(1)
	}
	app := &App{
		cfg: cfg,
		machine: NewMachine(MachineConfig{
			Persist:          cfg.Persist,
			RecoverySamples:  cfg.RecoverySamples,
			LatencyThreshold: cfg.LatencyThreshold,
			LatencyWindow:    cfg.LatencyWindow,
		}),
		store:    store,
		notifier: NewNotifier(cfg),
		started:  time.Now(),
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	go app.notifier.Run(ctx)
	go app.heartbeatLoop(ctx)
	go app.pruneLoop(ctx)

	srv := &http.Server{Addr: cfg.HTTPAddr, Handler: app.routes()}
	go func() {
		if err := srv.ListenAndServe(); err != http.ErrServerClosed {
			slog.Error("http server", "err", err)
			stop()
		}
	}()

	slog.Info("netmon started", "router", cfg.RouterAddr, "targets", cfg.WANTargets,
		"persist", cfg.Persist, "grace", cfg.StartupGrace, "ntfy", cfg.NtfyURL)
	app.probeLoop(ctx)

	shutCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	srv.Shutdown(shutCtx)
}

func (a *App) inGrace() bool { return time.Since(a.started) < a.cfg.StartupGrace }

func (a *App) probeLoop(ctx context.Context) {
	for ctx.Err() == nil {
		start := time.Now()
		s := Collect(a.cfg, start)

		a.mu.Lock()
		a.last, a.lastTick = s, time.Now()
		a.mu.Unlock()

		// After a power-up the router and ISP link take a while to come
		// back; don't raise a false outage during that window.
		if !a.inGrace() {
			for _, ev := range a.machine.Feed(s) {
				a.handle(ev)
			}
		}

		select {
		case <-ctx.Done():
			return
		case <-time.After(a.cfg.ProbeInterval - time.Since(start)):
		}
	}
}

func (a *App) handle(ev Event) {
	now := time.Now()
	inc := ev.Incident
	slog.Info("incident event", "event", ev.Type, "id", inc.ID, "kind", inc.Kind,
		"start", inc.Start, "duration_s", inc.DurationSec, "router_reachable", inc.RouterReachable)
	if err := a.store.Append(ev, now); err != nil {
		slog.Error("cannot write incident log", "err", err)
	}
	if ev.Type == EventBlip {
		return // logged only
	}
	a.notifier.Send(messageFor(a.cfg.AlertTopic, ev, now))
}

func (a *App) state() string {
	if a.inGrace() {
		return "startup-grace"
	}
	st, _ := a.machine.Status()
	return st
}

func (a *App) heartbeatLoop(ctx context.Context) {
	if a.cfg.NotifyStartup {
		a.notifier.Send(Message{
			Topic:    a.cfg.AlertTopic,
			Title:    "Monitor started",
			Body:     fmt.Sprintf("netmon is running. Alerts are held for the first %s while the network settles.", a.cfg.StartupGrace),
			Priority: "low",
			Tags:     "satellite",
			Retry:    true,
		})
	}
	beat := func() {
		a.notifier.Send(Message{
			Topic:    a.cfg.HeartbeatTopic,
			Title:    "heartbeat",
			Body:     "state=" + a.state(),
			Priority: "min",
		})
	}
	beat()
	t := time.NewTicker(a.cfg.HeartbeatInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			beat()
		}
	}
}

func (a *App) pruneLoop(ctx context.Context) {
	run := func() {
		if n, err := a.store.Prune(time.Now()); err != nil {
			slog.Error("prune failed", "err", err)
		} else if n > 0 {
			slog.Info("pruned old incident records", "removed", n)
		}
	}
	run()
	t := time.NewTicker(24 * time.Hour)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			run()
		}
	}
}

func (a *App) routes() http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		age := time.Since(a.lastTick)
		a.mu.Unlock()
		if age > 30*time.Second {
			http.Error(w, "probe loop stalled", http.StatusServiceUnavailable)
			return
		}
		fmt.Fprintln(w, "ok")
	})

	mux.HandleFunc("/status", func(w http.ResponseWriter, r *http.Request) {
		_, inc := a.machine.Status()
		a.mu.Lock()
		last := a.last
		a.mu.Unlock()
		writeJSON(w, map[string]any{
			"state":       a.state(),
			"uptime_s":    time.Since(a.started).Seconds(),
			"last_sample": last,
			"incident":    inc,
		})
	})

	// /incidents?limit=50&type=recovered   (type: recovered | blip)
	mux.HandleFunc("/incidents", func(w http.ResponseWriter, r *http.Request) {
		limit := 50
		if v, err := strconv.Atoi(r.URL.Query().Get("limit")); err == nil && v > 0 {
			limit = v
		}
		recs, err := a.store.Recent(limit, r.URL.Query().Get("type"))
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if recs == nil {
			recs = []Record{}
		}
		writeJSON(w, recs)
	})
	return mux
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	enc.Encode(v)
}

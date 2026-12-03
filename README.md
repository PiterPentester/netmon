# netmon

Probes the router, Cloudflare and Google every second, and pushes alerts to a
self-hosted ntfy server on the LAN. Alerts remain available when the internet
is down. The service uses only the Go standard library.

## Configuration

Required:

| Variable | Description |
| --- | --- |
| `NETMON_ROUTER` | Router IP or `host:port` (default probe port: 80) |
| `NETMON_NTFY_URL` | ntfy base URL |

Useful optional settings:

| Variable | Default |
| --- | --- |
| `NETMON_WAN_TARGETS` | `1.1.1.1:443,8.8.8.8:443` |
| `NETMON_DNS_NAMES` | `cloudflare.com,google.com` |
| `NETMON_DNS_SERVER` | system resolver |
| `NETMON_PERSIST` | `3s` |
| `NETMON_LATENCY_THRESHOLD` | `300ms` |
| `NETMON_LATENCY_WINDOW` | `10` |
| `NETMON_STARTUP_GRACE` | `120s` |
| `NETMON_RECOVERY_SAMPLES` | `3` |
| `NETMON_HEARTBEAT_INTERVAL` | `60s` |
| `NETMON_DATA_DIR` | `/data` |
| `NETMON_HTTP_ADDR` | `:8099` |

Run locally with `NETMON_ROUTER=<router-ip> NETMON_NTFY_URL=<ntfy-url> make run`.
Copy `.env` and adjust it for `make docker-run`.

## Build and deploy (k3s on the Orange Pi 5)

    # on any machine with Docker buildx
    docker buildx build --platform linux/arm64 -t netmon:0.1 --load .
    docker save netmon:0.1 | ssh pi 'sudo k3s ctr images import -'

    # edit the three EDIT lines in k8s.yaml, then
    kubectl apply -f k8s.yaml
    kubectl -n netmon logs deploy/netmon -f

Run the test suite and static analysis:

    make check

Other targets include `make test`, `make lint`, `make docker-build`,
`make docker-run`, and `make docker-scan`.

## Phone

ntfy app > Settings > Add default server (or "Use another server") >
`http://<pi-ip>:8081`, then subscribe to `network-alerts`. Subscribe to
`monitor-heartbeat` too if you want to see the heartbeats. Exempt the app from
battery optimisation.

## Endpoints (port 8099 on the Pi)

- `/status`: current state, last probe round, open incident
- `/incidents?limit=50&type=recovered|blip`: finished incidents, newest first
- `/healthz`: liveness

Incident log: `/data/incidents.jsonl` (all incidents, including sub-3 s blips).

## Behaviour notes

- Alert after a fault has lasted `NETMON_PERSIST` (3 s). Faults: both WAN
  targets failing, DNS failing while WAN is up, or mean RTT above 300 ms over
  10 s.
- An incident closes after 3 consecutive good samples, so flapping stays one
  incident. Incidents that end before alerting are logged as `blip`, silently.
- The router is probed by TCP connect to `<router>:80`; a refused connection
  counts as reachable. If your router silently drops closed ports, set
  `NETMON_ROUTER=ip:port` to a port it actually listens on (53, 80, 443).
- No alerts for the first 120 s after start (`NETMON_STARTUP_GRACE`), since
  the router and ISP link are still coming up after your nightly power-on.
- Heartbeat every 60 s to `monitor-heartbeat` (priority min). The phone-side
  watchdog (alert if it stops while on home Wi-Fi, outside quiet hours) is the
  next piece.

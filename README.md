# auto-heal-sre-platform

A small Kubernetes auto-remediation loop: a demo HTTP app injects failures,
Prometheus/Alertmanager and a from-scratch ML anomaly detector both watch its
error rate, and a Go "healer" service reacts by forcing a deployment rollout.
Built to demonstrate the SRE building blocks - monitoring, alerting, RBAC-scoped
automation, and an ML-based detection path - wired into one working loop, not
just described in isolation.

**Every path below has been run live against a `kind` cluster, twice, with the
loop verified end-to-end both times.** See [`docs/demo-notes.md`](docs/demo-notes.md)
for the full trial log, including the bugs that first run surfaced and how
they were fixed.

![architecture](docs/architecture.png)

## See it running

A real terminal recording (not staged) of one full cycle - failure injected,
error rate spikes, `total_remediations` climbing *twice* on two different
timers because both detection paths fire independently (the ML detector on
its own 30s poll, then Alertmanager once `HighErrorRate`'s 2-minute `for:`
duration elapses), then reset back to normal:

![auto-heal loop firing, recorded live against a real kind cluster](docs/demo-remediation-loop.gif)

## What's actually in here

| Component | Path | What it does |
|---|---|---|
| Demo app | `demo-apps/go-http` | Serves `/`, returns 5xx at a configurable rate via `/fail?rate=N`. Emits its own `http_requests_total`/`http_request_duration_seconds` metrics. `/healthz` is a separate, never-injected endpoint for probes. |
| ML detector | `services/detector-py` | Polls Prometheus every 30s, fits an `IsolationForest` over the last 15 minutes of error-rate, and POSTs directly to the healer if the latest point is anomalous. Runs independently of Alertmanager. |
| Healer | `services/healer-go` | Receives webhooks (from either Alertmanager or the ML detector), applies a 60s cooldown/dedup per target so the two paths can't double-trigger, then forces a deployment rollout via the Kubernetes API (RBAC-scoped `ServiceAccount`). Exposes its own `/metrics`. |
| Monitoring | `deploy/monitoring`, `deploy/values` | `kube-prometheus-stack` (Prometheus, Alertmanager, Grafana) plus `PrometheusRule`s and `ServiceMonitor`s for both the app and the healer. |
| Chaos | `deploy/chaos` | A Chaos Mesh `PodChaos` manifest that kills a `go-http` pod every 5 minutes. (The `make demo-failure` path below uses the app's own `/fail` endpoint instead, which doesn't require installing Chaos Mesh.) |

## How the loop works

There are **two independent detection paths**, both converging on the same
healer webhook:

1. **Alerting path** - Prometheus evaluates three rules against `go-http`'s
   error rate: `GoHttpHighErrorRate` (any 5xx, fires in 10s - fast trip wire),
   `HighErrorRate` (>5% over 5m, `severity: page`), and `SLOErrorBudgetBurn`
   (>2% sustained over 1h, `severity: warning` - a slow-burn SLO signal, informational
   only, does not page). Alertmanager routes only the two page/critical alerts
   to the healer; everything else (including unrelated cluster alerts) goes to
   a `null` receiver.
2. **ML path** - `detector-py` queries Prometheus directly for the same
   error-rate signal, runs it through an `IsolationForest`, and POSTs straight
   to the healer's `/webhook` if the model flags the latest point as an
   anomaly. It never goes through Alertmanager.

Both paths hit the same `POST /webhook` on the healer. The healer tags each
request with its source (`alertmanager` or `ml-detector`), ignores anything
that isn't a `firing` notification (a `resolved` delivery is a no-op), and
enforces one 60-second cooldown per target (`namespace/deployment`) so a
near-simultaneous firing from both paths only triggers one remediation.

**Remediation is one of two strategies**, chosen per incident:

- **Rollback** - if the target Deployment had a rollout within the last 10
  minutes (`RECENT_DEPLOY_WINDOW_MINUTES`), the healer assumes that rollout
  caused the alert and reverts to the previous ReplicaSet's pod template -
  the same effect as `kubectl rollout undo`, implemented directly via
  client-go since the distroless image ships no kubectl binary or shell.
  Recency is read from the Deployment's own `Progressing` condition
  (`LastUpdateTime`), not the ReplicaSet's `CreationTimestamp` - Kubernetes
  reuses an existing ReplicaSet object whenever a rollout's pod template
  matches one it has seen before (reverting to a previous config, whether by
  a human or by this healer, does exactly that), so `CreationTimestamp` can
  be stale for a rollout that just happened.
- **Replica toggle** - otherwise, falls back to bumping replicas by one and
  back down, forcing a fresh scheduling without claiming to know a cause.

This is a **correlation heuristic, not root-cause analysis**: "the current
revision is young" doesn't prove it caused the alert - it could be an
unrelated dependency outage that happens to coincide with a recent deploy.
That's why it's capped: **`MAX_ROLLBACKS_PER_HOUR`** (default 1) limits how
many auto-rollbacks a single target gets per hour. If a rollback didn't fix
it, guessing again is more likely to make things worse than better - the
healer stops and leaves the alert firing for a human instead of repeating
itself. `healer_rollback_capped_total` tracks how often this held.

## Quickstart

Requires `kind`, `kubectl`, `helm`, and Docker (or another kind-compatible
container runtime).

```sh
make demo-up      # cluster -> monitoring stack -> app -> healer -> rules -> detector
make demo-failure  # injects failures + generates load - exercises replica_toggle
kubectl logs -f deployment/healer   # watch it fire
```

For the rollback path specifically (`make demo-failure` never creates a new
revision, so it can only ever exercise `replica_toggle`):

```sh
make demo-bad-deploy        # simulates a bad deploy, waits for rollout, generates load
kubectl logs -f deployment/healer   # watch it correlate and roll back
make demo-bad-deploy-reset  # manually revert if the hourly cap already held
```

`make demo-up` builds nothing for you - it applies the manifests in
`deploy/`, which reference `ghcr.io/vaibhavoza1997/auto-heal-sre-platform/*:latest`.
For a fully local run without pushing to a registry, build the three images
locally with the matching tags and `kind load docker-image` them in before
`make demo-up`; see `docs/demo-notes.md` for the exact commands used in
testing.

Individual targets: `kind-up`, `monitoring`, `app`, `webhook-secret`
(generates the shared token Alertmanager and the ML detector authenticate
to the healer with, see `docs/portfolio-roadmap.md`), `healer`, `detector`,
`rules`, `dashboard`, `chaos` (installs the Chaos Mesh `PodChaos`, requires
Chaos Mesh itself to already be installed), `down` (tears down the kind
cluster).

## Grafana dashboard

`make dashboard` (included in `make demo-up`) provisions a real Grafana
dashboard from `deploy/monitoring/grafana-dashboard-go-http.json` - not a
custom UI, the same tool a production SRE team would actually use. It's
picked up automatically: `kube-prometheus-stack`'s Grafana sidecar watches
for any ConfigMap labeled `grafana_dashboard=1` cluster-wide and reloads
within seconds, no restart needed.

Panels: current error rate and replica count (stat tiles), error rate over
time against both the `HighErrorRate` (5%) and `SLOErrorBudgetBurn` (2%)
thresholds, request rate by status code, replica count over time (shows the
healer's toggle during a remediation), remediation/cooldown-skip events by
source, and a table of currently-active go-http alerts.

```sh
kubectl -n monitoring port-forward svc/monitoring-grafana 3000:80
# user: admin, password:
kubectl -n monitoring get secret monitoring-grafana -o jsonpath="{.data.admin-password}" | base64 -d
# then open http://localhost:3000/d/auto-heal-go-http
```

Every panel query was verified live against Prometheus during testing (see
`docs/demo-notes.md`), including catching and fixing a real bug: the error-rate
queries returned `NaN` instead of `0` when there was no traffic (`0/0`), since
Grafana's PromQL `or vector(0)` fallback only triggers on an *empty* result,
not a `NaN` value - fixed with `clamp_min(...)` on the denominator, the same
pattern `detector-py` already used for the same division.

## Known limitations (stated honestly, not hidden)

- The healer reads `TARGET_NAMESPACE`/`TARGET_DEPLOYMENT` from its own env,
  not from the alert payload - it cannot yet target different deployments
  based on which alert fired, or manage more than one target.
- The rollback strategy is a **correlation heuristic** ("a rollout happened
  recently") capped by `MAX_ROLLBACKS_PER_HOUR`, not root-cause analysis. It
  can still roll back a deploy that wasn't actually the cause; the cap
  bounds the damage from a wrong guess to one bad rollback per target per
  hour, it doesn't prevent the first one.
- Cooldown state, the rollback-attempt cap, and the resulting behavior are
  all in-process memory on a single healer replica. They reset on healer
  restart and don't coordinate across multiple replicas (the deployment
  runs with `replicas: 1`).
- `kubectl port-forward svc/...` pins to a single backing pod for its whole
  session rather than round-robining - relevant if you're debugging by hand,
  see `docs/demo-notes.md`.

## Testing strategy

Every claim above is meant to be checkable, not aspirational (see `docs/demo-notes.md`
for the trial log this already produced). Ongoing hardening work follows the
same standard: [`docs/testing-strategy.md`](docs/testing-strategy.md) defines
a four-layer method (unit, staging against a real `kind` cluster, regression,
documented output) applied to each stage of [`docs/portfolio-roadmap.md`](docs/portfolio-roadmap.md),
including how MTTR numbers are measured against a real no-automation baseline
rather than asserted.

## Roadmap

The current scope is a self-hostable demo: clone it, run `make demo-up`, and
get a working local loop. A natural next step would be a live, publicly
reachable instance - but that's a deliberately separate piece of work, not
an incremental flag flip, because it changes the trust boundary:

- the healer's `/webhook` would need to stop trusting any POST body blindly
  (right now anyone who can reach it in-cluster can trigger a remediation -
  fine for a local demo, not fine once it's internet-reachable)
- Grafana/Prometheus/Alertmanager would need real auth in front of them
  instead of the default `admin/admin` and open access
- the healer's RBAC `Role` would need tightening if it's ever pointed at
  anything beyond a disposable demo namespace

None of that is built yet. It's called out here so the architecture stays
honest about what "self-hostable demo" does and doesn't currently cover.

## Repo layout

```
demo-apps/go-http/     Go demo app (failure injection + Prometheus metrics)
services/healer-go/    Go remediation webhook service
services/detector-py/  Python ML anomaly detector
deploy/app/            go-http Deployment + Service
deploy/healer/         healer Deployment + Service + RBAC
deploy/detector/       detector Deployment
deploy/monitoring/     PrometheusRules, ServiceMonitors, Alertmanager config
deploy/values/         kube-prometheus-stack Helm values
deploy/chaos/          Chaos Mesh PodChaos manifest
deploy/kind-cluster.yaml
docs/architecture.png  Diagram (generated from the verified live architecture)
docs/demo-notes.md     Full trial-run log: what was tested, what broke, what was fixed
docs/portfolio-roadmap.md Staged plan for ongoing hardening work
docs/testing-strategy.md  How each stage of that plan gets verified
```

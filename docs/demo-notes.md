# Demo notes

This is a record of actually running the platform end-to-end in a `kind`
cluster - what the commands were, what broke the first time, and what a
clean run looks like. It exists so the README's claims are checkable, not
aspirational.

## Local (non-registry) setup used for testing

The deploy manifests reference `ghcr.io/vaibhavoza1997/auto-heal-sre-platform/*:latest`.
Testing was done without pushing anywhere, by building locally and loading
into kind's nodes directly:

```sh
kind create cluster --name healops --config deploy/kind-cluster.yaml

DOCKER_BUILDKIT=1 docker build -t ghcr.io/vaibhavoza1997/auto-heal-sre-platform/go-http:latest   demo-apps/go-http
DOCKER_BUILDKIT=1 docker build -t ghcr.io/vaibhavoza1997/auto-heal-sre-platform/healer:latest    services/healer-go
DOCKER_BUILDKIT=1 docker build -t ghcr.io/vaibhavoza1997/auto-heal-sre-platform/detector:latest  services/detector-py

kind load docker-image \
  ghcr.io/vaibhavoza1997/auto-heal-sre-platform/go-http:latest \
  ghcr.io/vaibhavoza1997/auto-heal-sre-platform/healer:latest \
  ghcr.io/vaibhavoza1997/auto-heal-sre-platform/detector:latest \
  --name healops

make monitoring app healer detector rules

# with images loaded locally (not pulled from a registry), pin pull policy:
kubectl patch deployment go-http  -n default -p '{"spec":{"template":{"spec":{"containers":[{"name":"app","imagePullPolicy":"Never"}]}}}}'
kubectl patch deployment healer   -n default -p '{"spec":{"template":{"spec":{"containers":[{"name":"healer","imagePullPolicy":"Never"}]}}}}'
kubectl patch deployment detector -n default -p '{"spec":{"template":{"spec":{"containers":[{"name":"detector","imagePullPolicy":"Never"}]}}}}'
```

## Bugs the first live run found

None of these were visible from reading the manifests - they only showed up
once Prometheus, Alertmanager, and the healer were actually wired together
and traffic was pushed through. All are fixed in the current code; this list
is kept as the reason the fixes exist.

1. **`http_requests_total` never had an `app` label.** `HighErrorRate`,
   `SLOErrorBudgetBurn`, and `detector-py`'s own Prometheus queries all
   filtered on `app="go-http"`. The ServiceMonitor only ever produces a
   `job` label (from its own name), never `app`. All three queries always
   returned empty - the alerts could never fire and the ML detector could
   never see error data. Fixed by switching every query to `job="go-http"`
   (confirmed present via `curl .../api/v1/query?query=http_requests_total`).
2. **`PrometheusRule`s had no labels.** The Prometheus CR's `ruleSelector`
   requires `release: monitoring`. Without it, `kubectl apply` succeeds but
   Prometheus's `/api/v1/rules` never lists the rule group at all - not an
   error, just silent absence. Added the label to all three rule files.
3. **healer `Service` had no `metadata.labels`.** A `ServiceMonitor` selects
   on the `Service` object's own labels, not its `spec.selector`. Without
   `labels: {app: healer}` the new healer ServiceMonitor would never have
   matched it. Found while wiring up healer metrics scraping.
4. **Alertmanager webhook posted to the wrong port.** `healer.default.svc...:8080/webhook`
   - but the healer `Service` exposes port `80` (mapping to the pod's
   `containerPort: 8080`). kube-proxy only programs rules for the Service's
   declared port, so `:8080` against the ClusterIP produced `no route to
   host` on every delivery attempt (visible in the Alertmanager pod logs).
   Fixed to post to the Service's port 80 (`http://healer.default.svc.cluster.local/webhook`).
5. **Alertmanager route matcher was too broad.** `severity =~ "page|critical"`
   also matched unrelated built-in cluster alerts (`etcdInsufficientMembers`
   was observed routing to the healer receiver during testing). Rescoped to
   `alertname =~ "GoHttpHighErrorRate|HighErrorRate"` so only the two go-http
   alerts can trigger remediation.
6. **The demo app's own liveness/readiness probes hit `/` - the same
   endpoint `/fail` controls.** At a high injected fail rate, the liveness
   probe itself has a proportional chance of seeing a 500, so kubelet
   restarts the container - which resets the in-memory `failRate` to 0
   before the 2-minute `for:` duration on `HighErrorRate` can even elapse.
   The demo app was fighting its own demo. Fixed by adding a dedicated
   `/healthz` (always 200) and pointing both probes at it instead of `/`.
7. **`deploy/app/deployment.yaml` still had the placeholder image**
   `ghcr.io/youruser/go-http:latest` - never updated, unlike the healer and
   detector manifests. `make app` would have pulled a nonexistent image.
8. **`Makefile`'s `rules` target only applied 1 of 5 monitoring manifests**,
   and there was no target at all for the detector. The documented `make`
   flow could never have brought up the full loop.

## What a clean run looks like

Two full trial runs were done back to back - the second from a verified
clean baseline (both app pods confirmed at `fail rate: 0%` individually,
no alert firing, well past the healer's 60s cooldown) - specifically to
confirm the fixes above weren't a fluke of the first, messier debugging
session.

Sequence, both times:

```
set /fail?rate=90 on both go-http pods
generate sustained request volume for ~90s+ (a single /fail call injects
  no traffic by itself - the alert rules use rate() over a 5m/1h window)
  -> HighErrorRate transitions to firing in Prometheus (~2m, its `for:` duration)
  -> Alertmanager receives it, routes to the "healer" receiver
     (confirmed etcdInsufficientMembers routes to "null" instead, not healer)
  -> healer receives POST /webhook, logs `source=alertmanager`
  -> if within 60s of a prior remediation for the same target: skipped,
     healer_cooldown_skipped_total increments
  -> otherwise: replicas toggled N -> N+1 -> N, logged as a structured
     JSON event, healer_remediations_total increments
```

Second-run numbers (`kubectl exec` into a port-forward to `healer:80/metrics`):

```
healer_remediations_total{source="alertmanager",target="default/go-http"} 6
healer_remediations_total{source="ml-detector",target="default/go-http"}  2
healer_cooldown_skipped_total{source="alertmanager",target="default/go-http"} 2
```

`go-http` pod restart count stayed at **0** on both pods through the entire
sustained failure window in both runs - confirming fix #6 above holds under
repeated load, not just on the first request.

## Gotchas hit while testing by hand

- **`kubectl port-forward svc/X` pins to one backing pod for the life of the
  port-forward process** - it does not round-robin per request the way the
  Service does in-cluster. With 2 `go-http` replicas, all port-forwarded
  traffic landed on whichever pod was picked at start. Not a bug, just worth
  knowing if you're setting `/fail` by hand: it only affects the specific pod
  your connection happens to hit. `make demo-failure` sends everything
  through the same forwarded connection so this isn't an issue for that
  target - but if you want to be certain both replicas are in a known
  state, port-forward directly to each pod (`kubectl port-forward pod/<name>
  <local>:8080`) rather than the Service.
- **Restarting a Deployment breaks any existing `kubectl port-forward svc/...`
  session** pointed at it (the forward doesn't follow the pod replacement).
  If commands relying on a forwarded port suddenly get `connection refused`
  after a rollout, this is why - re-run the port-forward.
- **The Alertmanager pod gets deleted by `make rules`** (`kubectl -n
  monitoring delete pod -l app.kubernetes.io/name=alertmanager`, to force a
  clean config reload) - so anything port-forwarded to it needs
  re-establishing afterward too, and its notification state (recent
  deliveries, silences) resets.
- **Config changes take a few seconds to reach a running Prometheus/Alertmanager**,
  even after `kubectl apply` succeeds - the Operator writes a new config
  Secret, then the `config-reloader` sidecar has to notice the change and
  call `/-/reload`. Don't read "not showing up yet" as "didn't work" within
  the first ~15-30s.

## Stage 2: Grafana dashboard

The dashboard (`deploy/monitoring/grafana-dashboard-go-http.json`, applied via
`make dashboard`) was verified against the live cluster, not just checked for
valid JSON:

- Confirmed the Grafana sidecar (`grafana-sc-dashboard`, `NAMESPACE=ALL`,
  `LABEL=grafana_dashboard=1`, `METHOD=WATCH`) picked up the ConfigMap and
  registered the dashboard within ~6 seconds of `kubectl apply` - no Grafana
  restart needed.
- Queried every panel's exact PromQL through Grafana's own datasource proxy
  (`/api/datasources/proxy/uid/prometheus/api/v1/query` - the same path
  Grafana itself uses to render a panel), not just against Prometheus
  directly, to rule out a datasource-wiring problem the direct check
  wouldn't catch.
- That check caught a real bug: the error-rate queries returned `NaN`
  instead of `0` whenever there was no traffic. `sum(rate(...))` over an
  all-zero-traffic window still returns a valid (non-empty) `0` series
  rather than an empty result, so the `... or vector(0)` fallback never
  triggers, and `0/0` evaluates to `NaN`. Fixed by guarding the denominator
  with `clamp_min(..., 1e-9)` - the same division-by-zero pattern
  `detector-py` already uses for the identical problem.
- Re-ran a full failure-injection cycle (85% fail rate on both pods, ~130s
  of sustained load) with the dashboard live: `Current Error Rate %` tracked
  the injected rate almost exactly (84.4% observed vs. 85% injected),
  `HighErrorRate` fired, and `Total Remediations` climbed from 11 to 13
  during the window - confirming the panels reflect real state, not just
  that the queries don't error.

The datasource UID used in every panel (`"uid": "prometheus"`) is not
arbitrary - `kube-prometheus-stack` sets it deterministically, confirmed by
querying `/api/datasources` on the live Grafana instance rather than
guessing or hardcoding a UID from documentation.

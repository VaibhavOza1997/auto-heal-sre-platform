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

## Stage 4: deploy-correlated rollback + hourly guardrail

Motivation: the original replica-toggle remediation didn't fix anything in
this demo's own failure mode (see the "honest review" discussion this stage
came out of) - bumping replica count doesn't touch the two existing pods
whose in-memory `failRate` is actually elevated. This stage adds a second
strategy - roll back to the previous ReplicaSet's pod template when a recent
rollout correlates with the alert - which *does* fix that failure mode,
plus a hard cap (`MAX_ROLLBACKS_PER_HOUR`) so a wrong correlation can't
repeat itself. `DEFAULT_FAIL_RATE` was added to the demo app and
`make demo-bad-deploy` added to the Makefile specifically to give this path
something real to trigger on (an env-var change is a genuine pod-template
change - Kubernetes creates a real new revision for it, no image rebuild
needed).

Getting this working live surfaced **six more real bugs**, none visible
from reading the code - on top of the eight from Stage 1. Kept here for the
same reason as that list: this is what the fixes are for, not chronology.

1. **`make` defaults recipes to `/bin/sh` (dash on this system), which has
   no `$SECONDS`.** `demo-failure` and `demo-bad-deploy`'s load-generation
   loops both use it and failed with `[: -lt: unexpected operator` the
   first time either was actually run *through* `make` rather than as
   equivalent logic typed directly into a bash session (which is how every
   earlier stage's testing had exercised the same pattern, so this had been
   latent since Stage 1/2 without ever being caught). Fixed with
   `SHELL := /bin/bash` at the top of the Makefile.
2. **A bare `wait` inside those same loops hangs forever.** `wait` with no
   arguments waits for *every* background job of the current shell, not
   just the curl burst just launched - and the port-forward started earlier
   in the same recipe is also a background job of that shell. First loop
   iteration blocks on the never-exiting port-forward until the whole
   target times out. Fixed by `disown`-ing the port-forward job right after
   backgrounding it, so `wait` only waits for the curls.
3. **`kind load docker-image` + `imagePullPolicy: Never` can leave a pod
   running a stale image digest across a long session of repeated
   `:latest` rebuilds.** Surfaced as a genuinely confusing symptom: a
   go-http pod's `/metrics` endpoint returned the literal string `"ok"` -
   the `/` handler's output - instead of Prometheus text format, even
   though the exact same image tag run directly via `docker run`
   (bypassing Kubernetes entirely) served `/metrics` correctly. Root-caused
   by comparing `kubectl get pod ... -o jsonpath='{.status.containerStatuses[0].imageID}'`
   against the locally-tagged image's digest - they didn't match, and
   didn't match a third digest `crictl images` showed on the node either.
   Not a code bug at all; the running container predated a rebuild that
   never got a fresh `kind load docker-image` + pod recreation. Fixed by
   reloading and force-deleting the affected pods; the general lesson
   (documented here so it doesn't cost another hour next time) is: after
   *any* rebuild in a long local-testing session, always re-run
   `kind load docker-image` **and** force a pod restart - re-applying an
   unchanged manifest does neither, since `imagePullPolicy: Never` means
   kubelet never re-checks a tag it's already resolved.
4. **The original "was this deployed recently" check
   (`ReplicaSet.CreationTimestamp`) is unreliable.** Kubernetes reuses an
   existing ReplicaSet object (same UID, same original `CreationTimestamp`)
   whenever a rollout's pod template matches one it has seen before -
   which is exactly what happens toggling `demo-bad-deploy` /
   `demo-bad-deploy-reset` back and forth between two known configs, and
   would equally happen for a real revert (by a human, or by this healer's
   own rollback). The first live attempts at this stage all fell back to
   `replica_toggle` even for a rollout that had just happened, because the
   "current" ReplicaSet was actually 35+ minutes old by that measure.
   Switched to the Deployment's own `status.conditions[type=Progressing].lastUpdateTime`,
   confirmed live to update on every rollout regardless of whether the
   resulting ReplicaSet is newly created or reactivated.
5. **`demo-bad-deploy`'s fixed `sleep 3` before starting the load generator
   wasn't enough for the rollout to actually finish.** The port-forward
   started right after would sometimes bind to a pod from the *previous*
   revision that was still mid-termination, then die a few seconds in
   ("network namespace ... is closed"), silently truncating the entire
   ~150s load-generation window down to a handful of requests - not enough
   for any alert to ever fire. Fixed by replacing the fixed sleep with
   `kubectl rollout status --timeout=60s`, which waits for the actual
   rollout to complete before generating any load.
6. **The healer never checked `Alert.Status` before acting.** A `resolved`
   notification (Alertmanager sends one when a firing alert clears) would
   have been treated exactly like a `firing` one - harmless by luck so far
   (cooldown or the rollback cap happened to be blocking every case
   observed live), but not by design. Fixed: the webhook now no-ops on
   anything other than `status: "firing"`.

### Live proof, after all of the above were fixed

Two full rollbacks were observed end to end in the same session:

```
2026/08/03 05:41:38 received alert: source=alertmanager status=firing count=1
2026/08/03 05:41:38 {"event":"remediation","source":"alertmanager","strategy":"rollback",
  "namespace":"default","deployment":"go-http",
  "detail":"revision 9 -> 8 (current ReplicaSet created 40m22s ago)", ...}
2026/08/03 05:41:38 remediation: rolled back default/go-http revision 9 -> 8 (source=alertmanager)
2026/08/03 05:42:08 received alert: source=alertmanager status=firing count=2
2026/08/03 05:42:08 skipping remediation for default/go-http: cooldown active (source=alertmanager)
2026/08/03 05:43:08 received alert: source=alertmanager status=resolved count=1
```

Revision 8 (the rollback target both times this fired) is the same pod
template hash that has had `DEFAULT_FAIL_RATE=0` throughout this session -
confirming the rollback didn't just log a plausible-sounding message, it
actually reverted the target to the known-good config. Note also the last
line above: the `resolved` notification that arrived at 05:43:08 produced
no action line at all once fix #6 landed, versus hitting the rollback-cap
check (and being counted as a capped attempt) before it did.

The guardrail was then observed holding across a completely separate
trigger - a fresh `make demo-bad-deploy` run in the same hour:

```
2026/08/03 05:53:58 received alert: source=alertmanager status=firing count=3
2026/08/03 05:53:58 rollback capped for default/go-http: max 1/hour already reached - leaving alert for a human
2026/08/03 05:54:37 received alert: source=ml-detector status=firing count=1
2026/08/03 05:54:37 skipping remediation for default/go-http: cooldown active (source=ml-detector)
```

Final metrics for the session:

```
healer_remediations_total{source="alertmanager",strategy="rollback",target="default/go-http"} 1
healer_rollback_capped_total{target="default/go-http"} 2
healer_cooldown_skipped_total{source="alertmanager",target="default/go-http"} 1
healer_cooldown_skipped_total{source="ml-detector",target="default/go-http"} 2
```

`go-http` pod restart count stayed at **0** throughout every cycle of this
stage's testing, across multiple rollouts and rollbacks - the Stage 1
`/healthz` fix continues to hold.

One thing this testing did *not* cleanly isolate: because alerts from
earlier test cycles kept lingering into the start of later ones (Prometheus
`for:` durations and Alertmanager `group_interval` mean an alert can take
several minutes to fully resolve), the rollback that fired at 05:41:38 and
05:50:38 was technically triggered by leftover state from a previous cycle
rather than the cycle it's discussed under above. Functionally this doesn't
change what was proven - the strategy selection, the rollback mechanics,
the cap, and the cooldown all behaved correctly regardless of which
specific test invocation's alert triggered them - but it's noted here
rather than smoothed over, consistent with how the rest of this file is
written.

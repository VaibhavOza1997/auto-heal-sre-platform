# Security hardening test log (Stage 2)

Verification record for the webhook-auth work in `docs/portfolio-roadmap.md`
Stage 2, following the four-layer method and Tests A-E defined there. Layer
1 (below) is from the session that implemented this without a Go toolchain
- see `docs/ci-test-log.md` for where that got compiled and confirmed
green. Layers 2-4 (Tests A-E) below are from a later session with real
`docker`/`kind`/`kubectl`/`helm` access: a `kind` cluster (`healops`) was
created, the full stack deployed, and all five tests run against it with
real command output captured below.

## What was implemented

- `authorized(r *http.Request) bool` in `services/healer-go/main.go`,
  checked as the first line of `webhook()`, before the body is decoded.
  Fails closed on an unset `WEBHOOK_TOKEN`. Full rationale (why a shared
  bearer token over HMAC or mTLS) is in the function's doc comment and in
  `docs/portfolio-roadmap.md` Stage 2.
- `make webhook-secret`: generates `.webhook-token` locally (gitignored,
  never committed) and a `webhook-auth` Kubernetes Secret from it. Declared
  as a prerequisite of `healer`, `detector`, and `rules` so it only ever
  needs to run once per `make` invocation and can't be skipped by running
  an individual target.
- `deploy/healer/deployment.yaml` and `deploy/detector/deployment.yaml`:
  both now read `WEBHOOK_TOKEN` from that Secret via `secretKeyRef`.
- `services/detector-py/app.py`: sends `Authorization: Bearer $WEBHOOK_TOKEN`
  on its existing `POST` to the healer.
- `deploy/monitoring/alertmanager-config.yaml`: now a template (still a
  Kubernetes `Secret` manifest, since that's how `kube-prometheus-stack`
  consumes Alertmanager config) with `${WEBHOOK_TOKEN}` substituted by the
  `rules` Makefile target via `envsubst` before `kubectl apply`.

## Layer 1 (unit)

`TestAuthorized` and `TestWebhookRejectsUnauthorized` were added to
`services/healer-go/main_test.go` alongside Stage 1's tests (matching
missing-header, wrong-token, and unset-token-fails-closed cases). Written,
not compiled - see `docs/ci-test-log.md` for the full explanation and the
exact commands to run first. Not duplicating that here; this file starts
from the assumption Layer 1 has already been confirmed green before anyone
relies on Layer 2 below.

Partial real verification that *was* possible here: `services/detector-py/app.py`'s
`WEBHOOK_TOKEN` and `Authorization` header addition imports and runs
correctly under Python, confirmed indirectly since `pytest` successfully
collected and ran `test_app.py` (which imports the module) - see
`docs/ci-test-log.md`. That confirms the Python syntax is valid, not that
the header actually authenticates against a real healer; that's Test E
below.

## Layer 2 (staging, kind cluster) - actually executed

### Setup

```
$ make kind-up                    # kind cluster "healops", 1 control-plane + 1 worker
$ make monitoring                 # kube-prometheus-stack via helm
$ make app webhook-secret healer rules detector dashboard
```

All pods reached `Ready`. First real environmental snag, unrelated to the
auth feature itself: `deploy/app/deployment.yaml` references
`ghcr.io/vaibhavoza1997/auto-heal-sre-platform/*:latest`, and the published
image there predates the current source (its `/metrics` returned the
literal string `ok` - the `/` catch-all handler - instead of Prometheus
output, so Prometheus's `go-http` scrape target came up `down`). Fixed per
`docs/demo-notes.md`'s documented local-build flow: built all three images
from current source with `DOCKER_BUILDKIT=1 docker build`, `kind load
docker-image`'d them into the cluster, and pinned
`imagePullPolicy: Never` on all three deployments. Confirmed via
`kubectl get pod ... -o jsonpath='{.status.containerStatuses[0].imageID}'`
that the running digest matched the freshly built one before proceeding.

### Test A (regression)

```
$ make demo-failure
```

Waited for Prometheus's `HighErrorRate` alert to actually transition
`pending` -> `firing` (`for: 2m` plus the 5m `rate()` window - takes a few
minutes, not instant). Confirmed via `GET /api/v1/alerts`:

```
FIRING confirmed at 2026-08-06T05:43:28Z
{'labels': {'alertname': 'HighErrorRate', ...}, 'state': 'firing', 'value': '7.8225e-01'}
```

`kubectl logs -f deployment/healer`:

```
2026/08/06 05:42:06 received alert: source=alertmanager status=firing count=1
2026/08/06 05:42:06 {"event":"remediation","source":"alertmanager","strategy":"rollback",...}
2026/08/06 05:42:06 remediation: rolled back default/go-http revision 2 -> 1 (source=alertmanager)
```

`healer_remediations_total{source="alertmanager",strategy="rollback",target="default/go-http"} 1`
(queried via `/metrics`, confirmed climbing from 0). Auth does not break
the legitimate caller - the request that reached this point necessarily
carried a valid `Authorization` header, since `authorized()` runs before
anything else in `webhook()`.

### Test B (no header) and Test C (wrong token)

Port-forwarded the healer directly (`kubectl port-forward svc/healer
8082:80`):

```
$ curl -X POST http://localhost:8082/webhook -d '{"status":"firing",...}'
HTTP 401

$ curl -X POST http://localhost:8082/webhook -H "Authorization: Bearer wrong-value" -d '{...}'
HTTP 401
```

Confirmed via the healer's own log (tailed continuously through both
requests) that neither produced a `received alert` line - proving
rejection happens before the body is even decoded, not after. A follow-up
sanity-check request with the *correct* token to the same running healer
returned `HTTP 200` and did produce a `received alert` line, confirming
the 401s above are attributable to the auth check and not some unrelated
break in the curl harness itself.

### Test D (healer/Alertmanager mismatch)

```
$ kubectl set env deployment/healer WEBHOOK_TOKEN=temporarily-wrong
$ make demo-failure   # (retried - see note below)
```

**Real complication hit and resolved, worth recording.** The first two
attempts at re-triggering `HighErrorRate` here failed in a way unrelated to
auth: the `go-http` pods kept crash-looping under load
(`Liveness probe failed: HTTP probe failed with statuscode: 500`,
confirmed via `kubectl describe pod` events), which reset their in-memory
injected fail rate on every restart before the 5m alert window could ever
see it. Root-caused, not guessed: the pods' running image digest had
silently changed back to a `ghcr.io`-pulled image mid-session -
`Test A`'s own healer rollback action reverted `deploy/app/deployment.yaml`
to the Deployment revision that predated the local `imagePullPolicy: Never`
patch (that patch lives only in the live object, not in the manifest file,
so a rollback to an earlier revision loses it), and a subsequent pod
restart then pulled the real `:latest` tag over the network instead of
reusing the locally-loaded image. That older published image reproduces a
bug already documented and fixed in `docs/demo-notes.md` (liveness/readiness
probes affected by the injected fail rate). Fixed by re-patching
`imagePullPolicy: Never`, re-running `kind load docker-image`, and forcing
`kubectl rollout restart deployment/go-http`; confirmed the correct digest
was running again before retrying. This is a real interaction between the
healer's own rollback mechanism and this local, no-registry-push test setup
- worth knowing about, not a flaw in the auth mechanism under test.

With stable pods, `HighErrorRate` fired again at `2026-08-06T06:08:07Z`.
Alertmanager's own pod logs (`kubectl logs -n monitoring
-l app.kubernetes.io/name=alertmanager`) show repeated failed deliveries for
the entire mismatch window:

```
level=ERROR msg="Notify for alerts failed" ... err="healer/webhook[0]: notify retry
canceled due to unrecoverable error after 1 attempts: unexpected status code 401: unauthorized"
```

(logged roughly every 30s from `05:46:31` through `06:08:06`, i.e. for the
entire duration `WEBHOOK_TOKEN` was mismatched). `healer_remediations_total`
had zero samples on this healer pod instance the whole time (Prometheus
`CounterVec`s only materialize a series after a first `.Inc()` - its
absence here is itself the proof nothing incremented), and the healer's own
log for that pod showed no `received alert` line at all, only its startup
line - confirming the alert traffic never got past `authorized()`.

**Revert, and a second real complication.** `kubectl apply -f
deploy/healer/deployment.yaml` alone was tried first per the plan, and
*failed outright*: `spec.template.spec.containers[0].env[5].valueFrom:
Invalid value: "": may not be specified when \`value\` is not empty` -
`kubectl set env` had rewritten the env entry to a literal `value`, and the
API rejects a strategic-merge apply that would leave both `value` and
`valueFrom` set on the same entry. Fixed with `kubectl set env
deployment/healer WEBHOOK_TOKEN-` (remove the literal override) *then*
`kubectl apply -f deploy/healer/deployment.yaml`, which rolled out cleanly.
Confirmed via `kubectl get deployment healer -o jsonpath=...` that the env
entry was back to the `secretKeyRef` form, and via a fresh curl with the
real token that the healer answered `HTTP 200` again.

### Test E (detector/healer mismatch)

```
$ kubectl set env deployment/detector WEBHOOK_TOKEN=temporarily-wrong-detector
```

Set `go-http`'s fail rate to 60% and generated load so the detector's own
IsolationForest scoring path had an anomaly to find. `kubectl logs -f
deployment/detector`:

```
[detector] samples=4 curr_err_rate=75.714% pred=ANOMALY
[detector] posted to healer: 200        <- before the rollout finished
...
[detector] samples=4 curr_err_rate=75.714% pred=ANOMALY
[detector] posted to healer: 401        <- repeated, for the rest of the mismatch window
```

(and again in a second detection window: `posted to healer: 401` x2 more).
Confirms the detector's own `requests.post` call surfaces the healer's
rejection exactly as `app.py` is written to log it - `app.py` already
prints the response status code, so this needed no new instrumentation, as
the original plan noted.

**Revert:** same pattern as Test D - `kubectl set env deployment/detector
WEBHOOK_TOKEN-` then `kubectl apply -f deploy/detector/deployment.yaml`.
Confirmed via `kubectl get deployment detector -o jsonpath=...` that
`WEBHOOK_TOKEN` was back to the `secretKeyRef` form.

### Cleanup

Reset `go-http`'s injected fail rate to 0. Final `healer_remediations_total`
check: still exactly `1` (`source="alertmanager"`, from Test A) - confirming
none of Test B through E's rejected requests, across the entire session,
ever counted as a remediation.

## Layer 3 (regression against Stage 5) - pending

Not runnable yet; Stage 5 (MTTR measurement) doesn't exist. Once it does,
rerun it with auth enabled and record the before/after numbers here.

## Layer 4 (this file)

This is Layer 4. Layer 2 (Tests A-E) is now complete with real command
output above. Layer 3 remains pending until Stage 5 exists, per above -
that is the one honestly-open item left in this file, not a gap being
glossed over.

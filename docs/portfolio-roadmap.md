# Portfolio Roadmap

Goal: close the gaps that matter most for a FAANG SRE screen, testing, CI, security, HA, generalization, and quantified results, on top of the working auto-heal loop already in place. Five stages, each independently shippable.

## Engineering Principles (apply to every stage)

**Zero cost.** Everything runs on the existing local `kind` cluster and free GitHub Actions minutes (unlimited on a public repo's standard runners). No cloud provider (EKS/GKE/AKS), no managed secret store (Vault, AWS Secrets Manager), no paid SaaS at any stage. If a stage's "obvious" solution needs a paid service, the plan below picks the free alternative instead and says so.

**KISS, checked explicitly, not assumed.** Before implementing a fix, consider at least one alternative and state why the simpler option was picked. While implementing, if the same problem needs a second, third, or fourth explanatory comment scattered across the code to keep working, that is a signal the mechanism itself is too complicated, not that it needs more comments. Stop and simplify the mechanism instead of documenting around it. (Comments explaining why a shared secret has to live in three different manifests, because it is a distributed system with three real callers, are fine; comments patching the same auth check three different ways are not.)

**Comment discipline for edits.** Every non-trivial fix gets one comment at the point of the fix explaining the reasoning, matching the existing style in `main.go` and `docs/demo-notes.md` (why, not what). Verified behavior gets logged in a demo-notes-style doc with exact commands and exact output, not asserted from memory.

## Stage 1: Testing & CI Foundation

Add Go unit tests for the healer's core logic: `cooldownWindow`, `rollbackAllowed`, `maxRollbacksPerHour`, `findRevisions`, `alertSource`. Add Python tests for `detector-py`: `prom_query_range`, `rfc3339_z`, and the IsolationForest scoring path. Add a GitHub Actions workflow that runs `go vet` + `go test` + `golangci-lint` on the Go services and `pytest` + `ruff` on the detector, triggered on every push and PR.

Definition of done: `_test.go` and `test_*.py` files exist for the functions above, `.github/workflows/ci.yml` runs green on push, README gets a CI badge.

## Stage 2: Security Hardening (Webhook Trust Boundary)

Close the first roadmap gap called out in the README: `services/healer-go/main.go`'s `webhook()` currently has no auth check at all, verified by reading the current source, `authorized()` does not exist yet. Verified against the actual manifests too: `deploy/monitoring/alertmanager-config.yaml`'s `webhook_configs` has no `http_config`, `services/detector-py/app.py`'s `requests.post(HEALER, ...)` sends no headers, and `deploy/healer/deployment.yaml` / `deploy/detector/deployment.yaml` have no secret-backed env var to check against.

**Mechanism considered and rejected:** HMAC body-signing. Alertmanager's `webhook_configs` has no native body-signing option, only `http_config.authorization` (bearer token) or `basic_auth`, so HMAC would require a custom relay sitting in front of Alertmanager, a new moving part, to sign what Alertmanager itself can't sign. Rejected as complexity added for no real gain over the alternative below, for a webhook that is not internet-reachable.

**Mechanism considered and rejected:** mTLS between callers and the healer. Real protection, but needs a CA, cert issuance, and rotation, cert-manager or hand-rolled, for a three-service in-cluster demo. Disproportionate to what's being protected right now (an in-cluster-only endpoint), and the README's own roadmap already scopes real auth-in-front-of-everything as separate future work once the platform is ever made internet-reachable.

**Mechanism chosen:** one shared secret, one constant-time comparison, fail-closed if unset. Alertmanager and detector-py are the only two legitimate callers; a single shared bearer token compared with `crypto/subtle.ConstantTimeCompare` closes the "accepts any POST body" gap without adding new infrastructure. A single token for both callers, not one per caller, since there is no behavioral difference in what each is allowed to do, a second token would be a second comparison branch for no security gain.

### Implementation, concretely

1. **Secret, single source of truth.** New Makefile target `webhook-secret`: generates `.webhook-token` locally with `openssl rand -hex 32` if it doesn't already exist, then creates/updates one Kubernetes Secret, `webhook-auth` in the `default` namespace, from that file. `.webhook-token` gets added to `.gitignore` so the value is never committed. `demo-up`'s dependency chain gets `webhook-secret` inserted before `healer`, `detector`, and `rules`.
2. **Healer** (`services/healer-go/main.go`): one new function, `authorized(r *http.Request) bool`, reads `WEBHOOK_TOKEN` from its own env, strips a `Bearer ` prefix from the incoming `Authorization` header, and constant-time-compares. Empty `WEBHOOK_TOKEN` means fail closed (return false), an operator who forgot to wire the secret should see 401s, not a silently open healer. Called as the very first line of `webhook()`, before the JSON body is even decoded, so an unauthenticated request costs one header comparison, not a parse plus a Kubernetes API round trip.
3. **`deploy/healer/deployment.yaml`**: add `WEBHOOK_TOKEN` sourced via `secretKeyRef` from `webhook-auth`.
4. **`deploy/detector/deployment.yaml`**: same `secretKeyRef` addition.
5. **`services/detector-py/app.py`**: read `WEBHOOK_TOKEN` once, send `Authorization: Bearer <token>` on the existing `requests.post(HEALER, ...)` call.
6. **`deploy/monitoring/alertmanager-config.yaml`**: add `http_config.authorization.credentials: "${WEBHOOK_TOKEN}"` under the `healer` receiver's `webhook_configs` entry. Since this file is itself a Kubernetes Secret manifest with static `stringData`, it becomes a template; the Makefile's `rules` target changes its one line for this file from `kubectl apply -f deploy/monitoring/alertmanager-config.yaml` to piping it through `envsubst` first with `WEBHOOK_TOKEN` set from `.webhook-token`. `envsubst` (part of `gettext`) is the one new dependency this stage adds, free and commonly preinstalled.

### Test plan

**Layer 1, unit, runs in Stage 1's CI on every push, no cluster needed.**
- Table-driven `TestAuthorized` in a new `services/healer-go/main_test.go`, using `t.Setenv` per subtest to avoid leaking state between cases: matching token accepted; missing header rejected; wrong token rejected; `WEBHOOK_TOKEN` unset rejected regardless of header (proves fail-closed, not fail-open).
- `TestWebhookRejectsUnauthorized`: `httptest.NewRecorder` + `httptest.NewRequest` with no `Authorization` header, call `webhook` directly, assert `401`. Because the auth check runs before any Kubernetes client is constructed, this test needs no fake cluster, that ordering is exactly what makes it cheaply testable.
- Scope honestly stated: these tests prove the gate itself works. They do not exercise the downstream remediation logic behind the gate (that's already covered separately by Stage 1's tests on `cooldownWindow`/`rollbackAllowed`/`findRevisions`), and this plan will not claim otherwise.

**Layer 2, manual staging scenario, against the real `kind` cluster you already have, no new environment needed.**
- Setup: `make webhook-secret`, then `make healer detector rules` (or a full `make demo-up`) so all three consumers pick up `WEBHOOK_TOKEN`.
- Test A, regression: run `make demo-failure` exactly as documented in `docs/demo-notes.md`, confirm `kubectl logs -f deployment/healer` still shows `received alert: source=alertmanager...` and `healer_remediations_total` still increments (checked the same way the existing demo-notes.md already checks it, via `kubectl exec` curl to `/metrics`). Proves auth doesn't break the two legitimate callers.
- Test B, negative/no header: port-forward the healer directly, `curl` `/webhook` with a firing-alert body and no `Authorization` header, expect `401`, confirm no `received alert` log line at all (proves rejection happens before body decode, not after).
- Test C, negative/wrong token: same curl with `Authorization: Bearer wrong-value`, expect `401`.
- Test D, mismatch end-to-end: `kubectl set env deployment/healer WEBHOOK_TOKEN=temporarily-wrong`, rerun `make demo-failure`, confirm Alertmanager's own pod logs show failed webhook deliveries and `healer_remediations_total` does not move during the run. Revert with `kubectl apply -f deploy/healer/deployment.yaml` (re-applying the manifest restores the `secretKeyRef`-sourced value; a plain `kubectl set env ... WEBHOOK_TOKEN-` removal plus rollout restart is the alternative if `apply` doesn't trigger a new rollout on its own, verify which actually restarts the pod when this is executed, don't assume).
- Test E, detector path specifically: same mismatch technique against `deployment/detector`, run `make demo-failure` to give the detector something to poll, and confirm `kubectl logs deployment/detector` shows its own `posted to healer: 401` line (`app.py` already prints the response status code, so this is observable without new instrumentation).

**Layer 3, regression against Stage 5.** Once Stage 5's MTTR measurement exists, rerun it with auth enabled and confirm the numbers don't move outside noise. One header comparison is expected to be immaterial, but this plan verifies that rather than assuming it.

**Layer 4, documentation.** Log Tests A through E and the Layer 3 check in a new `docs/security-test-log.md`, written in the same style as `docs/demo-notes.md`: exact commands, exact observed output, timestamps. Definition of done for this stage includes this file existing with real (not hypothetical) output pasted in.

## Stage 3: High Availability (Multi-Replica Healer)

Close the second limitation: cooldown/rollback-cap state is in-process memory on a single replica. Move state to a Kubernetes `Lease` with client-go leader election, so only the elected replica remediates. Bump `deploy/healer/deployment.yaml` to `replicas: 2`.

Definition of done: healer runs with 2 replicas, only the leader acts on a concurrent alert (verified with a test), failover to the standby on leader pod kill works within a bounded time.

## Stage 4: Multi-Target Remediation

Close the third limitation: `TARGET_NAMESPACE`/`TARGET_DEPLOYMENT` are hardcoded healer env vars, so it can't route to different deployments per alert. Carry target namespace/deployment in the alert labels (Prometheus side) and in the ML detector's webhook payload, and have the healer read the target from the incoming request instead of its own env.

Definition of done: two different demo deployments can each trigger their own remediation independently, README limitation removed, PrometheusRules and detector-py payload updated.

## Stage 5: Quantified Results & Design Documentation

Run the chaos drill (`make demo-failure` and `make demo-bad-deploy`) multiple times, log failure-injected -> alert-fired -> remediation-applied -> recovered timestamps, and compute actual MTTR before/after numbers into `docs/results.md`. Write a short ADR-style design doc covering the key trade-offs: rollback heuristic vs. real root-cause analysis, why IsolationForest over a threshold/seasonal model, why HA was added the way it was in Stage 3. Add a sequence diagram of the webhook/remediation flow next to the existing architecture.png. Switch healer logging to structured JSON.

Definition of done: `docs/results.md` has real numbers from repeated runs, an ADR exists in `docs/adr/`, a sequence diagram exists, healer logs are structured JSON.

---

Execution order matches priority: 1 and 2 are the highest-signal, lowest-effort wins; 3 and 4 are the strongest distributed-systems talking points; 5 packages everything for recruiters and turns the whole project into a documented case study.

# Security hardening test log (Stage 2)

Verification record for the webhook-auth work in `docs/portfolio-roadmap.md`
Stage 2, following the four-layer method and Tests A-E defined there. Same
environment caveat as `docs/ci-test-log.md`: no Docker, no `kind`, no Go
toolchain in the session that implemented this. Layer 1 status below;
Layers 2-4 (Tests A-E) require a real `kind` cluster and have not been run
yet - this file's "pending" sections are the exact next steps, not a gap
being glossed over.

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

## Layer 2 (staging, kind cluster) - pending, exact steps

None of Tests A-E from `docs/portfolio-roadmap.md` Stage 2 have been run.
In order, once a real cluster is available:

1. `make webhook-secret`, then `make healer detector rules` (or a full
   `make demo-up`).
2. **Test A (regression):** `make demo-failure`, confirm
   `kubectl logs -f deployment/healer` still shows
   `received alert: source=alertmanager...` and `healer_remediations_total`
   still climbs, the same way `docs/demo-notes.md` already verified before
   auth existed.
3. **Test B (no header):** port-forward the healer, `curl -X POST
   /webhook` with a firing-alert body and no `Authorization` header, expect
   `401`, confirm no `received alert` log line at all.
4. **Test C (wrong token):** same curl with
   `Authorization: Bearer wrong-value`, expect `401`.
5. **Test D (cross-service mismatch):** `kubectl set env
   deployment/healer WEBHOOK_TOKEN=temporarily-wrong`, rerun
   `make demo-failure`, confirm Alertmanager's own pod logs show failed
   deliveries and `healer_remediations_total` doesn't move. Revert with
   `kubectl apply -f deploy/healer/deployment.yaml` and confirm (don't
   assume) that actually restarts the pod with the correct
   `secretKeyRef`-sourced value; if it doesn't trigger a new rollout on its
   own, use `kubectl rollout restart deployment/healer` and record which
   was needed here.
6. **Test E (detector path):** same mismatch technique against
   `deployment/detector`, run `make demo-failure` to give it something to
   poll, confirm `kubectl logs deployment/detector` shows its own
   `posted to healer: 401` line.

## Layer 3 (regression against Stage 5) - pending

Not runnable yet; Stage 5 (MTTR measurement) doesn't exist. Once it does,
rerun it with auth enabled and record the before/after numbers here.

## Layer 4 (this file)

This is Layer 4. It will be considered complete once the "pending" sections
above are replaced with real command output, the same standard
`docs/demo-notes.md` and `docs/ci-test-log.md` already hold to.

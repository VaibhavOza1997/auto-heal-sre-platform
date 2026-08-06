# Testing Strategy

This is the verification companion to [`docs/portfolio-roadmap.md`](portfolio-roadmap.md).
That document says what each of the 5 stages builds; this one says how each
stage gets proven to actually work before it counts as done. Written so a
fresh session (human or Claude CLI) can pick up any stage and know exactly
how to verify it without re-deriving an approach from scratch.

## Before you start: check your environment

Run this before touching any stage:

```sh
docker version && kind version && kubectl version --client && helm version && go version
```

If all five succeed, you have full local access: build, deploy to a real
`kind` cluster, and run every layer of the plan below yourself, end to end.

If any are missing, do not fabricate results for the layers you can't run.
Do what's possible in the current environment (code changes, unit tests that
only need a language runtime, no cluster), then hand back the exact commands
for the missing layers, precisely, with what output to expect, so a human
with a real `kind` cluster can run them and report back. This project was
built and verified against a real `kind` cluster twice already (see
`docs/demo-notes.md`); nothing about this plan changes that standard.

## Handoff: what's left (read this next)

Stage 1 and Stage 2's code is implemented. What actually ran and what
didn't is recorded precisely in `docs/ci-test-log.md` and
`docs/security-test-log.md` - nothing below should be treated as done
without checking those first. In order:

1. **Stage 1, Go side.** Run `go vet ./...` then `go test ./... -v` in
   `services/healer-go`, fix whatever surfaces (the tests were written and
   reviewed without a Go toolchain available, so treat a compile error as
   likely, not a surprise). Then do the meta-check: break
   `rollbackAllowed`'s cap comparison or `authorized`'s
   `ConstantTimeCompare` call, confirm the right test fails, revert,
   confirm green. Record the real output in `docs/ci-test-log.md`,
   replacing its "Go side... pending" section.
2. **Stage 1, CI.** Push a commit (a throwaway branch is fine) that breaks
   a test on purpose, confirm `.github/workflows/ci.yml` actually goes red
   in the Actions tab, fix it, confirm green, link or note the run in
   `docs/ci-test-log.md`.
3. **Stage 2, Layers 2-4.** Run Tests A-E exactly as specified in
   `docs/portfolio-roadmap.md` Stage 2 / `docs/security-test-log.md`
   against a real `kind` cluster. Record real command output in
   `docs/security-test-log.md`, replacing every "pending" section there.
4. **Stage 3 (HA) and Stage 4 (multi-target).** Not yet scoped against real
   code, deliberately - `docs/portfolio-roadmap.md` and this file only
   sketch their shape. Read the actual state of `main.go`, `app.py`, and
   the manifests as they exist after Stages 1-2 land (don't assume they
   still match the version described in earlier planning conversations),
   design each the way Stage 2 was designed (name and reject at least one
   alternative, apply KISS), implement, then test using the four-layer
   method in this doc. Write `docs/ha-test-log.md` and
   `docs/multi-target-test-log.md` respectively, to the same standard as
   the existing log files, not a lighter one.
5. **Stage 5 (quantified results).** Implement the MTTR measurement method
   defined below, run at least 5 trials each of automated and baseline,
   write `docs/results.md` with the real numbers.
6. **Update the graphify knowledge graph.** `graphify-out/graph.json`,
   `graph.html`, and `GRAPH_REPORT.md` were generated before this stage's
   work existed - they don't yet know about `authorized()`, `main_test.go`,
   `is_anomalous()`, `test_app.py`, `pyproject.toml`, the Makefile/manifest
   changes, or any of the new `docs/*.md` files. Regenerate them with
   whatever tool originally produced them (it's the same tool referenced by
   `graphify-out/.graphify_python` and `.graphify_root`; it wasn't
   available in the environment that did Stages 1-2, so its exact
   invocation wasn't verified here - check how it was run previously rather
   than guessing a command). It's incremental
   (`graphify-out/manifest.json` hashes each source file's mtime/AST), so
   it should only need to reprocess what changed. Confirm afterward that
   the new nodes actually appear (e.g. `authorized()`, `is_anomalous()`,
   the new docs) rather than assuming the run worked.
7. **Recheck everything.** Once Stage 2 is verified end-to-end, rerun the
   original `demo-failure` / `demo-bad-deploy` loop from
   `docs/demo-notes.md` in full, not just the new auth-specific tests, to
   confirm the core remediation loop still behaves exactly as before with
   auth now in front of it. Nothing in Stages 1-2 should have changed that
   behavior, but "should" is exactly the word this project's own
   conventions don't let stand without a real run backing it up.
8. **Only then**, update the README's "Known limitations" and "Roadmap"
   sections to reflect whichever gaps are actually closed and verified -
   not because the code exists, but because a `docs/*-test-log.md` entry
   backs it up.

## Governing principles

These apply to every stage below; restated from `portfolio-roadmap.md` since
this document is meant to stand on its own.

**Zero cost.** Local `kind` cluster and free GitHub Actions minutes only. No
cloud provider, no paid secret manager or SaaS, at any stage.

**KISS, checked explicitly.** Before implementing, name at least one
alternative and say why the simpler option won. If keeping something working
needs a second, third, or fourth explanatory comment scattered around the
code, that's a signal to simplify the mechanism, not to keep documenting
around it.

**No invented results.** A claim like "MTTR dropped" or "the test passed"
must be backed by an actual command run and actual output captured in a doc
under `docs/`, the same way `docs/demo-notes.md` already does it. If a layer
wasn't actually run, say so explicitly rather than presenting it as done.

## The four-layer method (applies to every stage)

**Layer 1, unit.** Runs in Stage 1's CI on every push, no cluster required.
Tests the pure logic in isolation (Go table-driven tests with `t.Setenv`,
Python `pytest`). State plainly what each test does and does not prove, do
not let a passing gate imply more coverage than it has.

**Layer 2, staging.** Runs against the real `kind` cluster using the
project's own `Makefile` targets wherever they already exist
(`demo-up`, `demo-failure`, `demo-bad-deploy`), extended with new targets
only when a stage genuinely needs one. Includes at least one positive
(regression, the existing loop still works) and one or more negative cases
specific to the stage.

**Layer 3, regression.** Re-run an earlier stage's verification (most often
Stage 5's MTTR measurement, or Stage 1's chaos drill) after the new stage
lands, confirm nothing that used to work now breaks or slows down
meaningfully. Verified, not assumed.

**Layer 4, documentation.** Every stage's Layer 2/3 results get written into
a dedicated doc under `docs/` in `demo-notes.md`'s own style: exact commands,
exact observed output, timestamps, and any surprise noted rather than
smoothed over.

## Meta-check for Stage 1 specifically

Stage 1 is the tests themselves, so its own verification has to answer "how
do we know these tests aren't rubber stamps":

- After writing each test, deliberately break the function it covers (flip a
  comparison, off-by-one a boundary) and confirm the test fails. Then revert
  and confirm it passes again. A test that stays green through a deliberate
  break is worse than no test, it's false confidence, remove or fix it.
- After adding the GitHub Actions workflow, push one commit that breaks a
  test on purpose (a throwaway branch is fine) and confirm the Actions run
  actually goes red, then fix it and confirm green. Link or note the run in
  `docs/demo-notes.md` as evidence the gate is real.
- Local commands: `go test ./...` in `services/healer-go`, `pytest` in
  `services/detector-py`.

## Stage 2: security hardening

Full plan already written in detail in `docs/portfolio-roadmap.md` under
Stage 2, chosen mechanism, exact code/manifest changes, and the complete
four-layer test plan (Tests A through E plus the Stage 5 regression check).
Treat that section as the reference for the level of detail every other
stage's plan should reach once it's similarly scoped against real code.

## Stage 3: high availability

Not yet scoped against real code; the leader-election implementation
doesn't exist yet, so exact commands below are deliberately left as a shape
to fill in once it does, not invented ahead of time.

- Layer 1: if leader-election usage produces any pure logic of ours (e.g. "am
  I currently the leader" as a checkable function, distinct from client-go's
  own library code, which doesn't need re-testing), unit test that.
- Layer 2: deploy with `replicas: 2`. Confirm exactly one pod holds the
  `Lease` (`kubectl get lease <name> -o yaml`). Confirm only the leader acts
  on a real webhook (decide and document during implementation whether the
  standby no-ops or doesn't serve `/webhook` at all). Kill the leader pod,
  time how long until the standby takes over and starts acting, bounded by
  whatever lease/renew durations get configured. Fire an alert during the
  failover window and confirm it's handled exactly once, not zero, not
  twice, once the new leader is up.
- Layer 3: re-run Stage 5's MTTR measurement with `replicas: 2` and confirm
  it's not meaningfully worse than the `replicas: 1` baseline.
- Layer 4: `docs/ha-test-log.md`.

## Stage 4: multi-target remediation

Also not yet scoped against real code for the same reason as Stage 3.

- Layer 1: unit test the new function that extracts target namespace/
  deployment from the incoming webhook payload/labels, including the
  malformed-or-missing-target case (decide during implementation: fall back
  to the old env-var default, or reject with 400, then test whichever was
  chosen).
- Layer 2: deploy a second demo target alongside the existing `go-http`
  deployment. Inject failure in only one. Confirm only that target's
  Deployment gets rolled back or toggled (`kubectl rollout history
  deployment/<other-target>` unchanged) and the untouched target's
  `healer_remediations_total` label never increments.
- Layer 4: `docs/multi-target-test-log.md`.

## Stage 5: quantified results

This stage is measurement, not pass/fail testing, but the method still has
to be defined precisely enough to be checkable, not just a number pulled
from a single run.

Define five timestamps per trial:

- **T0** - failure injected (the `curl .../fail?rate=N` call, or the
  `DEFAULT_FAIL_RATE` env change, timestamped by the script that sends it)
- **T1** - the relevant Prometheus rule transitions to firing (read from
  Prometheus's own `ALERTS` series or Alertmanager's received-at time)
- **T2** - healer receives the webhook (healer's own log timestamp)
- **T3** - remediation applied (the `remediationEvent.Timestamp` the healer
  already logs)
- **T4** - error rate recovers back under the alert threshold (queried from
  Prometheus after the fact)

**Automated MTTR** = T4 - T0, averaged over at least 5 back-to-back trials of
both `make demo-failure` and `make demo-bad-deploy`, with a clean-baseline
reset between each (mirroring the two-clean-runs approach `docs/demo-notes.md`
already used for Stage 1/2 verification).

**Baseline (no-automation) MTTR** = same failure injection, but with the
healer scaled to zero first (`kubectl scale deployment/healer --replicas=0`),
then a human manually runs the equivalent fix (`kubectl rollout undo` or a
replica bump) at T1, the earliest point a real on-call engineer would
plausibly have been paged, timing through to T4. This is a real, defensible
comparison ("what a human does from the moment they'd have been paged"), not
a fabricated number, and it should be stated as such wherever it's quoted.

All raw timestamps, the computed MTTR for every trial, and the averages go
into `docs/results.md`, along with the exact commands and Prometheus queries
used to derive each timestamp.

## Definition of done, per stage

- Stage 1: tests exist and were confirmed to fail on a deliberate break;
  `.github/workflows/ci.yml` was confirmed to go red on a deliberate break
  and green after the fix. Status recorded in `docs/ci-test-log.md`
  (Python side fully verified there already; Go side written but pending a
  real `go test` run, and the workflow itself pending a real push).
- Stage 2: `docs/security-test-log.md` exists with real output for Tests A-E
  and the Stage 5 regression check.
- Stage 3: `docs/ha-test-log.md` exists with real failover timing and a
  confirmed single-remediation-per-incident result under `replicas: 2`.
- Stage 4: `docs/multi-target-test-log.md` exists showing two independently
  managed targets.
- Stage 5: `docs/results.md` exists with real automated-vs-baseline MTTR
  numbers from at least 5 trials each.

No stage is done on the strength of code existing alone. It's done when its
`docs/*-test-log.md` (or `results.md`) exists with real, checkable output in
it, consistent with how the rest of this project is documented.

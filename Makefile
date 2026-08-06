# Makefile (minimal Day 4)
# make defaults recipes to /bin/sh (dash on Debian/Ubuntu), which lacks
# bash's $$SECONDS - the demo-failure/demo-bad-deploy load-generation loops
# below rely on it and fail under dash with "[: -lt: unexpected operator".
# Force bash explicitly rather than rewrite the loops in POSIX sh.
SHELL := /bin/bash
KIND_NAME=healops

kind-up:
	kind create cluster --name $(KIND_NAME) --config deploy/kind-cluster.yaml

monitoring:
	helm upgrade --install monitoring prometheus-community/kube-prometheus-stack \
	  --namespace monitoring --create-namespace \
	  -f deploy/values/kube-prom-stack-values.yaml

app:
	kubectl apply -f deploy/app/deployment.yaml
	kubectl apply -f deploy/app/service.yaml

# Generates (once) a local shared secret used to authenticate the two
# legitimate webhook callers (Alertmanager, detector-py) to the healer's
# /webhook - closes the "trusts any POST body" gap. Kept as one local file
# (never committed, see .gitignore) plus one Kubernetes Secret, not a
# second secret store - see docs/portfolio-roadmap.md Stage 2 for why a
# shared bearer token was chosen over HMAC signing or mTLS. Declared as a
# prerequisite of healer/detector/rules (not just demo-up) so running any
# of those targets directly still works; within a single `make` invocation
# a phony prerequisite only actually runs once even if several targets
# depend on it, so this doesn't regenerate the secret three times.
webhook-secret:
	test -f .webhook-token || openssl rand -hex 32 > .webhook-token
	kubectl create secret generic webhook-auth --namespace default \
	  --from-literal=token=$$(cat .webhook-token) \
	  --dry-run=client -o yaml | kubectl apply -f -

healer: webhook-secret
	kubectl apply -f deploy/healer/rbac.yaml
	kubectl apply -f deploy/healer/deployment.yaml
	kubectl apply -f deploy/healer/service.yaml

detector: webhook-secret
	kubectl apply -f deploy/detector/deployment.yaml

rules: webhook-secret
	kubectl apply -f deploy/monitoring/go-http-servicemonitor.yaml
	kubectl apply -f deploy/monitoring/healer-servicemonitor.yaml
	kubectl apply -f deploy/monitoring/go-http-alert.yaml
	kubectl apply -f deploy/monitoring/prometheusrule-high-error.yaml
	kubectl apply -f deploy/monitoring/prometheusrule-slo.yaml
	WEBHOOK_TOKEN=$$(cat .webhook-token) envsubst < deploy/monitoring/alertmanager-config.yaml | kubectl apply -f -
	kubectl -n monitoring delete pod -l app.kubernetes.io/name=alertmanager

# Grafana's sidecar (grafana-sc-dashboard, NAMESPACE=ALL) auto-discovers any
# ConfigMap labeled grafana_dashboard=1 and reloads within seconds - no
# restart needed. The dashboard JSON is the single source of truth; this
# just wraps and labels it rather than keeping a second, driftable copy.
dashboard:
	kubectl -n monitoring create configmap go-http-dashboard \
	  --from-file=go-http-dashboard.json=deploy/monitoring/grafana-dashboard-go-http.json \
	  --dry-run=client -o yaml \
	  | kubectl label --local -f - grafana_dashboard=1 -o yaml \
	  | kubectl apply -f -

# Full stack, in dependency order: cluster -> Prometheus/Grafana/Alertmanager
# -> demo app -> shared webhook secret -> healer -> alerting rules +
# ServiceMonitors -> ML detector -> Grafana dashboard.
demo-up: kind-up monitoring app webhook-secret healer rules detector dashboard

chaos:
	kubectl apply -f deploy/chaos/pod-kill.yaml

# /fail only sets the injected error rate on whichever single pod the
# port-forward happens to land on (kubectl port-forward pins to one backing
# pod for its whole session, it does not round-robin) - and the alert rules
# use a 5m/1h rate() window, so a single request does nothing. This target
# sets the rate, then hammers the app for ~90s to actually trip HighErrorRate.
# `disown` on the port-forward job matters: a bare `wait` (below) waits for
# ALL of the shell's background jobs, not just the curl burst just launched -
# without disown, the first loop iteration blocks forever on the still-running
# port-forward and the target hangs until its timeout is hit.
demo-failure:
	kubectl port-forward svc/go-http 8081:80 >/tmp/demo-failure-pf.log 2>&1 & \
	PF_PID=$$!; disown; \
	sleep 2; \
	curl -sS "http://localhost:8081/fail?rate=80"; echo; \
	echo "generating load for ~90s so the 5m error-rate window actually trips..."; \
	end=$$((SECONDS+90)); \
	while [ $$SECONDS -lt $$end ]; do \
	  for i in $$(seq 1 10); do curl -s -o /dev/null http://localhost:8081/ & done; \
	  wait; sleep 1; \
	done; \
	kill $$PF_PID 2>/dev/null; \
	echo "done - watch: kubectl logs -f deployment/healer"

# Simulates a bad deploy: bumping DEFAULT_FAIL_RATE is a pod-template change,
# so Kubernetes creates a brand new ReplicaSet revision whose pods start
# already failing - exactly the scenario services/healer-go's rollback
# logic (findRevisions/doRollback) is meant to detect and correlate,
# distinct from demo-failure (which pokes a running pod's /fail endpoint
# without creating a new revision, so it only exercises replica_toggle).
demo-bad-deploy:
	kubectl set env deployment/go-http DEFAULT_FAIL_RATE=85
	@echo "waiting for the new revision to finish rolling out..."
	# Deliberately NOT a fixed sleep: a rollout takes longer than any short
	# guess, and if the port-forward below binds while it's still in
	# progress it can pin to a pod that gets terminated moments later
	# ("network namespace ... is closed"), silently truncating the whole
	# load-generation run with almost no traffic ever delivered - this is
	# exactly what happened the first few times this target was tested live.
	kubectl rollout status deployment/go-http -n default --timeout=60s
	@echo "generating load so the error rate actually registers..."
	kubectl port-forward svc/go-http 8081:80 >/tmp/demo-bad-deploy-pf.log 2>&1 & \
	PF_PID=$$!; disown; \
	sleep 2; \
	end=$$((SECONDS+150)); \
	while [ $$SECONDS -lt $$end ]; do \
	  for i in $$(seq 1 10); do curl -s -o /dev/null http://localhost:8081/ & done; \
	  wait; sleep 1; \
	done; \
	kill $$PF_PID 2>/dev/null; \
	echo "done - watch: kubectl logs -f deployment/healer"

# Reverts the env var this target set, independent of whatever the healer
# did or didn't do - lets you reset to a known-good state for a repeat run.
demo-bad-deploy-reset:
	kubectl set env deployment/go-http DEFAULT_FAIL_RATE=0

down:
	kind delete cluster --name $(KIND_NAME)

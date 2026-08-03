# Makefile (minimal Day 4)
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

healer:
	kubectl apply -f deploy/healer/rbac.yaml
	kubectl apply -f deploy/healer/deployment.yaml
	kubectl apply -f deploy/healer/service.yaml

detector:
	kubectl apply -f deploy/detector/deployment.yaml

rules:
	kubectl apply -f deploy/monitoring/go-http-servicemonitor.yaml
	kubectl apply -f deploy/monitoring/healer-servicemonitor.yaml
	kubectl apply -f deploy/monitoring/go-http-alert.yaml
	kubectl apply -f deploy/monitoring/prometheusrule-high-error.yaml
	kubectl apply -f deploy/monitoring/prometheusrule-slo.yaml
	kubectl apply -f deploy/monitoring/alertmanager-config.yaml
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
# -> demo app -> healer -> alerting rules + ServiceMonitors -> ML detector
# -> Grafana dashboard.
demo-up: kind-up monitoring app healer rules detector dashboard

chaos:
	kubectl apply -f deploy/chaos/pod-kill.yaml

# /fail only sets the injected error rate on whichever single pod the
# port-forward happens to land on (kubectl port-forward pins to one backing
# pod for its whole session, it does not round-robin) - and the alert rules
# use a 5m/1h rate() window, so a single request does nothing. This target
# sets the rate, then hammers the app for ~90s to actually trip HighErrorRate.
demo-failure:
	kubectl port-forward svc/go-http 8081:80 >/tmp/demo-failure-pf.log 2>&1 & \
	PF_PID=$$!; \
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

down:
	kind delete cluster --name $(KIND_NAME)

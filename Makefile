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

rules:
	kubectl apply -f deploy/monitoring/prometheusrule-high-error.yaml
	kubectl apply -f deploy/monitoring/alertmanager-config.yaml
	kubectl -n monitoring delete pod -l app.kubernetes.io/name=alertmanager

demo-failure:
	kubectl port-forward svc/go-http 8081:80 & \
	sleep 1 && curl -sS "http://localhost:8081/fail?rate=80"

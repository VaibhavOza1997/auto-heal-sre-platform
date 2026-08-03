# Graph Report - .  (2026-08-03)

## Corpus Check
- 18 files · ~23,123 words
- Verdict: corpus is large enough that graph structure adds value.

## Summary
- 90 nodes · 136 edges · 15 communities (8 shown, 7 thin omitted)
- Extraction: 93% EXTRACTED · 7% INFERRED · 0% AMBIGUOUS · INFERRED: 10 edges (avg confidence: 0.82)
- Token cost: 0 input · 80,649 output

## Community Hubs (Navigation)
- Healer Core Logic (Go)
- Deploy Manifests & Rollback Strategy
- Project Docs & Demo Artifacts
- Alerting Rules & ML Detection
- Healer-Alertmanager Wiring
- Detector & Monitoring Deploy
- Go-HTTP Demo App Code
- Detector-py Anomaly Script
- Kind Cluster Config
- Makefile Wait/Disown Bug
- Makefile Shell (dash) Bug
- Rollout Timing Bug
- Makefile Coverage Gaps
- Go-HTTP Module
- Healer Module

## God Nodes (most connected - your core abstractions)
1. `remediate()` - 10 edges
2. `Healer service (healer-go)` - 9 edges
3. `go-http Deployment manifest` - 9 edges
4. `findRevisions()` - 8 edges
5. `doRollback()` - 8 edges
6. `Verified architecture diagram` - 8 edges
7. `doReplicaToggle()` - 7 edges
8. `auto-heal-sre-platform README` - 7 edges
9. `Alertmanager "healer" webhook receiver route` - 7 edges
10. `webhook()` - 6 edges

## Surprising Connections (you probably didn't know these)
- `healer-deployer Role (Deployments update/patch, ReplicaSets get/list)` --references--> `findRevisions()`  [EXTRACTED]
  deploy/healer/rbac.yaml → services/healer-go/main.go
- `auto-heal-sre-platform README` --references--> `Verified architecture diagram`  [EXTRACTED]
  README.md → docs/architecture.png
- `60s cooldown/dedup mechanism per target` --semantically_similar_to--> `Alertmanager config Secret`  [INFERRED] [semantically similar]
  README.md → deploy/monitoring/alertmanager-config.yaml
- `Verified architecture diagram` --references--> `go-http Deployment manifest`  [EXTRACTED]
  docs/architecture.png → deploy/app/deployment.yaml
- `Verified architecture diagram` --references--> `healer Deployment manifest`  [EXTRACTED]
  docs/architecture.png → deploy/healer/deployment.yaml

## Import Cycles
- None detected.

## Hyperedges (group relationships)
- **Two independent detection paths converge on the same healer webhook** — readme_alerting_path, readme_ml_path, readme_healer [EXTRACTED 1.00]
- **healer Service label-selection bug and ServiceMonitor fix** — deploy_healer_service_healer, deploy_monitoring_healer_servicemonitor_healer, docs_demo_notes_bug_healer_service_no_labels [EXTRACTED 1.00]
- **Rollback correlation heuristic bounded by hourly guardrail** — readme_rollback_strategy, readme_max_rollbacks_per_hour, docs_demo_notes_bug_replicaset_creationtimestamp_unreliable [INFERRED 0.85]

## Communities (15 total, 7 thin omitted)

### Community 0 - "Healer Core Logic (Go)"
Cohesion: 0.21
Nodes (20): Context, Deployment, Duration, Alert, remediationEvent, Interface, ReplicaSet, alertSource() (+12 more)

### Community 1 - "Deploy Manifests & Rollback Strategy"
Cohesion: 0.18
Nodes (12): go-http Deployment manifest, go-http-pod-kill PodChaos (Chaos Mesh), healer Deployment manifest, healer-deployer Role (Deployments update/patch, ReplicaSets get/list), healer-deployer RoleBinding, healer ServiceAccount, Bug: deploy/app/deployment.yaml still had placeholder image ghcr.io/youruser/..., Bug: liveness/readiness probes hit / (same endpoint as /fail), causing restart loop (+4 more)

### Community 2 - "Project Docs & Demo Artifacts"
Cohesion: 0.23
Nodes (12): Bug: healer never checked Alert.Status before acting (resolved treated as firing), Gotcha: kubectl port-forward svc/... pins to a single backing pod, Demo trial log (docs/demo-notes.md), Live remediation loop terminal recording, Alerting detection path (Prometheus/Alertmanager), Chaos Mesh PodChaos manifest, auto-heal-sre-platform README, go-http demo app (+4 more)

### Community 3 - "Alerting Rules & ML Detection"
Cohesion: 0.27
Nodes (11): GoHttpHighErrorRate PrometheusRule (fast trip wire, 10s), HighErrorRate PrometheusRule (>5% over 5m, page), SLOErrorBudgetBurn PrometheusRule (>2% over 1h, warning), Verified architecture diagram, Bug: http_requests_total never had an app label, Bug: PrometheusRules had no release:monitoring label, Fix: clamp_min(...) guards Grafana error-rate NaN (0/0) with no traffic, Grafana dashboard (go-http) (+3 more)

### Community 4 - "Healer-Alertmanager Wiring"
Cohesion: 0.32
Nodes (8): healer Service, Alertmanager "healer" webhook receiver route, Alertmanager config Secret, healer ServiceMonitor, Bug: Alertmanager route matcher too broad (severity=~page|critical), Bug: healer Service had no metadata.labels, Bug: Alertmanager webhook posted to wrong port (8080 vs Service's 80), 60s cooldown/dedup mechanism per target

### Community 5 - "Detector & Monitoring Deploy"
Cohesion: 0.29
Nodes (7): go-http Service (app), detector Deployment, go-http ServiceMonitor, kube-prometheus-stack Helm values (grafana, alertmanager, prometheus), numpy==2.0.1 dependency, requests==2.32.3 dependency, scikit-learn==1.5.1 dependency

### Community 6 - "Go-HTTP Demo App Code"
Cohesion: 0.47
Nodes (4): Request, ResponseWriter, handler(), setFailure()

### Community 7 - "Detector-py Anomaly Script"
Cohesion: 0.70
Nodes (4): datetime, main(), prom_query_range(), rfc3339_z()

## Knowledge Gaps
- **11 isolated node(s):** `github.com/vaibhavoza1997/auto-heal-sre-platform/go-http`, `go-http-pod-kill PodChaos (Chaos Mesh)`, `kind Cluster config (control-plane + worker)`, `scikit-learn==1.5.1 dependency`, `numpy==2.0.1 dependency` (+6 more)
  These have ≤1 connection - possible missing edges or undocumented components.
- **7 thin communities (<3 nodes) omitted from report** — run `graphify query` to explore isolated nodes.

## Suggested Questions
_Questions this graph is uniquely positioned to answer:_

- **Why does `healer-deployer Role (Deployments update/patch, ReplicaSets get/list)` connect `Deploy Manifests & Rollback Strategy` to `Healer Core Logic (Go)`, `Alerting Rules & ML Detection`?**
  _High betweenness centrality (0.377) - this node is a cross-community bridge._
- **Why does `findRevisions()` connect `Healer Core Logic (Go)` to `Deploy Manifests & Rollback Strategy`?**
  _High betweenness centrality (0.357) - this node is a cross-community bridge._
- **Why does `Verified architecture diagram` connect `Alerting Rules & ML Detection` to `Deploy Manifests & Rollback Strategy`, `Project Docs & Demo Artifacts`, `Healer-Alertmanager Wiring`?**
  _High betweenness centrality (0.336) - this node is a cross-community bridge._
- **Are the 2 inferred relationships involving `go-http Deployment manifest` (e.g. with `healer-deployer Role (Deployments update/patch, ReplicaSets get/list)` and `Bug: kind load docker-image + imagePullPolicy:Never can leave stale image digest running`) actually correct?**
  _`go-http Deployment manifest` has 2 INFERRED edges - model-reasoned connections that need verification._
- **What connects `github.com/vaibhavoza1997/auto-heal-sre-platform/go-http`, `go-http-pod-kill PodChaos (Chaos Mesh)`, `kind Cluster config (control-plane + worker)` to the rest of the system?**
  _11 weakly-connected nodes found - possible documentation gaps or missing edges._
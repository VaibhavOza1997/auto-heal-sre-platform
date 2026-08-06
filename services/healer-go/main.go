package main

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	appsv1 "k8s.io/api/apps/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	rest "k8s.io/client-go/rest"
)

type Alert struct {
	Status string `json:"status"`
	Alerts []struct {
		Labels      map[string]string `json:"labels"`
		Annotations map[string]string `json:"annotations"`
	} `json:"alerts"`
}

var (
	remediationsTotal = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "healer_remediations_total",
		Help: "Remediation actions taken by the healer, by trigger source, target deployment, and strategy (rollback|replica_toggle).",
	}, []string{"source", "target", "strategy"})

	remediationErrorsTotal = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "healer_remediation_errors_total",
		Help: "Remediation attempts that failed, by trigger source and target deployment.",
	}, []string{"source", "target"})

	cooldownSkippedTotal = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "healer_cooldown_skipped_total",
		Help: "Alerts skipped because a remediation for the same target already ran within the cooldown window.",
	}, []string{"source", "target"})

	rollbackCappedTotal = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "healer_rollback_capped_total",
		Help: "Times an auto-rollback was withheld because MAX_ROLLBACKS_PER_HOUR was already reached for that target - a signal automation gave up and a human needs to look, not a successful action.",
	}, []string{"target"})

	lastRemediationTimestamp = promauto.NewGaugeVec(prometheus.GaugeOpts{
		Name: "healer_last_remediation_timestamp_seconds",
		Help: "Unix timestamp of the last successful remediation, by target deployment.",
	}, []string{"target"})
)

// cooldown tracks, per target ("namespace/deployment"), the last time a
// remediation was attempted. Both the Prometheus/Alertmanager path and the
// ML detector path can fire for the same underlying incident within seconds
// of each other; without this, both would trigger their own action
// concurrently.
var (
	cooldownMu sync.Mutex
	cooldown   = map[string]time.Time{}
)

func cooldownWindow() time.Duration {
	if v := os.Getenv("COOLDOWN_SECONDS"); v != "" {
		if secs, err := strconv.Atoi(v); err == nil && secs >= 0 {
			return time.Duration(secs) * time.Second
		}
	}
	return 60 * time.Second
}

// recentDeployWindow: how far back a ReplicaSet's creation counts as "this
// was just deployed." Kept short and configurable because it's a heuristic,
// not a guarantee - it assumes a rollout that immediately precedes an alert
// caused it, which won't always be true (see doc comment on remediate()).
func recentDeployWindow() time.Duration {
	if v := os.Getenv("RECENT_DEPLOY_WINDOW_MINUTES"); v != "" {
		if mins, err := strconv.Atoi(v); err == nil && mins >= 0 {
			return time.Duration(mins) * time.Minute
		}
	}
	return 10 * time.Minute
}

// maxRollbacksPerHour: hard cap on auto-rollbacks per target. This is the
// guardrail against automation flapping - if one rollback didn't fix it,
// the problem probably isn't "we rolled back too slowly," it's that the
// heuristic's assumption (recent deploy caused this) was wrong, or the
// rollback target is itself bad. Either way, a second blind attempt is more
// likely to make things worse than better, so the healer stops and leaves
// the alert firing for a human instead of guessing again.
func maxRollbacksPerHour() int {
	if v := os.Getenv("MAX_ROLLBACKS_PER_HOUR"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 0 {
			return n
		}
	}
	return 1
}

// rollbackHistory tracks rollback timestamps per target within the last
// hour, enforcing maxRollbacksPerHour().
var (
	rollbackMu      sync.Mutex
	rollbackHistory = map[string][]time.Time{}
)

// rollbackAllowed prunes history older than 1h and reports whether another
// rollback is permitted for target, recording this attempt if so.
func rollbackAllowed(target string) bool {
	rollbackMu.Lock()
	defer rollbackMu.Unlock()
	cutoff := time.Now().Add(-1 * time.Hour)
	kept := rollbackHistory[target][:0]
	for _, t := range rollbackHistory[target] {
		if t.After(cutoff) {
			kept = append(kept, t)
		}
	}
	if len(kept) >= maxRollbacksPerHour() {
		rollbackHistory[target] = kept
		return false
	}
	rollbackHistory[target] = append(kept, time.Now())
	return true
}

// alertSource distinguishes which upstream signal produced this webhook
// call. The ML detector (services/detector-py) tags its own payload with
// label "detector=iforest"; anything else came from Alertmanager.
func alertSource(a Alert) string {
	for _, al := range a.Alerts {
		if al.Labels["detector"] == "iforest" {
			return "ml-detector"
		}
	}
	return "alertmanager"
}

type remediationEvent struct {
	Event      string `json:"event"`
	Source     string `json:"source"`
	Strategy   string `json:"strategy"`
	Namespace  string `json:"namespace"`
	Deployment string `json:"deployment"`
	Detail     string `json:"detail"`
	Timestamp  string `json:"timestamp"`
}

func logEvent(e remediationEvent) {
	b, err := json.Marshal(e)
	if err != nil {
		log.Printf("event marshal error: %v", err)
		return
	}
	log.Println(string(b))
}

func main() {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(200) })
	mux.HandleFunc("/webhook", webhook)
	mux.Handle("/metrics", promhttp.Handler())
	addr := ":8080"
	log.Printf("healer listening on %s", addr)
	http.ListenAndServe(addr, mux)
}

// authorized reports whether r carries the shared webhook token this healer
// was configured with. Alertmanager (via http_config.authorization in
// deploy/monitoring/alertmanager-config.yaml) and detector-py (see
// services/detector-py/app.py) are the only two legitimate callers, and
// both send the same shared secret - sourced from one Kubernetes Secret,
// see the Makefile's webhook-secret target - as a Bearer token. This closes
// the "/webhook trusts any POST body" gap called out in the README roadmap.
//
// A single shared secret compared in constant time is deliberately simple:
// HMAC body-signing was considered and rejected because Alertmanager's
// webhook_configs has no native body-signing option, only bearer/basic
// auth, so HMAC would need a signing relay in front of Alertmanager - a new
// moving part to sign what Alertmanager itself can't sign. mTLS was also
// considered and rejected as disproportionate to what's being protected
// (an in-cluster-only endpoint, not internet-reachable - see the README's
// own roadmap section on what real auth-in-front-of-everything would need
// once it is). See docs/portfolio-roadmap.md Stage 2 for the full writeup.
//
// An empty WEBHOOK_TOKEN fails closed (returns false): an operator who
// forgot to wire the secret should see 401s, not a healer that's quietly
// wide open to anyone who can reach it in-cluster.
func authorized(r *http.Request) bool {
	want := os.Getenv("WEBHOOK_TOKEN")
	if want == "" {
		return false
	}
	got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	return subtle.ConstantTimeCompare([]byte(got), []byte(want)) == 1
}

func webhook(w http.ResponseWriter, r *http.Request) {
	// Checked before the body is even decoded: an unauthenticated request
	// should cost one header comparison, not a JSON parse plus (further
	// down) a Kubernetes API round trip.
	if !authorized(r) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	var a Alert
	if err := json.NewDecoder(r.Body).Decode(&a); err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	source := alertSource(a)
	log.Printf("received alert: source=%s status=%s count=%d", source, a.Status, len(a.Alerts))

	// Alertmanager sends a "resolved" notification when a firing alert
	// clears (e.g. group_interval later, after error rate recovered on its
	// own). There is nothing to remediate at that point - acting on it would
	// be a no-op at best and a spurious extra rollout at worst.
	if a.Status != "" && a.Status != "firing" {
		w.WriteHeader(200)
		w.Write([]byte("ignored: not a firing alert"))
		return
	}

	targetNS := os.Getenv("TARGET_NAMESPACE")
	if targetNS == "" {
		targetNS = "default"
	}
	targetDeploy := os.Getenv("TARGET_DEPLOYMENT")
	if targetDeploy == "" {
		targetDeploy = "go-http"
	}
	target := targetNS + "/" + targetDeploy

	cooldownMu.Lock()
	if last, ok := cooldown[target]; ok && time.Since(last) < cooldownWindow() {
		cooldownMu.Unlock()
		cooldownSkippedTotal.WithLabelValues(source, target).Inc()
		log.Printf("skipping remediation for %s: cooldown active (source=%s)", target, source)
		w.WriteHeader(200)
		w.Write([]byte("skipped: cooldown active"))
		return
	}
	// Reserve the slot before doing the (slow) k8s call so a second request
	// arriving mid-remediation sees the cooldown instead of racing in.
	cooldown[target] = time.Now()
	cooldownMu.Unlock()

	cfg, err := rest.InClusterConfig()
	if err != nil {
		remediationErrorsTotal.WithLabelValues(source, target).Inc()
		http.Error(w, err.Error(), 500)
		return
	}
	client, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		remediationErrorsTotal.WithLabelValues(source, target).Inc()
		http.Error(w, err.Error(), 500)
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	if err := remediate(ctx, client, source, target, targetNS, targetDeploy, w); err != nil {
		remediationErrorsTotal.WithLabelValues(source, target).Inc()
		http.Error(w, err.Error(), 500)
		return
	}
}

// remediate decides between two strategies:
//
//   - rollback: if the target Deployment's current ReplicaSet was created
//     within recentDeployWindow(), assume the alert was caused by that
//     rollout and revert to the previous ReplicaSet's pod template (the
//     same effect as `kubectl rollout undo`, done via client-go directly
//     since the distroless image has no kubectl binary or shell).
//   - replica_toggle: otherwise, fall back to bumping replicas by one and
//     back down, which forces a fresh scheduling of pods without claiming
//     to know or fix a root cause.
//
// This is a correlation heuristic, not root-cause analysis: "the current
// revision is young" does not prove the alert was caused by that revision
// (it could be an unrelated dependency outage that happens to coincide with
// a recent deploy). It is deliberately capped by rollbackAllowed() so a
// wrong guess can only cost one extra bad rollback per target per hour
// before the healer stops acting and leaves the alert firing for a human -
// see maxRollbacksPerHour().
func remediate(ctx context.Context, client kubernetes.Interface, source, target, ns, name string, w http.ResponseWriter) error {
	dep, err := client.AppsV1().Deployments(ns).Get(ctx, name, meta.GetOptions{})
	if err != nil {
		return err
	}

	current, previous, recent, err := findRevisions(ctx, client, dep)
	if err != nil {
		log.Printf("revision lookup failed for %s, falling back to replica_toggle: %v", target, err)
	}

	if err == nil && recent && previous != nil {
		if !rollbackAllowed(target) {
			rollbackCappedTotal.WithLabelValues(target).Inc()
			log.Printf("rollback capped for %s: max %d/hour already reached - leaving alert for a human", target, maxRollbacksPerHour())
			w.WriteHeader(200)
			w.Write([]byte("skipped: rollback cap reached, needs human review"))
			return nil
		}
		return doRollback(ctx, client, source, target, ns, name, dep, current, previous, w)
	}

	return doReplicaToggle(ctx, client, source, target, ns, name, dep, w)
}

// findRevisions lists the ReplicaSets owned by dep, sorted by the
// "deployment.kubernetes.io/revision" annotation descending. current is the
// active (highest-revision) ReplicaSet; previous is the one immediately
// before it (the rollback target), nil if this is the first revision.
//
// recent reports whether a rollout happened within recentDeployWindow(),
// using the Deployment's own "Progressing" condition LastUpdateTime rather
// than current.CreationTimestamp. Kubernetes reuses an existing ReplicaSet
// object (same CreationTimestamp) whenever a rollout's pod template matches
// one it has seen before - e.g. reverting to a previous config, whether via
// this healer's own rollback or a human doing the same thing by hand - so
// CreationTimestamp can be stale even for a rollout that just happened.
// Progressing.LastUpdateTime updates on every rollout regardless of whether
// the resulting ReplicaSet is new or reactivated.
func findRevisions(ctx context.Context, client kubernetes.Interface, dep *appsv1.Deployment) (current, previous *appsv1.ReplicaSet, recent bool, err error) {
	selector, err := meta.LabelSelectorAsSelector(dep.Spec.Selector)
	if err != nil {
		return nil, nil, false, err
	}
	rsList, err := client.AppsV1().ReplicaSets(dep.Namespace).List(ctx, meta.ListOptions{LabelSelector: selector.String()})
	if err != nil {
		return nil, nil, false, err
	}

	var owned []appsv1.ReplicaSet
	for _, rs := range rsList.Items {
		for _, ref := range rs.OwnerReferences {
			if ref.UID == dep.UID && ref.Kind == "Deployment" {
				owned = append(owned, rs)
				break
			}
		}
	}
	if len(owned) == 0 {
		return nil, nil, false, fmt.Errorf("no ReplicaSets owned by deployment %s/%s", dep.Namespace, dep.Name)
	}

	sort.Slice(owned, func(i, j int) bool {
		ri, _ := strconv.Atoi(owned[i].Annotations["deployment.kubernetes.io/revision"])
		rj, _ := strconv.Atoi(owned[j].Annotations["deployment.kubernetes.io/revision"])
		return ri > rj
	})

	current = &owned[0]
	if len(owned) > 1 {
		previous = &owned[1]
	}

	for _, c := range dep.Status.Conditions {
		if c.Type == appsv1.DeploymentProgressing {
			recent = time.Since(c.LastUpdateTime.Time) < recentDeployWindow()
			break
		}
	}
	return current, previous, recent, nil
}

func doRollback(ctx context.Context, client kubernetes.Interface, source, target, ns, name string, dep *appsv1.Deployment, current, previous *appsv1.ReplicaSet, w http.ResponseWriter) error {
	curRev := current.Annotations["deployment.kubernetes.io/revision"]
	prevRev := previous.Annotations["deployment.kubernetes.io/revision"]

	patch := dep.DeepCopy()
	patch.Spec.Template = *previous.Spec.Template.DeepCopy()
	if _, err := client.AppsV1().Deployments(ns).Update(ctx, patch, meta.UpdateOptions{}); err != nil {
		return err
	}

	remediationsTotal.WithLabelValues(source, target, "rollback").Inc()
	lastRemediationTimestamp.WithLabelValues(target).Set(float64(time.Now().Unix()))
	logEvent(remediationEvent{
		Event:      "remediation",
		Source:     source,
		Strategy:   "rollback",
		Namespace:  ns,
		Deployment: name,
		Detail:     fmt.Sprintf("revision %s -> %s (current ReplicaSet created %s ago)", curRev, prevRev, time.Since(current.CreationTimestamp.Time).Round(time.Second)),
		Timestamp:  time.Now().UTC().Format(time.RFC3339),
	})
	log.Printf("remediation: rolled back %s/%s revision %s -> %s (source=%s)", ns, name, curRev, prevRev, source)
	w.WriteHeader(200)
	return nil
}

func doReplicaToggle(ctx context.Context, client kubernetes.Interface, source, target, ns, name string, dep *appsv1.Deployment, w http.ResponseWriter) error {
	var replicas int32 = 2
	if dep.Spec.Replicas != nil {
		replicas = *dep.Spec.Replicas
	}
	alt := replicas + 1 // flip to trigger a fresh scheduling

	patch := dep.DeepCopy()
	patch.Spec.Replicas = &alt
	if _, err := client.AppsV1().Deployments(ns).Update(ctx, patch, meta.UpdateOptions{}); err != nil {
		return err
	}
	// scale back to original
	time.Sleep(3 * time.Second)
	dep2, err := client.AppsV1().Deployments(ns).Get(ctx, name, meta.GetOptions{})
	if err != nil {
		return err
	}
	dep2.Spec.Replicas = &replicas
	if _, err := client.AppsV1().Deployments(ns).Update(ctx, dep2, meta.UpdateOptions{}); err != nil {
		return err
	}

	remediationsTotal.WithLabelValues(source, target, "replica_toggle").Inc()
	lastRemediationTimestamp.WithLabelValues(target).Set(float64(time.Now().Unix()))
	logEvent(remediationEvent{
		Event:      "remediation",
		Source:     source,
		Strategy:   "replica_toggle",
		Namespace:  ns,
		Deployment: name,
		Detail:     fmt.Sprintf("replicas %d -> %d -> %d", replicas, alt, replicas),
		Timestamp:  time.Now().UTC().Format(time.RFC3339),
	})
	log.Printf("remediation: toggled replicas %d -> %d -> %d on %s/%s (source=%s)",
		replicas, alt, replicas, ns, name, source)
	w.WriteHeader(200)
	return nil
}

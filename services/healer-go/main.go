package main

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"os"
	"strconv"
	"sync"
	"time"

	//appsv1 "k8s.io/api/apps/v1"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"github.com/prometheus/client_golang/prometheus/promhttp"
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
		Help: "Remediation actions taken by the healer, by trigger source and target deployment.",
	}, []string{"source", "target"})

	remediationErrorsTotal = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "healer_remediation_errors_total",
		Help: "Remediation attempts that failed, by trigger source and target deployment.",
	}, []string{"source", "target"})

	cooldownSkippedTotal = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "healer_cooldown_skipped_total",
		Help: "Alerts skipped because a remediation for the same target already ran within the cooldown window.",
	}, []string{"source", "target"})

	lastRemediationTimestamp = promauto.NewGaugeVec(prometheus.GaugeOpts{
		Name: "healer_last_remediation_timestamp_seconds",
		Help: "Unix timestamp of the last successful remediation, by target deployment.",
	}, []string{"target"})
)

// cooldown tracks, per target ("namespace/deployment"), the last time a
// remediation was attempted. Both the Prometheus/Alertmanager path and the
// ML detector path can fire for the same underlying incident within seconds
// of each other; without this, both would trigger their own replica-toggle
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
	Namespace  string `json:"namespace"`
	Deployment string `json:"deployment"`
	FromReplic int32  `json:"from_replicas"`
	ToReplicas int32  `json:"to_replicas"`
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

func webhook(w http.ResponseWriter, r *http.Request) {
	var a Alert
	if err := json.NewDecoder(r.Body).Decode(&a); err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	source := alertSource(a)
	log.Printf("received alert: source=%s status=%s count=%d", source, a.Status, len(a.Alerts))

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

	// Get current replicas and "nudge" it to trigger a rollout (simple heal)
	dep, err := client.AppsV1().Deployments(targetNS).Get(ctx, targetDeploy, meta.GetOptions{})
	if err != nil {
		remediationErrorsTotal.WithLabelValues(source, target).Inc()
		http.Error(w, err.Error(), 500)
		return
	}

	var replicas int32 = 2
	if dep.Spec.Replicas != nil {
		replicas = *dep.Spec.Replicas
	}
	alt := replicas + 1 // flip to trigger change

	patch := *dep
	patch.Spec.Replicas = &alt
	if _, err := client.AppsV1().Deployments(targetNS).Update(ctx, &patch, meta.UpdateOptions{}); err != nil {
		remediationErrorsTotal.WithLabelValues(source, target).Inc()
		http.Error(w, err.Error(), 500)
		return
	}
	// scale back to original
	time.Sleep(3 * time.Second)
	dep2, _ := client.AppsV1().Deployments(targetNS).Get(ctx, targetDeploy, meta.GetOptions{})
	dep2.Spec.Replicas = &replicas
	if _, err := client.AppsV1().Deployments(targetNS).Update(ctx, dep2, meta.UpdateOptions{}); err != nil {
		remediationErrorsTotal.WithLabelValues(source, target).Inc()
		http.Error(w, err.Error(), 500)
		return
	}

	remediationsTotal.WithLabelValues(source, target).Inc()
	lastRemediationTimestamp.WithLabelValues(target).Set(float64(time.Now().Unix()))
	logEvent(remediationEvent{
		Event:      "remediation",
		Source:     source,
		Namespace:  targetNS,
		Deployment: targetDeploy,
		FromReplic: replicas,
		ToReplicas: alt,
		Timestamp:  time.Now().UTC().Format(time.RFC3339),
	})
	log.Printf("remediation: toggled replicas %d -> %d -> %d on %s/%s (source=%s)",
		replicas, alt, replicas, targetNS, targetDeploy, source)
	w.WriteHeader(200)
}

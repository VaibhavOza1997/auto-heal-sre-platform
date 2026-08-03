package main

import (
	"fmt"
	"log"
	"math/rand"
	"net/http"
	"os"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

var failRate int64 // percentage 0..100

// Prometheus metrics
var (
	requestsTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "http_requests_total",
			Help: "Total number of HTTP requests",
		},
		[]string{"status"},
	)
	requestDuration = prometheus.NewHistogram(
		prometheus.HistogramOpts{
			Name:    "http_request_duration_seconds",
			Help:    "Histogram of request latency in seconds",
			Buckets: prometheus.DefBuckets,
		},
	)
)

func handler(w http.ResponseWriter, r *http.Request) {
	start := time.Now()

	// random latency 5–50ms
	time.Sleep(time.Duration(5+rand.Intn(45)) * time.Millisecond)

	// simulate errors based on failRate
	if rand.Intn(100) < int(atomic.LoadInt64(&failRate)) {
		requestsTotal.WithLabelValues("500").Inc()
		http.Error(w, "simulated error", http.StatusInternalServerError)
		requestDuration.Observe(time.Since(start).Seconds())
		return
	}

	requestsTotal.WithLabelValues("200").Inc()
	fmt.Fprintln(w, "ok")
	requestDuration.Observe(time.Since(start).Seconds())
}

func setFailure(w http.ResponseWriter, r *http.Request) {
	v := r.URL.Query().Get("rate")
	if v == "" {
		fmt.Fprintf(w, "current fail rate: %d%%\n", atomic.LoadInt64(&failRate))
		return
	}
	i, _ := strconv.Atoi(v)
	if i < 0 {
		i = 0
	}
	if i > 100 {
		i = 100
	}
	atomic.StoreInt64(&failRate, int64(i))
	fmt.Fprintf(w, "fail rate set to %d%%\n", i)
}

func main() {
	rand.Seed(time.Now().UnixNano())

	// DEFAULT_FAIL_RATE lets a Deployment env-var change alone simulate a
	// "bad deploy" (new pod template -> new ReplicaSet revision -> pods that
	// start already failing), without needing to build a new image or call
	// /fail by hand after rollout. See Makefile's demo-bad-deploy target and
	// services/healer-go's rollback-on-recent-deploy logic, which this exists
	// to give something real to detect and correlate.
	if v := os.Getenv("DEFAULT_FAIL_RATE"); v != "" {
		if i, err := strconv.Atoi(v); err == nil && i >= 0 && i <= 100 {
			atomic.StoreInt64(&failRate, int64(i))
		}
	}

	// register metrics
	prometheus.MustRegister(requestsTotal)
	prometheus.MustRegister(requestDuration)

	// handlers
	http.HandleFunc("/", handler)
	http.HandleFunc("/fail", setFailure)
	// Dedicated liveness/readiness target, deliberately NOT subject to the
	// injected failure rate above - otherwise kubelet's own probe restarts
	// the pod (wiping the in-memory failRate) before the alert/healer loop
	// this app exists to demo ever gets a chance to react.
	http.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) })
	http.Handle("/metrics", promhttp.Handler()) // <- Prometheus scrape endpoint

	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}
	log.Printf("listening on :%s", port)
	log.Fatal(http.ListenAndServe(":"+port, nil))
}

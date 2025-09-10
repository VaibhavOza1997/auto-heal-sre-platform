package main

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"os"
	"time"

	//appsv1 "k8s.io/api/apps/v1"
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

func main() {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(200) })
	mux.HandleFunc("/webhook", webhook)
	addr := ":8080"
	log.Printf("healer listening on %s", addr)
	http.ListenAndServe(addr, mux)
}

func webhook(w http.ResponseWriter, r *http.Request) {
	var a Alert
	if err := json.NewDecoder(r.Body).Decode(&a); err != nil {
		http.Error(w, err.Error(), 400); return
	}
	log.Printf("received alert: status=%s count=%d", a.Status, len(a.Alerts))

	// Example remediation: scale up (or restart) target deployment
	targetNS := os.Getenv("TARGET_NAMESPACE")
	if targetNS == "" { targetNS = "default" }
	targetDeploy := os.Getenv("TARGET_DEPLOYMENT")
	if targetDeploy == "" { targetDeploy = "go-http" }

	cfg, err := rest.InClusterConfig()
	if err != nil { http.Error(w, err.Error(), 500); return }
	client, err := kubernetes.NewForConfig(cfg)
	if err != nil { http.Error(w, err.Error(), 500); return }

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// Get current replicas and “nudge” it to trigger a rollout (simple heal)
	dep, err := client.AppsV1().Deployments(targetNS).Get(ctx, targetDeploy, meta.GetOptions{})
	if err != nil { http.Error(w, err.Error(), 500); return }

	var replicas int32 = 2
	if dep.Spec.Replicas != nil { replicas = *dep.Spec.Replicas }
	alt := replicas
	if alt == replicas { alt = replicas + 1 } // flip to trigger change

	patch := *dep
	patch.Spec.Replicas = &alt
	if _, err := client.AppsV1().Deployments(targetNS).Update(ctx, &patch, meta.UpdateOptions{}); err != nil {
		http.Error(w, err.Error(), 500); return
	}
	// scale back to original
	time.Sleep(3 * time.Second)
	dep2, _ := client.AppsV1().Deployments(targetNS).Get(ctx, targetDeploy, meta.GetOptions{})
	dep2.Spec.Replicas = &replicas
	if _, err := client.AppsV1().Deployments(targetNS).Update(ctx, dep2, meta.UpdateOptions{}); err != nil {
		http.Error(w, err.Error(), 500); return
	}

	log.Printf("remediation: toggled replicas %d -> %d -> %d on %s/%s",
		replicas, alt, replicas, targetNS, targetDeploy)
	w.WriteHeader(200)
}

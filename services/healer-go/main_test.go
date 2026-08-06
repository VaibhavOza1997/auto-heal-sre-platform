package main

// Written against services/healer-go/main.go as of Stage 1/2 of
// docs/portfolio-roadmap.md. These tests were authored and reviewed in an
// environment without a Go toolchain available (no `go`, no Docker, no
// network access to the Go module proxy - verified, not assumed: see
// docs/testing-strategy.md's "before you start" check). The first thing
// any session with real Go access must do is:
//
//	go vet ./...
//	go test ./... -v
//
// and fix whatever that surfaces before trusting this file. Per
// docs/testing-strategy.md's Stage 1 meta-check, also deliberately break
// one function each (e.g. flip rollbackAllowed's `>=` to `>`, or
// authorized's ConstantTimeCompare check to always return true) and
// confirm the corresponding test fails before reverting - a test that
// stays green through a deliberate break is worse than no test.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

// -- cooldownWindow / recentDeployWindow / maxRollbacksPerHour -------------
// Pure env-var parsing with defaults. t.Setenv restores the previous value
// automatically at the end of each subtest, so these don't need manual
// cleanup or interfere with each other.

func TestCooldownWindow(t *testing.T) {
	cases := []struct {
		name string
		env  string
		want time.Duration
	}{
		{"default when unset", "", 60 * time.Second},
		{"honors COOLDOWN_SECONDS", "5", 5 * time.Second},
		{"zero is a valid explicit value", "0", 0},
		{"negative falls back to default", "-1", 60 * time.Second},
		{"non-numeric falls back to default", "not-a-number", 60 * time.Second},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if c.env == "" {
				t.Setenv("COOLDOWN_SECONDS", "")
			} else {
				t.Setenv("COOLDOWN_SECONDS", c.env)
			}
			if got := cooldownWindow(); got != c.want {
				t.Errorf("cooldownWindow() = %v, want %v", got, c.want)
			}
		})
	}
}

func TestRecentDeployWindow(t *testing.T) {
	cases := []struct {
		name string
		env  string
		want time.Duration
	}{
		{"default when unset", "", 10 * time.Minute},
		{"honors RECENT_DEPLOY_WINDOW_MINUTES", "3", 3 * time.Minute},
		{"negative falls back to default", "-1", 10 * time.Minute},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("RECENT_DEPLOY_WINDOW_MINUTES", c.env)
			if got := recentDeployWindow(); got != c.want {
				t.Errorf("recentDeployWindow() = %v, want %v", got, c.want)
			}
		})
	}
}

func TestMaxRollbacksPerHour(t *testing.T) {
	cases := []struct {
		name string
		env  string
		want int
	}{
		{"default when unset", "", 1},
		{"honors MAX_ROLLBACKS_PER_HOUR", "3", 3},
		{"zero disables rollbacks entirely, treated as valid", "0", 0},
		{"non-numeric falls back to default", "nope", 1},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("MAX_ROLLBACKS_PER_HOUR", c.env)
			if got := maxRollbacksPerHour(); got != c.want {
				t.Errorf("maxRollbacksPerHour() = %d, want %d", got, c.want)
			}
		})
	}
}

// -- rollbackAllowed --------------------------------------------------------
// White-box: reads/writes the package-level rollbackHistory map directly.
// Each subtest uses its own target string so they can't interfere with
// each other despite sharing that global state.

func TestDeliberateCIBreak(t *testing.T) {
	t.Fatal("intentional failure to verify CI goes red - see docs/ci-test-log.md")
}

func TestRollbackAllowed_DefaultCapIsOnePerHour(t *testing.T) {
	t.Setenv("MAX_ROLLBACKS_PER_HOUR", "")
	target := "default/test-target-default-cap"

	if !rollbackAllowed(target) {
		t.Fatalf("first rollback within the default cap should be allowed")
	}
	if rollbackAllowed(target) {
		t.Fatalf("second rollback within the same hour should be denied under the default cap of 1")
	}
}

func TestRollbackAllowed_HonorsConfiguredCap(t *testing.T) {
	t.Setenv("MAX_ROLLBACKS_PER_HOUR", "3")
	target := "default/test-target-custom-cap"

	for i := 1; i <= 3; i++ {
		if !rollbackAllowed(target) {
			t.Fatalf("rollback %d/3 should be allowed under cap=3", i)
		}
	}
	if rollbackAllowed(target) {
		t.Fatalf("4th rollback should be denied once cap=3 is reached")
	}
}

func TestRollbackAllowed_PrunesEntriesOlderThanOneHour(t *testing.T) {
	t.Setenv("MAX_ROLLBACKS_PER_HOUR", "")
	target := "default/test-target-pruning"

	// Seed history with a rollback from 2 hours ago - outside the 1h
	// window rollbackAllowed prunes against. Directly manipulating the
	// package-level map (white-box) rather than sleeping 2 hours.
	rollbackMu.Lock()
	rollbackHistory[target] = []time.Time{time.Now().Add(-2 * time.Hour)}
	rollbackMu.Unlock()

	if !rollbackAllowed(target) {
		t.Fatalf("a rollback older than 1h should have been pruned and not count against the cap")
	}
}

// -- alertSource --------------------------------------------------------

func TestAlertSource(t *testing.T) {
	cases := []struct {
		name string
		a    Alert
		want string
	}{
		{
			name: "detector=iforest label means ml-detector",
			a: Alert{Alerts: []struct {
				Labels      map[string]string `json:"labels"`
				Annotations map[string]string `json:"annotations"`
			}{{Labels: map[string]string{"detector": "iforest"}}}},
			want: "ml-detector",
		},
		{
			name: "no matching label means alertmanager",
			a: Alert{Alerts: []struct {
				Labels      map[string]string `json:"labels"`
				Annotations map[string]string `json:"annotations"`
			}{{Labels: map[string]string{"alertname": "HighErrorRate"}}}},
			want: "alertmanager",
		},
		{
			name: "empty alerts defaults to alertmanager",
			a:    Alert{},
			want: "alertmanager",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := alertSource(c.a); got != c.want {
				t.Errorf("alertSource() = %q, want %q", got, c.want)
			}
		})
	}
}

// -- authorized --------------------------------------------------------
// Added for Stage 2 (docs/portfolio-roadmap.md). Covers the fail-closed
// requirement explicitly: an unset WEBHOOK_TOKEN must reject everything,
// not silently accept.

func TestAuthorized(t *testing.T) {
	cases := []struct {
		name     string
		token    string // WEBHOOK_TOKEN env value
		header   string // Authorization header sent
		wantOK   bool
	}{
		{"matching bearer token accepted", "secret123", "Bearer secret123", true},
		{"missing header rejected", "secret123", "", false},
		{"wrong token rejected", "secret123", "Bearer wrong-value", false},
		{"unset WEBHOOK_TOKEN fails closed even with a plausible header", "", "Bearer anything", false},
		{
			// strings.TrimPrefix returns the original string unchanged
			// when the prefix isn't present, so a bare token (no "Bearer "
			// prefix) still matches - documented behavior, not a bug.
			"bare token without Bearer prefix also accepted", "secret123", "secret123", true,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("WEBHOOK_TOKEN", c.token)
			r := httptest.NewRequest(http.MethodPost, "/webhook", strings.NewReader("{}"))
			if c.header != "" {
				r.Header.Set("Authorization", c.header)
			}
			if got := authorized(r); got != c.wantOK {
				t.Errorf("authorized() = %v, want %v", got, c.wantOK)
			}
		})
	}
}

func TestWebhookRejectsUnauthorized(t *testing.T) {
	t.Setenv("WEBHOOK_TOKEN", "secret123")
	r := httptest.NewRequest(http.MethodPost, "/webhook", strings.NewReader(
		`{"status":"firing","alerts":[{"labels":{}}]}`))
	// Deliberately no Authorization header.
	w := httptest.NewRecorder()

	webhook(w, r)

	if w.Code != http.StatusUnauthorized {
		t.Fatalf("webhook() with no auth header = status %d, want %d", w.Code, http.StatusUnauthorized)
	}
	// Scope of this test ends here: because authorized() is checked before
	// the body is decoded or any Kubernetes client is constructed, this
	// doesn't (and doesn't need to) exercise remediation logic - that's
	// covered separately by the tests above and TestFindRevisions below.
}

// -- findRevisions --------------------------------------------------------
// Uses client-go's fake clientset so this runs against no real cluster.
// The two-parent risk this test exists for: (1) picking the wrong
// ReplicaSet as "current" (must be the highest revision annotation, not
// creation order), and (2) the ReplicaSet.CreationTimestamp bug documented
// in docs/demo-notes.md (Stage 4, bug #4) - "recent" must come from the
// Deployment's own Progressing condition, not a ReplicaSet timestamp that
// Kubernetes can leave stale on a reused ReplicaSet.

func TestFindRevisions(t *testing.T) {
	dep := &appsv1.Deployment{
		ObjectMeta: meta.ObjectMeta{
			Name:      "demo",
			Namespace: "default",
			UID:       "dep-uid-1",
		},
		Spec: appsv1.DeploymentSpec{
			Selector: &meta.LabelSelector{
				MatchLabels: map[string]string{"app": "demo"},
			},
		},
		Status: appsv1.DeploymentStatus{
			Conditions: []appsv1.DeploymentCondition{
				{
					Type:           appsv1.DeploymentProgressing,
					LastUpdateTime: meta.NewTime(time.Now().Add(-2 * time.Minute)),
				},
			},
		},
	}

	older := &appsv1.ReplicaSet{
		ObjectMeta: meta.ObjectMeta{
			Name:        "demo-rs-1",
			Namespace:   "default",
			Labels:      map[string]string{"app": "demo"},
			Annotations: map[string]string{"deployment.kubernetes.io/revision": "1"},
			OwnerReferences: []meta.OwnerReference{
				{UID: "dep-uid-1", Kind: "Deployment"},
			},
			// Deliberately old, and deliberately NOT what findRevisions
			// should use for "recent" - see the comment above the test.
			CreationTimestamp: meta.NewTime(time.Now().Add(-48 * time.Hour)),
		},
	}
	current := &appsv1.ReplicaSet{
		ObjectMeta: meta.ObjectMeta{
			Name:        "demo-rs-2",
			Namespace:   "default",
			Labels:      map[string]string{"app": "demo"},
			Annotations: map[string]string{"deployment.kubernetes.io/revision": "2"},
			OwnerReferences: []meta.OwnerReference{
				{UID: "dep-uid-1", Kind: "Deployment"},
			},
			// Also old - simulating Kubernetes reusing an existing
			// ReplicaSet object rather than creating a new one, which is
			// exactly the scenario that made CreationTimestamp unreliable
			// in the bug this test guards against.
			CreationTimestamp: meta.NewTime(time.Now().Add(-48 * time.Hour)),
		},
	}
	unowned := &appsv1.ReplicaSet{
		ObjectMeta: meta.ObjectMeta{
			Name:      "unrelated-rs",
			Namespace: "default",
			Labels:    map[string]string{"app": "demo"},
			// No OwnerReferences pointing at dep - must be excluded even
			// though its label matches the Deployment's selector.
		},
	}

	client := fake.NewSimpleClientset(older, current, unowned)

	gotCurrent, gotPrevious, recent, err := findRevisions(context.Background(), client, dep)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if gotCurrent == nil || gotCurrent.Name != "demo-rs-2" {
		t.Errorf("current = %v, want demo-rs-2 (highest revision annotation, not creation order)", gotCurrent)
	}
	if gotPrevious == nil || gotPrevious.Name != "demo-rs-1" {
		t.Errorf("previous = %v, want demo-rs-1", gotPrevious)
	}
	if !recent {
		t.Errorf("recent = false, want true: Progressing.LastUpdateTime was 2m ago (within the 10m default window), even though both ReplicaSets' CreationTimestamp is 48h old")
	}
}

func TestFindRevisions_FirstRevisionHasNoPrevious(t *testing.T) {
	dep := &appsv1.Deployment{
		ObjectMeta: meta.ObjectMeta{Name: "demo2", Namespace: "default", UID: "dep-uid-2"},
		Spec: appsv1.DeploymentSpec{
			Selector: &meta.LabelSelector{MatchLabels: map[string]string{"app": "demo2"}},
		},
	}
	only := &appsv1.ReplicaSet{
		ObjectMeta: meta.ObjectMeta{
			Name:            "demo2-rs-1",
			Namespace:       "default",
			Labels:          map[string]string{"app": "demo2"},
			Annotations:     map[string]string{"deployment.kubernetes.io/revision": "1"},
			OwnerReferences: []meta.OwnerReference{{UID: "dep-uid-2", Kind: "Deployment"}},
		},
	}
	client := fake.NewSimpleClientset(only)

	current, previous, _, err := findRevisions(context.Background(), client, dep)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if current == nil || current.Name != "demo2-rs-1" {
		t.Errorf("current = %v, want demo2-rs-1", current)
	}
	if previous != nil {
		t.Errorf("previous = %v, want nil for a Deployment on its first revision", previous)
	}
}

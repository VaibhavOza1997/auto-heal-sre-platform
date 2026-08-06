import os
import time
from datetime import datetime, timedelta, timezone

import numpy as np
import requests
from sklearn.ensemble import IsolationForest

PROM = os.getenv("PROM_URL", "http://monitoring-kube-prometheus-prometheus.monitoring.svc:9090")
HEALER = os.getenv("HEALER_URL", "http://healer.default.svc.cluster.local/webhook")
# Shared secret the healer's authorized() check expects as a Bearer token -
# see services/healer-go/main.go and the Makefile's webhook-secret target.
WEBHOOK_TOKEN = os.getenv("WEBHOOK_TOKEN", "")

def rfc3339_z(dt: datetime) -> str:
    # Prometheus API likes RFC3339; add 'Z' for UTC explicitly
    return dt.astimezone(timezone.utc).isoformat().replace("+00:00", "Z")

def prom_query_range(query, start, end, step="30s"):
    url = f"{PROM}/api/v1/query_range"
    params = {"query": query, "start": start, "end": end, "step": step}
    resp = requests.get(url, params=params, timeout=10)
    resp.raise_for_status()
    data = resp.json().get("data", {}).get("result", [])
    if not data:
        return []
    return [float(v[1]) for v in data[0]["values"]]

def is_anomalous(rate: np.ndarray) -> bool:
    """Fits an IsolationForest over `rate` (1D array of error-rate samples)
    and reports whether the *last* point is anomalous. Pulled out of main()'s
    loop as its own function specifically so it's unit-testable without a
    live Prometheus - see services/detector-py/test_app.py and
    docs/portfolio-roadmap.md Stage 1.

    contamination=0.1 and random_state=42 are kept as literal defaults, not
    made configurable, deliberately: this is a demo detector, not a tuned
    production model, and exposing more knobs here would be complexity with
    no consumer, contrary to this project's KISS stance (see
    docs/portfolio-roadmap.md's Engineering Principles).
    """
    if rate.size == 0:
        return False
    X = rate.reshape(-1, 1)
    model = IsolationForest(contamination=0.1, random_state=42).fit(X)
    pred = model.predict(X)[-1]  # -1 = anomaly
    return bool(pred == -1)

def main():
    print("[detector] starting… PROM=", PROM, "HEALER=", HEALER, flush=True)
    while True:
        try:
            end_dt = datetime.now(timezone.utc)
            start_dt = end_dt - timedelta(minutes=15)
            start = rfc3339_z(start_dt)
            end = rfc3339_z(end_dt)

            # job="go-http" (from the ServiceMonitor's own name), not app=.
            # ServiceMonitor scraping only ever adds a job label automatically;
            # an app label would require explicit targetLabels, which this
            # ServiceMonitor doesn't set. Filtering on app= here silently
            # matched nothing and starved the detector of data (see
            # docs/demo-notes.md, bug #1).
            q_err = 'sum(rate(http_requests_total{job="go-http",status=~"5.."}[1m]))'
            q_all = 'sum(rate(http_requests_total{job="go-http"}[1m]))'

            err = np.array(prom_query_range(q_err, start, end))
            allr = np.array(prom_query_range(q_all, start, end))

            if len(err) == 0 or len(allr) == 0:
                print("[detector] no series yet (err_len=", len(err), "all_len=", len(allr), ")", flush=True)
                time.sleep(15); continue

            rate = np.divide(err, np.maximum(allr, 1e-9))
            curr_rate = float(rate[-1])
            anomaly = is_anomalous(rate)

            print(f"[detector] samples={len(rate)} curr_err_rate={curr_rate:.3%} pred={'ANOMALY' if anomaly else 'normal'}", flush=True)

            if anomaly:
                payload = {"status": "firing",
                           "alerts": [{"labels": {"detector": "iforest"},
                                       "annotations": {"metric": "error_rate",
                                                       "value": f"{curr_rate:.5f}"}}]}
                try:
                    headers = {"Authorization": f"Bearer {WEBHOOK_TOKEN}"}
                    r = requests.post(HEALER, json=payload, headers=headers, timeout=5)
                    print("[detector] posted to healer:", r.status_code, flush=True)
                except Exception as post_err:
                    print("[detector] healer post failed:", post_err, flush=True)
        except Exception as e:
            print("[detector] loop error:", e, flush=True)

        time.sleep(30)

if __name__ == "__main__":
    main()

"""Unit tests for services/detector-py/app.py (Stage 1, docs/portfolio-roadmap.md).

Run with: pytest services/detector-py/test_app.py -v
(from a virtualenv with services/detector-py/requirements.txt installed)

Unlike the Go tests in services/healer-go/main_test.go, these were actually
executed in the environment that authored them - Python, pip, and PyPI were
reachable, Go and Docker were not (see docs/testing-strategy.md). Real
pass/fail output for this file is recorded in the implementation summary,
not just asserted.
"""
import numpy as np
import pytest
import requests

import app


def test_rfc3339_z_formats_utc_with_trailing_z():
    import datetime as dt
    d = dt.datetime(2026, 8, 6, 12, 30, 0, tzinfo=dt.timezone.utc)
    assert app.rfc3339_z(d) == "2026-08-06T12:30:00Z"


def test_rfc3339_z_converts_non_utc_to_utc():
    import datetime as dt
    # UTC-5 -> should shift +5h when normalized to UTC.
    tz = dt.timezone(dt.timedelta(hours=-5))
    d = dt.datetime(2026, 8, 6, 7, 0, 0, tzinfo=tz)
    assert app.rfc3339_z(d) == "2026-08-06T12:00:00Z"


class _FakeResponse:
    def __init__(self, payload, status=200):
        self._payload = payload
        self.status_code = status

    def raise_for_status(self):
        if self.status_code >= 400:
            raise requests.HTTPError(f"status {self.status_code}")

    def json(self):
        return self._payload


def test_prom_query_range_parses_values(monkeypatch):
    payload = {
        "data": {
            "result": [
                {"values": [[1690000000, "0.01"], [1690000030, "0.02"]]}
            ]
        }
    }

    def fake_get(url, params=None, timeout=None):
        assert "query_range" in url
        assert params["query"] == "up"
        return _FakeResponse(payload)

    monkeypatch.setattr(app.requests, "get", fake_get)
    result = app.prom_query_range("up", "start", "end")
    assert result == [0.01, 0.02]


def test_prom_query_range_returns_empty_list_when_no_series(monkeypatch):
    payload = {"data": {"result": []}}
    monkeypatch.setattr(app.requests, "get", lambda *a, **k: _FakeResponse(payload))
    assert app.prom_query_range("up", "start", "end") == []


def test_prom_query_range_raises_on_http_error(monkeypatch):
    monkeypatch.setattr(
        app.requests, "get", lambda *a, **k: _FakeResponse({}, status=500)
    )
    with pytest.raises(requests.HTTPError):
        app.prom_query_range("up", "start", "end")


# -- is_anomalous ------------------------------------------------------
# The function under test fits a fresh IsolationForest per call - these are
# real model fits, not mocked, deliberately, since the point of this test is
# to catch a broken refactor of the actual scoring path, not just that a
# function was called.

def test_is_anomalous_empty_array_is_false():
    assert app.is_anomalous(np.array([])) is False


def test_is_anomalous_flat_series_has_no_anomaly():
    # 30 identical low-error-rate samples: nothing to isolate, the last
    # point should not be flagged.
    rate = np.full(30, 0.01)
    assert app.is_anomalous(rate) is False


def test_is_anomalous_flags_a_clear_spike_at_the_end():
    # 29 samples at a stable low rate, then one clear outlier as the most
    # recent sample - this is the shape a real error-rate spike produces.
    rate = np.array([0.01] * 29 + [0.95])
    assert app.is_anomalous(rate) is True


def test_is_anomalous_does_not_flag_a_spike_that_already_recovered():
    # The spike is in the middle of the window, not the last point - the
    # function only reports on the *latest* sample, matching main()'s use
    # of it (act on current state, not history).
    rate = np.array([0.01] * 14 + [0.95] + [0.01] * 15)
    assert app.is_anomalous(rate) is False

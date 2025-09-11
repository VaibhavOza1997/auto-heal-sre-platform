FROM python:3.11-slim
WORKDIR /app
COPY requirements.txt .
RUN pip install --no-cache-dir -r requirements.txt
COPY app.py .
ENV PROM_URL=http://monitoring-kube-prometheus-prometheus.monitoring.svc:9090
ENV HEALER_URL=http://healer.default.svc.cluster.local/webhook
CMD ["python","app.py"]

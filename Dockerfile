# The lab in a container: the workbench and its API on the embedded SQLite store, no auth (one machine only).
# Build from the core/ directory: docker build -t ontosvc-lab core/
# The production image is platform/deploy/images/app.Dockerfile.
FROM python:3.12-slim
WORKDIR /app
COPY pyproject.toml ./
COPY src ./src
RUN pip install --no-cache-dir ".[claude]"
ENV ONTOSVC_DATABASE_URL=sqlite:////data/ontosvc.db
VOLUME /data
EXPOSE 8000
CMD ["ontosvc", "lab", "--host", "0.0.0.0", "--port", "8000"]

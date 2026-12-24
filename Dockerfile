# syntax=docker/dockerfile:1.7
# Argus core for one machine: the argus binary with the workbench built in. It needs Postgres and OpenSearch
# (docker-compose.yml starts both). Sign in as admin with the password admin.
#
#   docker build -t argus-core .
# Behind a TLS-intercepting proxy, pass its CA as a build secret, no layer keeps it:
#   docker build --secret id=ca,src=ca-bundle.crt -t argus-core .
#
# The production image is deploy/images/app.Dockerfile in argus-platform.
ARG GO_IMAGE=mirror.gcr.io/library/golang:1.26.12-trixie
ARG RUNTIME_IMAGE=gcr.io/distroless/static-debian12:nonroot

FROM ${GO_IMAGE} AS build
ARG VERSION=dev
ENV CGO_ENABLED=0 GOTOOLCHAIN=local GOFLAGS=-mod=readonly
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=secret,id=ca,required=false --mount=type=cache,target=/go/pkg/mod \
    if [ -s /run/secrets/ca ]; then export SSL_CERT_FILE=/run/secrets/ca GIT_SSL_CAINFO=/run/secrets/ca; fi; \
    go mod download
COPY cmd cmd
COPY contracts contracts
COPY docs docs
COPY gen gen
COPY internal internal
COPY ports ports
COPY prompts prompts
COPY benchmarks benchmarks
COPY server server
COPY workbench workbench
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /out/argus ./cmd/argus && mkdir -p /out/data

FROM ${RUNTIME_IMAGE}
WORKDIR /app
COPY --from=build /out/argus /usr/local/bin/argus
COPY --from=build --chown=65532:65532 /out/data /data
COPY benchmarks/gold benchmarks/gold
COPY <<YAML argus.yaml
addr: ":8080"
files: /data/files
vocabularies: /data/vocab
YAML
VOLUME /data
EXPOSE 8080
USER 65532:65532
ENTRYPOINT ["/usr/local/bin/argus"]
CMD ["serve"]

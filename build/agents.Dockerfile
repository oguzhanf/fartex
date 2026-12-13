# Stages: testsrc, test, dbtest, build, runtime.
#
# Build the runtime image with:
#   docker build -f build/agents.Dockerfile --target runtime -t fartex-agents:dev .
#
# The runtime image holds the fartex-agents program and its licences. The service
# has no route out and holds no model credential: it reaches the model only
# through the gateway. Database tests need a real PostgreSQL 17; see the header of
# build/api.Dockerfile. Use the dbtest stage.

# golang:1.26.12-bookworm, held by the digest of its multi-platform index.
FROM golang:1.26.12-bookworm@sha256:3b99e9aac875be108f84977411858dff8155b1ee26f154a4c025139f7b3353ff AS testsrc
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .

FROM testsrc AS test
RUN go vet ./cmd/fartex-agents/... ./internal/agents/... ./internal/procsec/... ./internal/ledger/... \
 && go test ./cmd/fartex-agents/... ./internal/agents/... ./internal/procsec/... ./internal/ledger/...

# Run with a PostgreSQL 17 reachable, as described in build/api.Dockerfile.
FROM testsrc AS dbtest
CMD ["go", "test", "./cmd/fartex-agents/...", "./internal/agents/...", "./internal/ledger/...", "-count=1", "-p", "1"]

# Built from the sources alone, not from the test stage.
FROM testsrc AS build
ARG VERSION=dev
ARG GOTAGS=
RUN CGO_ENABLED=0 go build -trimpath -tags "${GOTAGS}" \
    -ldflags "-s -w -X github.com/oguzhanf/fartex/internal/version.Version=${VERSION}" \
    -o /out/fartex-agents ./cmd/fartex-agents
RUN find third_party/go-licenses -type d -exec chmod 0755 {} + \
 && find third_party/go-licenses -type f -exec chmod 0644 {} +

FROM scratch AS runtime
WORKDIR /app
COPY --from=build /out/fartex-agents /app/fartex-agents
COPY --chmod=0644 LICENSE NOTICE /licenses/
COPY --from=build /src/third_party/go-licenses/ /licenses/go-licenses/
COPY --from=build /usr/local/go/LICENSE /licenses/go/LICENSE
USER 65532:65532
ENTRYPOINT ["/app/fartex-agents"]

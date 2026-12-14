# Build from the repository root in the private engine.
FROM golang:1.26.12-bookworm@sha256:3b99e9aac875be108f84977411858dff8155b1ee26f154a4c025139f7b3353ff AS checker
WORKDIR /src
COPY go.mod ./
COPY internal/analysis/ internal/analysis/
COPY scripts/test/m3/check/ scripts/test/m3/check/
RUN GOMAXPROCS=2 GOGC=50 CGO_ENABLED=0 GOPROXY=off go build -p 1 -o /check ./scripts/test/m3/check

FROM node:22.16.0-bookworm-slim
COPY --from=checker /check /check
COPY scripts/test/m3/*.mjs scripts/test/m3/ground-truth.schema.json /tests/
WORKDIR /tests

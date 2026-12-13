# Test-only amd64 driver. Build from a reviewed source snapshot.
ARG GO_BUILDER=golang:1.26.12-bookworm@sha256:3b99e9aac875be108f84977411858dff8155b1ee26f154a4c025139f7b3353ff
FROM ${GO_BUILDER} AS tests
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY internal ./internal
RUN CGO_ENABLED=0 go test -c -o /kind-tests ./internal/collector/brokered/kubernetes

FROM docker:29.10.2-dind@sha256:4dda1d83098d4c558ba4699e172b396c85b8c1f93e2f7bd8ad58ab266d902b34
ARG KIND_URL=https://github.com/kubernetes-sigs/kind/releases/download/v0.33.0/kind-linux-amd64
RUN wget -q -O /usr/local/bin/kind "$KIND_URL" \
    && echo 'aee6151561422756b764a4ae28e7f44cda5af5a9eead3cc9985112b1de8d8e0d  /usr/local/bin/kind' | sha256sum -c - \
    && chmod 0755 /usr/local/bin/kind
WORKDIR /src
COPY --from=tests /kind-tests /usr/local/bin/fxm2k-kind-tests
COPY scripts/test/m2/kind scripts/test/m2/kind
ENTRYPOINT []
CMD ["sh", "scripts/test/m2/kind/run.sh"]

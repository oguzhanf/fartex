# Stages: testsrc, test, build, runtime.
#
# Build the runtime image with:
#   docker build -f build/gateway.Dockerfile --target runtime -t fartex-gateway:dev .
#
# The runtime image holds the fartex-gateway program and the CA certificates it
# needs to reach a model provider over https, along with its licences.
#
# The release image is built WITHOUT any build tag. The fake provider that tests
# and the exit check use is linked in only with the tag fartex_fake:
#
#   docker build -f build/gateway.Dockerfile --build-arg GOTAGS=fartex_fake --target runtime -t fartex-gateway:m5 .
#
# Never ship an image built with that tag. The production gateway refuses a fake
# script even when one is set in its environment.

# golang:1.26.12-bookworm, held by the digest of its multi-platform index.
FROM golang:1.26.12-bookworm@sha256:3b99e9aac875be108f84977411858dff8155b1ee26f154a4c025139f7b3353ff AS testsrc
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .

FROM testsrc AS test
RUN go vet ./cmd/fartex-gateway/... ./internal/gateway/... ./internal/procsec/... \
 && go test ./cmd/fartex-gateway/... ./internal/gateway/... ./internal/procsec/... \
 && go test -tags fartex_fake ./cmd/fartex-gateway/... ./internal/gateway/...

# Built from the sources alone, not from the test stage.
FROM testsrc AS build
ARG VERSION=dev
ARG GOTAGS=
RUN CGO_ENABLED=0 go build -trimpath -tags "${GOTAGS}" \
    -ldflags "-s -w -X github.com/oguzhanf/fartex/internal/version.Version=${VERSION}" \
    -o /out/fartex-gateway ./cmd/fartex-gateway
RUN find third_party/go-licenses -type d -exec chmod 0755 {} + \
 && find third_party/go-licenses -type f -exec chmod 0644 {} +

FROM scratch AS runtime
WORKDIR /app
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=build /out/fartex-gateway /app/fartex-gateway
COPY --chmod=0644 LICENSE NOTICE /licenses/
COPY --from=build /src/third_party/go-licenses/ /licenses/go-licenses/
COPY --from=build /usr/local/go/LICENSE /licenses/go/LICENSE
USER 65532:65532
ENTRYPOINT ["/app/fartex-gateway"]

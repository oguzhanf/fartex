# golang:1.26.12-bookworm, held by the digest of its multi-platform index.
FROM --platform=$BUILDPLATFORM golang:1.26.12-bookworm@sha256:3b99e9aac875be108f84977411858dff8155b1ee26f154a4c025139f7b3353ff AS source
WORKDIR /src
COPY go.mod go.sum ./
COPY cmd/fartex ./cmd/fartex
COPY internal/auth ./internal/auth
COPY internal/evidence ./internal/evidence
COPY internal/launcher ./internal/launcher
COPY internal/reach ./internal/reach
COPY internal/release ./internal/release
COPY internal/safetext ./internal/safetext
COPY internal/version ./internal/version
COPY deploy ./deploy
# The tests read the Dockerfiles to check that the base images are pinned.
COPY build ./build

FROM source AS test
RUN go vet ./cmd/fartex/... ./internal/launcher/... ./internal/release/... ./deploy/...
RUN go test ./cmd/fartex/... ./internal/launcher/... ./internal/release/... ./deploy/...

# The five launchers. For a release, the image digests, the registry and the
# checksums of the offline bundles are compiled in. The build is repeatable:
# the same sources and the same arguments give the same bytes.
FROM source AS build
ARG FARTEX_VERSION=dev
ARG FARTEX_REGISTRY=
ARG FARTEX_IMAGE_DIGESTS=
ARG FARTEX_BUNDLE_SUMS=
ENV CGO_ENABLED=0
RUN set -eu; \
    mkdir -p /out; \
    for target in windows/amd64 linux/amd64 linux/arm64 darwin/arm64 darwin/amd64; do \
      os="${target%/*}"; \
      arch="${target#*/}"; \
      output="/out/fartex-${os}-${arch}"; \
      if [ "$os" = windows ]; then output="${output}.exe"; fi; \
      GOOS="$os" GOARCH="$arch" go build -trimpath -buildvcs=false \
        -ldflags "-s -w -buildid= \
          -X github.com/oguzhanf/fartex/internal/version.Version=${FARTEX_VERSION} \
          -X github.com/oguzhanf/fartex/internal/version.Registry=${FARTEX_REGISTRY} \
          -X github.com/oguzhanf/fartex/internal/version.ImageDigests=${FARTEX_IMAGE_DIGESTS} \
          -X github.com/oguzhanf/fartex/internal/version.BundleSums=${FARTEX_BUNDLE_SUMS}" \
        -o "$output" ./cmd/fartex; \
      chmod 0755 "$output"; \
    done

# A launcher that has the test hooks of the install journal. It is for failure
# tests only and is never part of a release.
FROM source AS testbin
ARG FARTEX_VERSION=dev
ARG FARTEX_REGISTRY=
ARG FARTEX_IMAGE_DIGESTS=
ARG FARTEX_BUNDLE_SUMS=
ENV CGO_ENABLED=0
RUN mkdir -p /out && GOOS=linux GOARCH=amd64 go build -trimpath -buildvcs=false -tags fartextest \
    -ldflags "-s -w -buildid= \
      -X github.com/oguzhanf/fartex/internal/version.Version=${FARTEX_VERSION} \
      -X github.com/oguzhanf/fartex/internal/version.Registry=${FARTEX_REGISTRY} \
      -X github.com/oguzhanf/fartex/internal/version.ImageDigests=${FARTEX_IMAGE_DIGESTS} \
      -X github.com/oguzhanf/fartex/internal/version.BundleSums=${FARTEX_BUNDLE_SUMS}" \
    -o /out/fartex-linux-amd64-fartextest ./cmd/fartex \
 && chmod 0755 /out/fartex-linux-amd64-fartextest

FROM scratch AS export
COPY --from=build /out/ /

FROM scratch AS exporttest
COPY --from=testbin /out/ /

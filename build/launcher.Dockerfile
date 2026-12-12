FROM --platform=$BUILDPLATFORM golang:1.25.5-bookworm AS source
WORKDIR /src
COPY go.mod go.sum ./
COPY cmd/fartex ./cmd/fartex
COPY internal/launcher ./internal/launcher
COPY internal/version ./internal/version
COPY deploy ./deploy

FROM source AS test
RUN go vet ./cmd/fartex/... ./internal/launcher/... ./deploy/...
RUN go test ./cmd/fartex/... ./internal/launcher/... ./deploy/...

FROM source AS build
ARG FARTEX_VERSION=dev
ENV CGO_ENABLED=0
RUN set -eu; \
    mkdir -p /out; \
    for target in windows/amd64 linux/amd64 linux/arm64 darwin/arm64 darwin/amd64; do \
      os="${target%/*}"; \
      arch="${target#*/}"; \
      output="/out/fartex-${os}-${arch}"; \
      if [ "$os" = windows ]; then output="${output}.exe"; fi; \
      GOOS="$os" GOARCH="$arch" go build -trimpath \
        -ldflags "-X github.com/oguzhanf/fartex/internal/version.Version=${FARTEX_VERSION}" \
        -o "$output" ./cmd/fartex; \
    done

FROM scratch AS export
COPY --from=build /out/ /

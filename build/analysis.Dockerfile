# Match the pinned Linux amd64 Chainsaw decoder from build/detect.Dockerfile.
ARG CHAINSAW_URL=https://github.com/WithSecureOpenSource/chainsaw/releases/download/v2.18.1/chainsaw_x86_64-unknown-linux-gnu.tar.gz
ARG CHAINSAW_SHA256=903c993dcf43455992863437b0215e6d79a7746d6a362c50401ed3373073f901

FROM golang:1.26.12-bookworm@sha256:3b99e9aac875be108f84977411858dff8155b1ee26f154a4c025139f7b3353ff AS build
ARG CHAINSAW_URL
ARG CHAINSAW_SHA256
ENV CGO_ENABLED=0 GOMAXPROCS=2 GOGC=50
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd/fartex-analysis/ cmd/fartex-analysis/
COPY internal/ internal/
RUN go build -p 2 -mod=readonly -trimpath -buildvcs=false -o /out/fartex-analysis ./cmd/fartex-analysis
ADD --checksum=sha256:${CHAINSAW_SHA256} ${CHAINSAW_URL} /native/chainsaw.tar.gz
COPY deploy/detect/SOURCE-OFFER.txt /native/SOURCE-OFFER.txt
COPY third_party/go-licenses/ /out/licenses/go-licenses/
RUN set -eu; \
    test "$(uname -m)" = x86_64; \
    tar -xzf /native/chainsaw.tar.gz -C /native; \
    install -m0555 /native/chainsaw/chainsaw /out/chainsaw; \
    install -Dm0444 /native/chainsaw/LICENCE /out/licenses/chainsaw/LICENCE; \
    awk '/^Sigma rules$/{exit} {print}' /native/SOURCE-OFFER.txt > /out/licenses/chainsaw/SOURCE-OFFER.txt; \
    mkdir -p /out/dirs/data/lake /out/dirs/data/evidence /out/dirs/scratch; \
    chmod 0700 /out/dirs/data/lake /out/dirs/scratch; \
    find /out/licenses -type d -exec chmod 0755 {} +; \
    find /out/licenses -type f -exec chmod 0644 {} +

# Includes the same pinned Debian 12 loader and C runtime as the legacy decoder.
FROM gcr.io/distroless/cc-debian12:nonroot@sha256:9dac0a79194e45a7da0158a9c6da57b217585af0786db3845d1f0ec1a0dd182f AS runtime
WORKDIR /app
COPY --from=build --chmod=0555 /out/fartex-analysis /out/chainsaw /app/
COPY --from=build /out/licenses/ /licenses/
COPY --from=build --chmod=0644 /usr/local/go/LICENSE /licenses/go/LICENSE
COPY --chmod=0644 LICENSE NOTICE /licenses/
COPY --from=build --chown=65532:65532 /out/dirs/ /
USER 65532:65532
ENTRYPOINT ["/app/fartex-analysis"]

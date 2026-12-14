# The worker runtime includes the embedded broker and the fixed source adapters.
FROM golang:1.26.12-bookworm@sha256:3b99e9aac875be108f84977411858dff8155b1ee26f154a4c025139f7b3353ff AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN mkdir -p -m 0700 /out/data/broker /out/data/collected /out/data/collected/sha256 /out/data/restricted \
 && CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o /out/fartex-connectors ./cmd/fartex-connectors
RUN find third_party/go-licenses -type d -exec chmod 0755 {} + \
 && find third_party/go-licenses -type f -exec chmod 0644 {} +

FROM scratch AS runtime
WORKDIR /app
COPY --from=build /out/fartex-connectors /app/fartex-connectors
COPY --from=build --chown=65532:65532 /out/data /data
COPY --chmod=0644 LICENSE NOTICE /licenses/
COPY --from=build /src/third_party/go-licenses/ /licenses/go-licenses/
COPY --from=build /usr/local/go/LICENSE /licenses/go/LICENSE
USER 65532:65532
ENTRYPOINT ["/app/fartex-connectors"]

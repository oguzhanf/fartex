# Stages: velociraptor, testsrc, test, build, runtime.
#
# Build the runtime image with:
#   docker build -f build/collector.Dockerfile --target runtime -t fartex-collector:dev .
#
# The runtime image holds the fartex-collector program and the unmodified
# velociraptor binary, copied from the pinned official image. Velociraptor is
# licensed under the AGPL-3.0; its licence and a source offer are under
# /licenses, and the licences of the triage artifact are under /licenses/triage.
#
# Database tests need a real PostgreSQL 17; see the header of build/api.Dockerfile.
# The test stage here runs the same tests without a database (they skip).

ARG VELOCIRAPTOR_IMAGE=ghcr.io/velocidex/velociraptor-server:0.77.4@sha256:cc6b012eadea16d21b9e3ab9cc13dad81396f66be4e344aad3fe8efd53b20756
FROM ${VELOCIRAPTOR_IMAGE} AS velociraptor

# golang:1.26.12-bookworm, held by the digest of its multi-platform index.
FROM golang:1.26.12-bookworm@sha256:3b99e9aac875be108f84977411858dff8155b1ee26f154a4c025139f7b3353ff AS testsrc
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .

FROM testsrc AS test
RUN go vet ./cmd/fartex-collector/... ./internal/collector/... ./internal/ledger/... ./internal/evidence/... ./deploy/collector/... \
 && go test ./cmd/fartex-collector/... ./internal/collector/... ./internal/ledger/... ./internal/evidence/... ./deploy/collector/...

# Built from the sources alone, not from the test stage: a release image is not a
# by-product of a test run. Run the test stage when you want the tests.
FROM testsrc AS build
ARG VERSION=dev
ARG GOTAGS=
RUN mkdir -p /out/dirs/vr-config /out/dirs/vr-data /out/dirs/vr-keys /out/dirs/vr-client /out/dirs/data/evidence /out/dirs/tmp \
 && chmod 1777 /out/dirs/tmp \
 && CGO_ENABLED=0 go build -trimpath -tags "${GOTAGS}" \
    -ldflags "-s -w -X github.com/oguzhanf/fartex/internal/version.Version=${VERSION}" \
    -o /out/fartex-collector ./cmd/fartex-collector
RUN find third_party/go-licenses deploy/collector/licenses -type d -exec chmod 0755 {} + \
 && find third_party/go-licenses deploy/collector/licenses -type f -exec chmod 0644 {} +

FROM scratch AS runtime
WORKDIR /app
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=build /out/fartex-collector /app/fartex-collector
COPY --from=velociraptor /bin/velociraptor /usr/local/bin/velociraptor
COPY --chmod=0644 LICENSE NOTICE /licenses/
COPY --from=build /src/third_party/go-licenses/ /licenses/go-licenses/
COPY --from=build /usr/local/go/LICENSE /licenses/go/LICENSE
COPY --from=build /src/deploy/collector/licenses/ /licenses/
COPY --chmod=0644 deploy/collector/artifacts/LICENSE-KapeFiles.txt deploy/collector/artifacts/LICENSE-velociraptor-triage-collector.txt deploy/collector/artifacts/SOURCE.txt /licenses/triage/
# These directories are created here and owned by the runtime user. Docker copies
# the ownership into a new named volume on first use, so the non-root user can
# write to a fresh volume.
COPY --from=build --chown=65532:65532 /out/dirs/ /
USER 65532:65532
ENTRYPOINT ["/app/fartex-collector"]

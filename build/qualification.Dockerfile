# Synthetic fixtures only. Never mount a host engine socket.
ARG LANE_BASE=shell
ARG GO_BASE=golang:1.26.12-bookworm@sha256:3b99e9aac875be108f84977411858dff8155b1ee26f154a4c025139f7b3353ff
ARG SHELL_BASE=debian:bookworm-slim@sha256:e67eeead736ff7bbe258ef088bff683635c561b1fcfefad0806c1df4ab49ce0e

FROM ${GO_BASE} AS test
WORKDIR /src
ENV GOGC=50 GOMAXPROCS=2 GOTOOLCHAIN=local
RUN test "$(go env GOVERSION)" = go1.26.12
COPY go.mod go.sum ./
# The default copies just go.mod. Offline builds stage a Go cache/download tree.
ARG GO_PROXY_DIR=go.mod
COPY ${GO_PROXY_DIR} /gomodproxy/
RUN if [ "$GO_PROXY_DIR" = go.mod ]; then go mod download; \
    else go env -w GOPROXY=file:///gomodproxy && test "$(go env GOPROXY)" = file:///gomodproxy; fi
COPY cmd/ ./cmd/
COPY internal/ ./internal/
COPY deploy/collector/ ./deploy/collector/
COPY deploy/compose/ ./deploy/compose/
COPY deploy/detect/ ./deploy/detect/
COPY scripts/release/*.go ./scripts/release/
COPY docs/decisions/S4-licence-register.md ./docs/decisions/
COPY build/api.Dockerfile ./build/
COPY scripts/test/m2/custody/*.go ./scripts/test/m2/custody/
COPY scripts/test/m3/check/*.go ./scripts/test/m3/check/
COPY web/portal/src/hostile-codepoints.json ./web/portal/src/
COPY scripts/test/m9/ ./scripts/test/m9/
RUN chmod 0555 scripts/test/m9/*.sh

FROM test AS fixtures
RUN mkdir -p /out/tmp && chmod 1777 /out/tmp && CGO_ENABLED=0 go test -p 1 -c -o /out/fixtures ./internal/qualification/m9

FROM ${SHELL_BASE} AS shell
FROM shell AS controller
WORKDIR /src/internal/qualification/m9
COPY --from=fixtures /out/fixtures /tests/fixtures
COPY --from=fixtures /src/scripts/test/m9/failure-drills.sh /tests/failure-drills.sh
COPY --from=fixtures /src/scripts/test/m9/require-pass.sh /tests/require-pass.sh
COPY --from=fixtures /src/scripts/test/m9/fixtures/drills.json /src/scripts/test/m9/fixtures/
USER 65532:65532
CMD ["/tests/fixtures", "-test.run=^TestM9ScoreSeparatesClocksGapsAndSafety$"]

# Use --target private-lane --build-arg LANE_BASE=fxm9-lane:dev with the
# reviewed local M1e image and pass one drill ID at runtime. The default shell
# lets legacy builders traverse this stage without a private engine image.
FROM ${LANE_BASE} AS private-lane
WORKDIR /src
COPY --from=fixtures /out/fixtures /tests/fixtures
COPY scripts/test/m2/ scripts/test/m2/
COPY scripts/test/m9/ scripts/test/m9/
ENTRYPOINT ["/bin/sh", "/src/scripts/test/m9/failure-drills.sh"]

# Only the Go boundary fixture runs here. API and browser checks run separately.
FROM scratch AS go-boundary-fixture
WORKDIR /src/internal/qualification/m9
COPY --from=fixtures --chown=65532:65532 /out/ /tests/
ENV TMPDIR=/tests/tmp
COPY --from=fixtures /src/scripts/test/m9/fixtures/hostile/manifest.json /src/scripts/test/m9/fixtures/hostile/
COPY --from=fixtures /src/web/portal/src/hostile-codepoints.json /src/web/portal/src/
USER 65532:65532
ENTRYPOINT ["/tests/fixtures", "-test.v", "-test.run=^TestM9HostileInputStaysInertAcrossStages$"]

# Synthetic fixtures only. No live controller, engine socket or browser runtime.
FROM golang:1.26.12-bookworm@sha256:3b99e9aac875be108f84977411858dff8155b1ee26f154a4c025139f7b3353ff AS test
WORKDIR /src
ENV GOGC=50 GOMAXPROCS=2
COPY go.mod go.sum ./
RUN go mod download
COPY cmd/ ./cmd/
COPY internal/ ./internal/
COPY deploy/collector/ ./deploy/collector/
COPY deploy/compose/ ./deploy/compose/
COPY deploy/detect/ ./deploy/detect/
COPY scripts/release/*.go ./scripts/release/
COPY scripts/test/m2/custody/*.go ./scripts/test/m2/custody/
COPY scripts/test/m3/check/*.go ./scripts/test/m3/check/
COPY web/portal/src/hostile-codepoints.json ./web/portal/src/
COPY scripts/test/m9/ ./scripts/test/m9/
RUN chmod 0555 scripts/test/m9/*.sh

FROM test AS fixtures
RUN mkdir -p /out/tmp && chmod 1777 /out/tmp && CGO_ENABLED=0 go test -p 1 -c -o /out/fixtures ./internal/qualification/m9

FROM scratch AS controller
WORKDIR /src/internal/qualification/m9
COPY --from=fixtures /out/fixtures /tests/fixtures
USER 65532:65532
ENTRYPOINT ["/tests/fixtures", "-test.run=^TestM9ScoreSeparatesClocksGapsAndSafety$"]

# Only the Go boundary fixture runs here. Browser assertions require a separate runner.
FROM scratch AS browser-test
WORKDIR /src/internal/qualification/m9
COPY --from=fixtures --chown=65532:65532 /out/ /tests/
ENV TMPDIR=/tests/tmp
COPY --from=fixtures /src/scripts/test/m9/fixtures/hostile/manifest.json /src/scripts/test/m9/fixtures/hostile/
COPY --from=fixtures /src/web/portal/src/hostile-codepoints.json /src/web/portal/src/
USER 65532:65532
ENTRYPOINT ["/tests/fixtures", "-test.v", "-test.run=^TestM9HostileInputStaysInertAcrossStages$"]

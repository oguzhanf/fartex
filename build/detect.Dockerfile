# Stages: fetch, source-check, samples, testsrc, m3-testenv, testenv, test, dbtest, build, runtime.
#
# Build the runtime image with:
#   docker build -f build/detect.Dockerfile --target runtime -t fartex-detect:dev .
#
# The runtime image holds the fartex-detect program, the unmodified Chainsaw
# binary and its own sigma mapping, and the SigmaHQ rules under rules/windows.
# Chainsaw is licensed under the GPL-3.0 and the rules under the Detection Rule
# License 1.1. Both licence texts and a source offer are under /licenses and
# /app/SOURCE-OFFER.txt.
#
# Everything that is downloaded has its SHA-256 written here and checked by the
# build (ADD --checksum). deploy/detect/ruleset.json holds the same pins, and a
# test fails when the two differ.
#
# The test stage runs the unit tests and, with the real Chainsaw binary and the
# pinned public sample logs, the integration test. Database tests need a real
# PostgreSQL 17; see the header of build/api.Dockerfile. Use the dbtest stage.
#
# The Chainsaw build used here is the linux x86_64 GNU build. It needs glibc, so
# the runtime base is distroless cc (glibc, libgcc, no shell, non-root user).

ARG CHAINSAW_VERSION=2.18.1
ARG CHAINSAW_URL=https://github.com/WithSecureOpenSource/chainsaw/releases/download/v2.18.1/chainsaw_x86_64-unknown-linux-gnu.tar.gz
ARG CHAINSAW_SHA256=903c993dcf43455992863437b0215e6d79a7746d6a362c50401ed3373073f901
ARG CHAINSAW_SOURCE_URL=https://github.com/WithSecureOpenSource/chainsaw/archive/refs/tags/v2.18.1.tar.gz
ARG CHAINSAW_SOURCE_SHA256=68b9abf1037ab0460554cfc3fa1d2d79505204fa2fea2b2b0547e39d5a99603e
ARG SIGMA_COMMIT=552f3fee420ef232a8e5790c4fae591847e32347
ARG SIGMA_URL=https://github.com/SigmaHQ/sigma/releases/download/r2026-07-01/sigma_all_rules.zip
ARG SIGMA_SHA256=5725c91b5813587ad6a4b0b8e0233fa44348b1595f818d8b7fd39d6033385085
ARG SIGMA_LICENSE_URL=https://raw.githubusercontent.com/SigmaHQ/sigma/552f3fee420ef232a8e5790c4fae591847e32347/LICENSE
ARG SIGMA_LICENSE_SHA256=4213ed7e21d9435b0aa0aa7d11016e6ab3e4664fa71738ff507306fadce79597
ARG DRL_URL=https://raw.githubusercontent.com/SigmaHQ/Detection-Rule-License/bcbdc605172d00390572cd774ba395ec9e975dfc/LICENSE.Detection.Rules.md
ARG DRL_SHA256=d5f4c36a0528e01cfdd9e4fc60879201d3af49b41c520200643d321fe53da5f9

# Public sample logs for the integration test, fetched by pinned commit and hash.
# They are not committed: some of them come from a repository under the GPL-3.0
# and their own provenance is not fully clear. See docs/decisions/M1c-chainsaw-contract.md.
ARG SAMPLES_CC0=https://raw.githubusercontent.com/mdecrevoisier/EVTX-to-MITRE-Attack/474856008f037ccd42753f02a631b42690195829
ARG SAMPLES_SB=https://raw.githubusercontent.com/sbousseaden/EVTX-ATTACK-SAMPLES/4ceed2f4706daf601c212a8f91c113dd85349a2c

# golang:1.26.12-bookworm, held by the digest of its multi-platform index.
FROM golang:1.26.12-bookworm@sha256:3b99e9aac875be108f84977411858dff8155b1ee26f154a4c025139f7b3353ff AS fetch
ARG CHAINSAW_URL
ARG CHAINSAW_SHA256
ARG SIGMA_URL
ARG SIGMA_SHA256
ARG SIGMA_LICENSE_URL
ARG SIGMA_LICENSE_SHA256
ARG DRL_URL
ARG DRL_SHA256
ADD --checksum=sha256:${CHAINSAW_SHA256} ${CHAINSAW_URL} /dl/chainsaw.tar.gz
ADD --checksum=sha256:${SIGMA_SHA256} ${SIGMA_URL} /dl/sigma_all_rules.zip
ADD --checksum=sha256:${SIGMA_LICENSE_SHA256} ${SIGMA_LICENSE_URL} /dl/SIGMA-LICENSE
ADD --checksum=sha256:${DRL_SHA256} ${DRL_URL} /dl/LICENSE.Detection.Rules.md
COPY build/detect-extract-rules.py /tools/detect-extract-rules.py
RUN set -eux; \
    mkdir -p /out/app /out/licenses/chainsaw /out/licenses/sigma; \
    tar -xzf /dl/chainsaw.tar.gz -C /dl; \
    cp /dl/chainsaw/chainsaw /out/app/chainsaw; \
    mkdir -p /out/app/mappings; \
    cp /dl/chainsaw/mappings/sigma-event-logs-all.yml /out/app/mappings/; \
    cp /dl/chainsaw/LICENCE /out/licenses/chainsaw/LICENCE; \
    cp /dl/SIGMA-LICENSE /out/licenses/sigma/SIGMA-LICENSE; \
    cp /dl/LICENSE.Detection.Rules.md /out/licenses/sigma/LICENSE.Detection.Rules.md; \
    python3 -I /tools/detect-extract-rules.py /dl/sigma_all_rules.zip /out/app; \
    chmod 0555 /out/app/chainsaw; \
    /out/app/chainsaw --version

# The source archive of Chainsaw, checked here so that the source offer is true.
# It is not part of the runtime image. The test stage depends on it, so a source
# archive that no longer matches its hash stops the test build.
FROM scratch AS source-check
ARG CHAINSAW_SOURCE_URL
ARG CHAINSAW_SOURCE_SHA256
ADD --checksum=sha256:${CHAINSAW_SOURCE_SHA256} ${CHAINSAW_SOURCE_URL} /chainsaw-source.tar.gz

# Public sample logs for the integration test (never in the runtime image).
FROM scratch AS samples
ARG SAMPLES_CC0
ARG SAMPLES_SB
ADD --checksum=sha256:befcc72aacc572fded5cb05f9022c00c9cf307044bebec66b5af8ae213a86752 "${SAMPLES_CC0}/EVTX_full_APT_attack_steps/ID4688%2C4698%2C4699%2C5145%2C4624-ATexec%20remote%20trask%20creation%20%28GLOBAL%29.evtx" /a_atexec.evtx
ADD --checksum=sha256:54706872a684b9103368ec7aa50f0a89ff55e2bed21045b8b53500357c564997 "${SAMPLES_CC0}/TA0002-Execution/T1569.002-Service%20execution/ID7000%2C7009%2C7045-Payload%20deployed%20via%20service%20-%20Tchopper.evtx" /c_tchopper_service.evtx
ADD --checksum=sha256:91c113522dc73779dce81c47aefe139c6a91bcb23a90943cdf0108ea3812dbe5 "${SAMPLES_CC0}/TA0002-Execution/T1047-Windows%20Management%20Instrumentation/ID1-WMIexec%20process%20execution.evtx" /b_wmiexec_sysmon.evtx
ADD --checksum=sha256:a5c52377c8a430fc4838fdc9b7c1638125b95c618d7efa930be0562124e0bfba "${SAMPLES_SB}/Credential%20Access/CA_Mimikatz_Memssp_Default_Logs_Sysmon_11.evtx" /g_memssp_sysmon11.evtx
ADD --checksum=sha256:0a5d1831b776a472e0337c9629b615a939df3d4c8fe5d582a0356887ac9dc4eb "${SAMPLES_SB}/Credential%20Access/CA_PetiPotam_etw_rpc_efsr_5_6.evtx" /f_petipotam_10mb.evtx

FROM golang:1.26.12-bookworm@sha256:3b99e9aac875be108f84977411858dff8155b1ee26f154a4c025139f7b3353ff AS testsrc
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .

# M3's all-record tests generate native logs. No sample logs or rules are needed.
FROM testsrc AS m3-testenv
COPY --from=fetch /out/app/chainsaw /app/chainsaw
ENV FARTEX_M3_CHAINSAW_BIN=/app/chainsaw

# The test environment: the sources, the real Chainsaw binary, its rules and the
# pinned public samples. It runs nothing, so it also serves as a development
# image (mount the source over /src and run go test).
FROM testsrc AS testenv
COPY --from=fetch /out/app /app
COPY --from=fetch /out/licenses /licenses
COPY --from=source-check /chainsaw-source.tar.gz /tmp/chainsaw-source.tar.gz
COPY --from=samples / /samples
ENV FARTEX_CHAINSAW_BIN=/app/chainsaw \
    FARTEX_CHAINSAW_MAPPING=/app/mappings/sigma-event-logs-all.yml \
    FARTEX_SIGMA_RULES=/app/rules/windows \
    FARTEX_SAMPLES_DIR=/samples

FROM testenv AS test
RUN go vet ./cmd/fartex-detect/... ./internal/detect/... ./deploy/detect/... ./internal/evidence/... ./internal/ledger/... \
 && go test ./cmd/fartex-detect/... ./internal/detect/... ./deploy/detect/... ./internal/evidence/... ./internal/ledger/...

# Run with a PostgreSQL 17 reachable, as described in build/api.Dockerfile.
FROM testenv AS dbtest
CMD ["go", "test", "./cmd/fartex-detect/...", "./internal/detect/...", "./internal/ledger/...", "-count=1", "-p", "1"]

# The program is built from the sources alone. It does not depend on the test
# stage, so the runtime image needs none of the downloads that only tests use
# (the samples and the source archive), and no test has to run to build it.
# GOTAGS is empty for a release image. A test image sets GOTAGS=fartextest to
# switch on the FARTEX_TEST_* hooks (see cmd/fartex-detect/testhooks_on.go).
FROM testsrc AS build
ARG VERSION=dev
ARG GOTAGS=
RUN mkdir -p /out/dirs/scratch /out/dirs/data/evidence /out/dirs/tmp \
 && chmod 1777 /out/dirs/tmp \
 && CGO_ENABLED=0 go build -trimpath -tags "${GOTAGS}" \
    -ldflags "-s -w -X github.com/oguzhanf/fartex/internal/version.Version=${VERSION}" \
    -o /out/fartex-detect ./cmd/fartex-detect
RUN find third_party/go-licenses -type d -exec chmod 0755 {} + \
 && find third_party/go-licenses -type f -exec chmod 0644 {} +

# gcr.io/distroless/cc-debian12:nonroot, held by the digest of its multi-platform index.
FROM gcr.io/distroless/cc-debian12:nonroot@sha256:9dac0a79194e45a7da0158a9c6da57b217585af0786db3845d1f0ec1a0dd182f AS runtime
WORKDIR /app
COPY --from=build /out/fartex-detect /app/fartex-detect
COPY --from=fetch /out/app/chainsaw /app/chainsaw/chainsaw
COPY --from=fetch /out/app/mappings /app/chainsaw/mappings
COPY --from=fetch /out/app/rules /app/rules
COPY --from=fetch /out/licenses /licenses
COPY --chmod=0644 LICENSE NOTICE /licenses/
COPY --from=build /src/third_party/go-licenses/ /licenses/go-licenses/
COPY --from=build /usr/local/go/LICENSE /licenses/go/LICENSE
COPY --chmod=0644 deploy/detect/SOURCE-OFFER.txt deploy/detect/ruleset.json /app/
# The scratch folder is created here and owned by the runtime user. In use it is
# a size-limited tmpfs that the compose file mounts over it.
COPY --from=build --chown=65532:65532 /out/dirs/ /
USER 65532:65532
ENTRYPOINT ["/app/fartex-detect"]

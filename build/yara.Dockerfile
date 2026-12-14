# Linux amd64 qualification scanner. Build with at most two jobs and a 6 GiB cap.
FROM rust:1.95.0-bookworm@sha256:6258907abe69656e41cd992e0b705cdcfabcbbe3db374f92ed2d47121282d4a1 AS engine

ENV CARGO_BUILD_JOBS=2 CARGO_PROFILE_RELEASE_CODEGEN_UNITS=2 CARGO_PROFILE_RELEASE_LTO=false CARGO_INCREMENTAL=0 LC_ALL=C TZ=UTC
WORKDIR /native/yara-x
RUN set -eu; \
    test "$(uname -m)" = x86_64; \
    curl --fail --silent --show-error --location --retry 3 \
      https://codeload.github.com/VirusTotal/yara-x/tar.gz/refs/tags/v1.25.0 -o /native/yara-x.tar.gz; \
    printf '%s  %s\n' 4ecb118f9b6d2bef8123bb553d4d8f0c46ae2b43c24a5607521f5904cc55a624 /native/yara-x.tar.gz | sha256sum -c -; \
    tar --no-same-owner --strip-components=1 -xzf /native/yara-x.tar.gz; \
    printf '%s  %s\n' bc9201acae78d3d009b4c16723a1da93eed10edbb732fbfadb4209e56025e966 Cargo.lock | sha256sum -c -; \
    cargo fetch --locked --target x86_64-unknown-linux-gnu

COPY third_party/yara-licenses/cargo-linux-amd64.tsv /native/audited.tsv
RUN set -eu; \
    cargo tree --locked --offline -p yara-x-cli --target x86_64-unknown-linux-gnu -e normal,build --prefix none --no-dedupe --format '{p}|{l}' > /native/cargo-tree; \
    awk -F'|' 'match($1,/^[^ ]+ v[^ ]+/) {n=substr($1,RSTART,RLENGTH); sub(/ v/,"\t",n); print n "\t" $2}' /native/cargo-tree | sort -u > /native/actual; \
    tail -n +2 /native/audited.tsv | cut -f1-3 | sort -u > /native/expected; \
    diff -u /native/expected /native/actual; \
    cargo build --locked --offline --release -p yara-x-cli --bin yr --message-format=json > /native/cargo-build.jsonl; \
    install -Dm0555 target/release/yr /runtime/app/yr

COPY deploy/analysis/qualification-rules/yara.yar /native/qualification.yar
RUN set -eu; \
    printf '%s  %s\n' 593fd7512a2585350da0c4567ed4ae0b424c75dcd7a6105692de942668e9a76e /native/qualification.yar | sha256sum -c -; \
    /runtime/app/yr compile -o /native/qualification.yarc /native/qualification.yar; \
    install -m0444 /native/qualification.yarc /runtime/app/qualification.yarc; \
    ldd /runtime/app/yr > /native/runtime-libs; \
    if grep -F 'not found' /native/runtime-libs; then exit 1; fi; \
    awk '$2 == "=>" && $1 !~ /^(libc\.so\.6|libm\.so\.6|libdl\.so\.2|libpthread\.so\.0|librt\.so\.1|libgcc_s\.so\.1)$/ {invalid=1} END {exit invalid}' /native/runtime-libs; \
    awk '$2 == "=>" && $3 ~ /^\// {print $3} $1 ~ /^\// {print $1}' /native/runtime-libs | sort -u | xargs cp -L --parents -t /runtime; \
    install -d /runtime/licenses/debian /runtime/usr/share /runtime/tmp; \
    for package in libc6 libgcc-s1; do \
      cp "/usr/share/doc/$package/copyright" "/runtime/licenses/debian/$package.copyright"; \
    done; \
    dpkg-query -W -f='${binary:Package}\t${Version}\t${source:Package}\t${source:Version}\n' libc6 libgcc-s1 > /runtime/licenses/debian/versions.tsv; \
    cp -a /usr/share/common-licenses /runtime/usr/share/; \
    install -Dm0444 "$(rustc --print sysroot)/share/doc/rust/COPYRIGHT-library.html" /runtime/licenses/rust/COPYRIGHT-library.html

FROM golang:1.26.12-bookworm@sha256:3b99e9aac875be108f84977411858dff8155b1ee26f154a4c025139f7b3353ff AS supervisor
ENV CGO_ENABLED=0 GOMAXPROCS=2 GOGC=50
WORKDIR /src
COPY go.mod go.sum ./
COPY internal/analysis/ internal/analysis/
COPY internal/detect/yara/ internal/detect/yara/
COPY cmd/fartex-yara/ cmd/fartex-yara/
RUN go build -p 2 -mod=readonly -trimpath -buildvcs=false -o /out/fartex-yara ./cmd/fartex-yara

FROM scratch AS runtime
# Required run profile: --network none --read-only --cap-drop ALL
# --security-opt no-new-privileges --pids-limit 64 --memory 2g --cpus 2
# --tmpfs /tmp:rw,noexec,nosuid,nodev,size=16m,mode=1777 -i
# Pass a single verified object by stdin. Do not attach credentials or sockets.
WORKDIR /app
COPY --from=engine /runtime/ /
COPY --from=supervisor --chmod=0555 /out/fartex-yara /app/fartex-yara
COPY --from=supervisor --chmod=0444 /usr/local/go/LICENSE /licenses/go/LICENSE
COPY --chmod=0444 LICENSE NOTICE /licenses/
COPY third_party/yara-licenses/ /licenses/yara/
COPY third_party/go-licenses/golang.org_x_sys.LICENSE.txt third_party/go-licenses/golang.org_x_sys.PATENTS.txt /licenses/go/
USER 65532:65532
ENTRYPOINT ["/app/fartex-yara"]

# The fleet variant keeps the same audited native engine and single-input
# adapter. The Go queue supervisor runs alongside them in its DB-only lane.
FROM supervisor AS fleet-supervisor
COPY cmd/fartex-analysis/ ./cmd/fartex-analysis/
COPY internal/ ./internal/
COPY third_party/go-licenses/ /out/go-licenses/
RUN go build -p 2 -mod=readonly -trimpath -buildvcs=false -o /out/fartex-analysis ./cmd/fartex-analysis \
 && find /out/go-licenses -type d -exec chmod 0755 {} + \
 && find /out/go-licenses -type f -exec chmod 0644 {} +

FROM runtime AS fleet
COPY --from=fleet-supervisor --chmod=0555 /out/fartex-analysis /app/fartex-analysis
COPY --from=fleet-supervisor /out/go-licenses/ /licenses/go-licenses/
COPY --chmod=0444 deploy/analysis/qualification-rules/sigma.yml /app/qualification-sigma.yml
ENTRYPOINT ["/app/fartex-analysis"]
CMD ["scan"]

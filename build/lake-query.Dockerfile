# Linux amd64 only. The query worker links DuckDB from the v2.0.1 source tree.
FROM golang:1.26.12-bookworm@sha256:3b99e9aac875be108f84977411858dff8155b1ee26f154a4c025139f7b3353ff AS build

ENV CMAKE_BUILD_PARALLEL_LEVEL=2 GOMAXPROCS=2 GOGC=50 LC_ALL=C TZ=UTC
RUN set -eu; \
    test "$(uname -m)" = x86_64; \
    sed -i 's|http://deb.debian.org|https://deb.debian.org|g' /etc/apt/sources.list.d/debian.sources; \
    apt-get update; \
    DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends \
      clang=1:14.0-55.7~deb12u1 clang-14=1:14.0.6-12 \
      cmake=3.25.1-1 ninja-build=1.11.1-2~deb12u1 python3=3.11.2-1+b1; \
    rm -rf /var/lib/apt/lists/*

# The v2.0.1 tag resolves to this commit. Verify the archive before extraction.
RUN set -eu; \
    commit=8d78114e90a53823803660bf821f6073ac87da8c; \
    mkdir -p /native/duckdb; \
    curl --fail --silent --show-error --location --retry 3 \
      "https://codeload.github.com/duckdb/duckdb/tar.gz/${commit}" -o /native/duckdb.tar.gz; \
    printf '%s  %s\n' 09b5c7757b41427da38f001d80fb51726deffe9367cff92ac92210d8bbeb7dbe \
      /native/duckdb.tar.gz | sha256sum -c -; \
    tar -tzf /native/duckdb.tar.gz | awk -v prefix="duckdb-$commit/" \
      'index($0, prefix) != 1 {invalid=1} END {exit invalid || NR == 0}'; \
    tar --no-same-owner --strip-components=1 -xzf /native/duckdb.tar.gz -C /native/duckdb; \
    rm /native/duckdb.tar.gz; \
    CC=clang CXX=clang++ cmake -S /native/duckdb -B /native/build -G Ninja \
      -DCMAKE_BUILD_TYPE=MinSizeRel \
      '-DCMAKE_C_FLAGS_MINSIZEREL=-O1 -DNDEBUG -ffile-prefix-map=/native=duckdb-build' \
      '-DCMAKE_CXX_FLAGS_MINSIZEREL=-O1 -DNDEBUG -ffile-prefix-map=/native=duckdb-build' \
      -DCMAKE_LTO=OFF \
      -DDUCKDB_EXPLICIT_VERSION=v2.0.1 -DGIT_COMMIT_HASH="$commit" \
      -DDUCKDB_EXPLICIT_PLATFORM=linux_amd64 -DDUCKDB_OPTIMIZATION_PROFILE=NONE \
      -DBUILD_SHELL=OFF -DBUILD_UNITTESTS=OFF -DBUILD_BENCHMARKS=OFF \
      -DENABLE_EXTENSION_LOAD=OFF -DENABLE_BUILTIN_HTTPLIB=OFF -DENABLE_JEMALLOC=OFF \
      -DDUCKDB_CAPABILITIES=none '-DSKIP_EXTENSIONS=json;icu;tpch;tpcds' \
      '-DSTATICALLY_LINK_EXTENSIONS=core_functions;parquet'; \
    cmake --build /native/build --parallel 2 --target duckdb_static core_functions_extension parquet_extension; \
    python3 /native/duckdb/scripts/generate_static_extension_loader.py \
      --output /native/build/static_extension_loader.c core_functions parquet; \
    clang -O1 -fPIC -ffile-prefix-map=/native=duckdb-build -I/native/duckdb/src/include \
      -c /native/build/static_extension_loader.c -o /native/build/static_extension_loader.o; \
    ar rcsD /native/build/libduckdb_static_extension_loader.a /native/build/static_extension_loader.o

WORKDIR /src
COPY go.mod go.sum ./
COPY internal/analysis/*.go ./internal/analysis/
COPY internal/lakequery/*.go ./internal/lakequery/
COPY cmd/fartex-lake-query/*.go ./cmd/fartex-lake-query/
ENV CGO_ENABLED=1 CC=clang CXX=clang++ GOWORK=off GOTOOLCHAIN=local
RUN set -eu; \
    mkdir -p /runtime/app /runtime/licenses/debian; \
    tags=duckdb_use_static_lib,netgo,osusergo; \
    go list -deps -mod=readonly -tags "$tags" \
      -f '{{.ImportPath}}{{with .Module}} {{.Version}}{{end}}' \
      ./cmd/fartex-lake-query > /native/go-packages; \
    grep -Fx 'github.com/duckdb/duckdb-go-bindings v0.20001.0' /native/go-packages; \
    grep -Fx 'github.com/duckdb/duckdb-go/v2 v2.20001.0' /native/go-packages; \
    if grep -E '^go\.duckdb\.org/libduckdb([/ ]|$)' /native/go-packages; then exit 1; fi; \
    archives='/native/build/libduckdb_static_extension_loader.a /native/build/extension/core_functions/libcore_functions_extension.a /native/build/extension/parquet/libparquet_extension.a /native/build/src/libduckdb_static.a'; \
    CGO_LDFLAGS="-Wl,--start-group $archives -Wl,--end-group -lstdc++ -lm -ldl" \
      go build -p 2 -mod=readonly -trimpath -buildvcs=false -tags "$tags" \
      -o /runtime/app/fartex-lake-query ./cmd/fartex-lake-query; \
    cache="$(go env GOMODCACHE)/cache/download/go.duckdb.org/libduckdb"; \
    if test -d "$cache"; then test -z "$(find "$cache" -type f -name '*.zip')"; fi; \
    go version -m /runtime/app/fartex-lake-query; \
    sha256sum $archives /runtime/app/fartex-lake-query; \
    nm -C --defined-only $archives /runtime/app/fartex-lake-query > /native/defined-symbols; \
    if grep -Ei '(^|[^[:alnum:]])(dbgen|dsdgen|tpch|tpcds)([^[:alnum:]]|$)' /native/defined-symbols; then exit 1; fi; \
    descriptors="$(awk '$NF ~ /^duckdb_extension_[[:alnum:]_]+_describe$/ {print $NF}' \
      /native/defined-symbols | sort -u)"; \
    test "$descriptors" = "$(printf '%s\n' duckdb_extension_core_functions_describe duckdb_extension_parquet_describe)"; \
    strings -a /runtime/app/fartex-lake-query > /native/runtime-strings; \
    grep -E '^(dbgen|dsdgen|tpch|tpcds)$' /native/runtime-strings | sort -u; \
    if grep -E 'duckdb_extension_(tpch|tpcds)_describe' /native/runtime-strings; then exit 1; fi; \
    ldd /runtime/app/fartex-lake-query > /native/runtime-libs; \
    if grep -Ei 'not found|libduckdb' /native/runtime-libs; then exit 1; fi; \
    cat /native/runtime-libs; \
    readelf -l /runtime/app/fartex-lake-query | grep -F 'Requesting program interpreter: /lib64/ld-linux-x86-64.so.2'; \
    awk '$2 == "=>" && $1 !~ /^(libc\.so\.6|libm\.so\.6|libdl\.so\.2|libpthread\.so\.0|librt\.so\.1|libgcc_s\.so\.1|libstdc\+\+\.so\.6)$/ {print; invalid=1} END {exit invalid}' /native/runtime-libs; \
    awk '$2 == "=>" && $3 ~ /^\// {print $3} $1 ~ /^\// {print $1}' /native/runtime-libs \
      | sort -u | xargs cp -L --parents -t /runtime; \
    for package in libc6 libgcc-s1 libstdc++6; do \
      cp "/usr/share/doc/$package/copyright" "/runtime/licenses/debian/$package.copyright"; \
    done; \
    dpkg-query -W -f='${binary:Package}\t${Version}\t${source:Package}\t${source:Version}\n' \
      libc6 libgcc-s1 libstdc++6 > /runtime/licenses/debian/versions.tsv; \
    cat /runtime/licenses/debian/versions.tsv; \
    install -d /runtime/usr/share; \
    cp -a /usr/share/common-licenses /runtime/usr/share/; \
    install -Dm0644 /native/duckdb/LICENSE /runtime/licenses/duckdb/LICENSE; \
    install -Dm0644 /usr/local/go/LICENSE /runtime/licenses/go/LICENSE

FROM scratch AS runtime
# Run with a read-only root, no network, a writable private Unix socket
# directory owned by UID 65532, and a size-bounded private /tmp mount.
WORKDIR /app
COPY --from=build /runtime/ /
COPY --chmod=0644 LICENSE NOTICE /licenses/
COPY third_party/go-licenses/ /licenses/go-licenses/
USER 65532:65532
ENTRYPOINT ["/app/fartex-lake-query"]

# Disposable fixture tests only. Build from a context containing just this
# file and the browser and M2 test sources. No portal assets or host profiles.
FROM node:22.16.0-bookworm-slim@sha256:048ed02c5fd52e86fda6fbd2f6a76cf0d4492fd6c6fee9e2c463ed5108da0e34 AS driver
ENV PLAYWRIGHT_SKIP_BROWSER_DOWNLOAD=1 PLAYWRIGHT_BROWSERS_PATH=/no-browsers
WORKDIR /tests/browser
COPY scripts/test/browser/package*.json ./
RUN set -eu; \
    node -e 'const p=require("./package-lock.json").packages; if(Object.keys(p).length!==2 || !p["node_modules/playwright-core"]?.integrity.startsWith("sha512-")) process.exit(1)'; \
    npm ci --ignore-scripts --no-audit --no-fund; \
    test ! -e /no-browsers; test ! -e /root/.cache/ms-playwright; \
    test ! -e node_modules/playwright-core/.local-browsers; \
    node -e 'console.log(require("node:tls").rootCertificates.join("\n"))' > /roots.pem

FROM debian:bookworm-slim@sha256:e67eeead736ff7bbe258ef088bff683635c561b1fcfefad0806c1df4ab49ce0e
COPY --from=driver /roots.pem /etc/ssl/certs/ca-certificates.crt
ENV PLAYWRIGHT_SKIP_BROWSER_DOWNLOAD=1 PLAYWRIGHT_BROWSERS_PATH=/no-browsers HOME=/tmp
RUN set -eu; \
    test ! -e /etc/apt/sources.list; \
    test "$(ls -A /etc/apt/sources.list.d)" = debian.sources; \
    sources=/etc/apt/sources.list.d/debian.sources; \
    awk '/^Components:/ {n++; if ($0 != "Components: main") exit 1} /contrib|non-free/ {exit 1} END {if (n != 2) exit 1}' "$sources"; \
    sed -i 's|http://deb.debian.org|https://deb.debian.org|g' "$sources"; \
    apt-get update; \
    apt-get indextargets --format '$(COMPONENT)' | sort -u > /tmp/components; \
    test "$(cat /tmp/components)" = main; \
    version='156.0.8078.149-1~deb12u1'; \
    DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends "chromium=$version"; \
    test -n "$(find /usr/share/fonts -type f -print -quit)"; \
    test "$(dpkg-query -W -f='${Version}' chromium)" = "$version"; \
    echo '4d3870eb06ebaf12b49dee272ae4eea8e796a5352fb0c9fdaf37c0adcdc13ff2  /usr/share/doc/chromium/copyright' | sha256sum -c -; \
    rm -rf /var/lib/apt/lists/*; \
    mkdir /results; chown 65532:65532 /results
COPY --from=driver /usr/local/bin/node /usr/local/bin/node
COPY --from=driver /tests/browser /tests/browser
COPY scripts/test/m2/browser.mjs /tests/m2/browser.mjs
COPY scripts/test/browser/*.mjs scripts/test/browser/run.sh /tests/browser/
WORKDIR /tests/browser
# Directory names only. Grant the scanner group traversal where needed,
# without widening file permissions or following symlinks outside the image.
RUN find / -xdev -type d ! -perm -0005 -exec chgrp 65532 {} + -exec chmod g+rx {} + \
    && sh run.sh --check-image && node -e 'require("playwright-core")'
USER 65532:65532
RUN sh run.sh --check-image
ENTRYPOINT ["/bin/sh", "/tests/browser/run.sh", "--inside"]

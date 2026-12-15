FROM node:22.16.0-bookworm-slim@sha256:048ed02c5fd52e86fda6fbd2f6a76cf0d4492fd6c6fee9e2c463ed5108da0e34 AS node
WORKDIR /build
ENV npm_config_ignore_scripts=true npm_config_audit=false npm_config_fund=false

# Explicit maintainer-only lock refresh. Normal builds do not use this stage.
FROM node AS refresh
COPY web/portal/package*.json /portal/
RUN set -eu; for candidate in sigma4 cytoscape; do \
      mkdir /build/$candidate; cd /build/$candidate; cp /portal/package*.json .; \
      if [ "$candidate" = sigma4 ]; then npm pkg set dependencies.sigma=4.0.6; \
      else npm pkg delete dependencies.sigma; npm pkg set dependencies.cytoscape=3.35.1; fi; \
      npm install --package-lock-only; \
    done

FROM scratch AS pins
COPY --from=refresh /build/ /

FROM node AS dependencies
COPY web/portal/package*.json sigma3/
COPY scripts/test/s6/locks/ ./
RUN set -eu; for candidate in sigma3 sigma4 cytoscape; do \
      (cd "$candidate" && npm ci); \
    done

FROM dependencies AS bundles
COPY web/portal/ /portal/
COPY scripts/test/s6/ /spike/
COPY scripts/test/browser/package-lock.json /driver-lock.json
RUN --network=none node /spike/build.mjs

FROM fxs6-browser:dev
WORKDIR /tests/browser/s6
COPY --from=bundles /out/ ./
COPY scripts/test/s6/*.mjs scripts/test/s6/package*.json ./
ENTRYPOINT []
CMD ["node", "run.mjs", "--out", "/results"]

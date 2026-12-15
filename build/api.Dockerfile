# Stages: testsrc, test, dbtest, portal, build, runtime.
#
# Database tests need a real PostgreSQL 17. `docker build` cannot join a Docker
# network, so run them from the dbtest image. Use a throwaway network and a
# throwaway database container, and remove both when you are done:
#
#   docker network create fartex-test-net
#   docker run -d --name fartex-test-pg --network fartex-test-net \
#     -e POSTGRES_USER=fartex -e POSTGRES_PASSWORD=testpw -e POSTGRES_DB=fartex postgres:17.12
#   # wait until: docker exec fartex-test-pg pg_isready -h 127.0.0.1 -U fartex -d fartex
#   docker build -f build/api.Dockerfile --target dbtest -t fartex-api-dbtest:dev .
#   docker run --rm --network fartex-test-net \
#     -e FARTEX_TEST_DB_URL='postgresql://fartex:testpw@fartex-test-pg:5432/fartex?sslmode=disable' \
#     fartex-api-dbtest:dev
#   docker rm -f fartex-test-pg && docker network rm fartex-test-net
#
# Without FARTEX_TEST_DB_URL the database tests skip with a clear message.

# golang:1.26.12-bookworm, held by the digest of its multi-platform index.
FROM golang:1.26.12-bookworm@sha256:3b99e9aac875be108f84977411858dff8155b1ee26f154a4c025139f7b3353ff AS testsrc
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .

FROM testsrc AS test
RUN go vet ./... && go test ./...

FROM testsrc AS dbtest
CMD ["go", "test", "./...", "-count=1", "-p", "1"]

FROM node:22.16.0-bookworm-slim@sha256:048ed02c5fd52e86fda6fbd2f6a76cf0d4492fd6c6fee9e2c463ed5108da0e34 AS portal
WORKDIR /src/web/portal
ENV CI=true
COPY web/portal/package.json web/portal/package-lock.json ./
RUN npm ci
COPY web/portal/ ./
RUN npm test && npm run build
# Include licences for the portal's production dependencies from the same npm install.
RUN set -eu; \
    packages="$(node -p 'Object.entries(require("./package-lock.json").packages) \
      .filter(([path, pkg]) => path && !pkg.dev).map(([path]) => path).join("\n")')"; \
    for package in $packages; do \
      destination="/out/portal-licenses/${package#node_modules/}"; \
      mkdir -p "$destination"; \
      cp "$package"/LICENSE* "$destination/"; \
    done

# Built from the sources alone, not from the test stage: a release image is not a
# by-product of a test run. Run the test stage when you want the tests.
FROM testsrc AS build
ARG VERSION=dev
ARG GOTAGS=
RUN mkdir -p /out /out/data/evidence \
 && mkdir -p -m 0700 /out/data/import /out/data/collected /out/data/collected/sha256 \
 && CGO_ENABLED=0 go build -trimpath -tags "${GOTAGS}" \
    -ldflags "-s -w -X github.com/oguzhanf/fartex/internal/version.Version=${VERSION}" \
    -o /out/fartex-api ./cmd/fartex-api
RUN find third_party/go-licenses -type d -exec chmod 0755 {} + \
 && find third_party/go-licenses -type f -exec chmod 0644 {} +

FROM scratch AS runtime
WORKDIR /app
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=build /out/fartex-api /app/fartex-api
COPY --from=portal /src/web/portal/dist/ /app/portal/
COPY --chmod=0644 LICENSE NOTICE /licenses/
COPY --from=build /src/third_party/go-licenses/ /licenses/go-licenses/
COPY --from=build /usr/local/go/LICENSE /licenses/go/LICENSE
COPY --from=portal /out/portal-licenses/ /licenses/portal/
# The evidence directory is created here and owned by the runtime user. Docker
# copies this ownership into a new named volume on first use, so the non-root
# user can write to a fresh /data/evidence volume.
COPY --from=build --chown=65532:65532 /out/data /data
USER 65532:65532
EXPOSE 7780
ENTRYPOINT ["/app/fartex-api"]

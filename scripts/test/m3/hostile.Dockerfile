# Disposable fixture test only. Preload the reviewed build/browser.Dockerfile final image as
# fxm3h-browser-base:dev (scripts/test/m3/hostile.sh does this). Build with the staged context that
# hostile.sh prepares: the built portal as dist/ and the three gate files. No live API, no network at run time.
ARG BASE=fxm3h-browser-base:dev
FROM ${BASE}
COPY dist /portal
COPY hostile.browser.mjs /tests/browser/run.mjs
COPY hostile.fixture.mjs hostile.mutations.mjs /tests/browser/
USER 65532:65532
RUN sh /tests/browser/run.sh --check-image
ENTRYPOINT ["/bin/sh", "/tests/browser/run.sh", "--inside"]

# Preload the reviewed build/browser.Dockerfile final image as fxm7-browser-base:dev.
# Build offline with --network none --pull=false. Use no other browser sources.
FROM fxm7-browser-base:dev
COPY scripts/test/m7/exit.browser.mjs /tests/browser/run.mjs
COPY scripts/test/m7/verify-release.mjs /tests/browser/verify-release.mjs
COPY --chmod=0555 scripts/test/m7/run.sh /tests/run.sh
USER 65532:65532
RUN sh /tests/browser/run.sh --check-image
ENTRYPOINT ["/tests/run.sh"]
CMD ["fixture"]

# Supply the reviewed local M1e Debian Docker image by digest. Build offline.
ARG LANE_BASE
FROM ${LANE_BASE}
RUN test -f /etc/debian_version && test -f /usr/local/share/fartex-m1e-test-lane \
    && command -v dockerd && command -v python3 && command -v openssl && docker compose version
WORKDIR /src
COPY scripts/test/m2-exit.sh scripts/test/
COPY scripts/test/m2/ scripts/test/m2/
COPY scripts/test/m3/evtx.py scripts/test/m3/
ENV GOMAXPROCS=2 GOGC=50 PYTHONDONTWRITEBYTECODE=1
RUN python3 scripts/test/m2/test_qualify.py
# Override M1e startup so even the live refusal path never starts an engine.
ENTRYPOINT []
CMD ["sh", "scripts/test/m2-exit.sh", "--lane", "disposable"]

# A "machine" for one M1e test lane: a Linux distribution with a container
# engine inside. The lane runs it privileged, so that the engine can start.
#   docker build -f lane.Dockerfile --build-arg BASE=debian:stable-slim --build-arg FAMILY=debian --build-arg RUNTIME=docker -t fxix-lane-debian-docker .
ARG BASE=debian:stable-slim
FROM registry:3.1.2 AS reg
FROM ${BASE}
ARG FAMILY=debian
ARG RUNTIME=docker
COPY --from=reg /bin/registry /usr/local/bin/registry
COPY lane-deps.sh /usr/local/sbin/lane-deps.sh
RUN sh /usr/local/sbin/lane-deps.sh "$FAMILY" "$RUNTIME" && touch /usr/local/share/fartex-m1e-test-lane
COPY nft-shim.sh /usr/local/share/nft-shim.sh
COPY pull-cut-proxy.py /usr/local/share/pull-cut-proxy.py
COPY lane-entry.sh /usr/local/sbin/lane-entry.sh
ENTRYPOINT ["/bin/sh", "/usr/local/sbin/lane-entry.sh"]

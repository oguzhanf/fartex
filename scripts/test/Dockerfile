ARG BASE
FROM ${BASE}
ARG VARIANT=plain
COPY setup.sh /tmp/setup.sh
RUN sh /tmp/setup.sh "${VARIANT}" && rm -f /tmp/setup.sh
USER tester
WORKDIR /home/tester

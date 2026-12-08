# The prepare mode supplies a verified immutable Go image reference and no patch.
ARG GO_IMAGE=scratch
FROM ${GO_IMAGE}
ARG BASE_COMMIT
LABEL org.sourceful.ftw.repair-lab="1" org.opencontainers.image.revision=${BASE_COMMIT}

ENV GOENV=off GOWORK=off GOTOOLCHAIN=local GOMODCACHE=/opt/ftw-deps
COPY go/go.mod go/go.sum /trusted/base/go/
COPY go/protocol/go.mod go/protocol/go.sum /trusted/base/go/protocol/
RUN cp -R /trusted/base/go /tmp/ftw-go-deps && \
    (cd /tmp/ftw-go-deps && go mod download all && go mod verify && \
    cd protocol && go mod download all && go mod verify) && \
    rm -rf /tmp/ftw-go-deps
COPY drivers/ /trusted/base/drivers/
COPY worker.sh /trusted/core-repair-worker
RUN chmod 0555 /trusted/core-repair-worker
USER 10001:10001

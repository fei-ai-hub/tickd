# syntax=docker/dockerfile:1

FROM --platform=$BUILDPLATFORM golang:1.27.5-alpine3.25 AS build

WORKDIR /src
ENV CGO_ENABLED=0

COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download

COPY . .

ARG TARGETOS=linux
ARG TARGETARCH
ARG VERSION=0.11.0
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags="-s -w -X main.version=${VERSION}" \
    -o /out/tickd ./cmd/tickd

FROM alpine:3.25.0

RUN apk add --no-cache bash ca-certificates tzdata wget python3 git \
    && addgroup -S -g 10001 tickd \
    && adduser -S -u 10001 -G tickd -H -s /sbin/nologin tickd \
    && mkdir -p /data/logs /data/work \
    && chown -R tickd:tickd /data

WORKDIR /app
COPY --from=build /out/tickd /app/tickd

USER 10001:10001
ENV HOME=/tmp \
    TICKD_HTTP_ADDR=:8080 \
    TICKD_DB_PATH=/data/tickd.db \
    TICKD_LOG_DIR=/data/logs \
    TICKD_WORK_DIR=/data/work \
    TICKD_LOG_FORMAT=json

EXPOSE 8080
VOLUME ["/data"]

ENTRYPOINT ["/app/tickd"]

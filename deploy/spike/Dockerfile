# SPDX-License-Identifier: Apache-2.0
# Copyright Tony Burns
#
# Build context is the module directory (factory/loop-worker); compose sets it.

FROM ghcr.io/gitleaks/gitleaks:v8.28.0 AS gitleaks

FROM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/loop-worker ./cmd/loop-worker

FROM alpine:3.22
RUN apk add --no-cache git ca-certificates && adduser -D -u 10001 spike && mkdir /state && chown spike /state
COPY --from=gitleaks /usr/bin/gitleaks /usr/local/bin/gitleaks
COPY --from=build /out/loop-worker /usr/local/bin/loop-worker
USER spike
VOLUME /state
ENTRYPOINT ["/usr/local/bin/loop-worker"]

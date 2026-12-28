FROM golang:1.25.4-alpine AS toolchain

FROM golangci/golangci-lint:v2.16.0 AS linter

FROM alpine:3.22

ENV GOPATH=/go
ENV GOTOOLCHAIN=local
ENV PATH=/go/bin:/usr/local/go/bin:$PATH

# The Go race detector needs a C compiler and libc headers.
RUN apk add --no-cache ca-certificates gcc git musl-dev \
    && mkdir -p /go/bin /go/src \
    && chmod -R 1777 /go \
    && git config --system --add safe.directory /src

COPY --from=toolchain /usr/local/go /usr/local/go
COPY --from=linter /usr/bin/golangci-lint /usr/local/bin/golangci-lint

WORKDIR /src

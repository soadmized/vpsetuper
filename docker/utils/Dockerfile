FROM golangci/golangci-lint:v2.16.0 AS linter

FROM golang:1.25.4-bookworm

COPY --from=linter /usr/bin/golangci-lint /usr/local/bin/golangci-lint
RUN git config --system --add safe.directory /src

WORKDIR /src

DOCKER ?= docker
UTILS_IMAGE ?= vpsetuper-utils:local

UTILS_RUN = $(DOCKER) run --rm \
	--mount "type=bind,source=$(CURDIR),target=/src" \
	--mount type=volume,source=vpsetuper-go-mod,target=/go/pkg/mod \
	--mount type=volume,source=vpsetuper-go-cache,target=/root/.cache \
	$(UTILS_IMAGE)

.PHONY: check test lint utils-image

check: test lint

test: utils-image
	$(UTILS_RUN) go test -race ./...

lint: utils-image
	$(UTILS_RUN) golangci-lint run ./...

utils-image:
	$(DOCKER) build -t $(UTILS_IMAGE) docker/utils

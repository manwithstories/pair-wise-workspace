# mediasync developer tasks. All commands work offline once vendored.

GOTOOLCHAIN ?= local
BIN := /tmp/mediasync

.PHONY: all tidy vendor build test vet clean demo

all: build test

tidy:
	GOTOOLCHAIN=$(GOTOOLCHAIN) go mod tidy

vendor: tidy
	GOTOOLCHAIN=$(GOTOOLCHAIN) go mod vendor

build:
	GOTOOLCHAIN=$(GOTOOLCHAIN) go build -o $(BIN) ./cmd/mediasync

test:
	GOTOOLCHAIN=$(GOTOOLCHAIN) go test ./...

vet:
	GOTOOLCHAIN=$(GOTOOLCHAIN) go vet ./...

# End-to-end smoke run using deterministic generated fixtures.
demo: build
	$(BIN) fixture --seed 7 --renditions 3 --segments 60 --events 10000 --out /tmp/pf-src
	$(BIN) process --input /tmp/pf-src --out /tmp/pf-out --checkpoint /tmp/pf-state.json

clean:
	GOTOOLCHAIN=$(GOTOOLCHAIN) go clean ./...

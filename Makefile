VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)

.PHONY: build test lint e2e

build:
	go build -trimpath -ldflags "-s -w -X main.version=$(VERSION)" -o bin/restorewitness ./cmd/restorewitness

test:
	go test ./...

lint:
	go vet ./...
	@out="$$(gofmt -l .)"; if [ -n "$$out" ]; then echo "gofmt needed:"; echo "$$out"; exit 1; fi

e2e:
	test/e2e/run.sh

VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)

.PHONY: build test lint e2e dist chart-lint

build:
	go build -trimpath -ldflags "-s -w -X main.version=$(VERSION)" -o bin/restorewitness ./cmd/restorewitness

test:
	go test ./...

lint:
	go vet ./...
	@out="$$(gofmt -l .)"; if [ -n "$$out" ]; then echo "gofmt needed:"; echo "$$out"; exit 1; fi

e2e:
	test/e2e/run.sh

# make dist VERSION=v0.1.0 -> dist/restorewitness_<version>_<os>_<arch>.tar.gz and dist/SHA256SUMS
dist:
	rm -rf dist
	mkdir -p dist
	@set -e; for os in linux darwin; do for arch in amd64 arm64; do \
		stage="dist/stage_$${os}_$${arch}"; mkdir -p "$$stage"; \
		CGO_ENABLED=0 GOOS=$$os GOARCH=$$arch go build -trimpath -ldflags "-s -w -X main.version=$(VERSION)" -o "$$stage/restorewitness" ./cmd/restorewitness; \
		cp LICENSE README.md "$$stage/"; \
		tar -C "$$stage" -czf "dist/restorewitness_$(VERSION)_$${os}_$${arch}.tar.gz" restorewitness LICENSE README.md; \
		rm -rf "$$stage"; \
	done; done
	cd dist && (command -v sha256sum >/dev/null && sha256sum *.tar.gz || shasum -a 256 *.tar.gz) > SHA256SUMS

chart-lint:
	helm lint charts/restorewitness --set-file 'drills.shop\.yaml'=examples/stateful-app-drill.yaml
	helm template charts/restorewitness --set-file 'drills.shop\.yaml'=examples/stateful-app-drill.yaml >/dev/null
	@if helm template charts/restorewitness >/dev/null 2>&1; then echo "chart must fail without drills"; exit 1; fi
	python3 -m json.tool deploy/monitoring/grafana-dashboard.json >/dev/null
	go test ./internal/charts ./internal/metrics

.PHONY: help test test-race test-coverage test-e2e test-e2e-live lint tidy build install clean

# Same form as a release (no leading v), e.g. 1.0.6 or 1.0.6-2-gabc1234-dirty.
VERSION ?= $(patsubst v%,%,$(shell git describe --tags --always --dirty 2>/dev/null || echo dev))
LDFLAGS := -X main.version=$(VERSION)

help:
	@echo "Targets:"
	@echo "  test           - run unit + integration tests"
	@echo "  test-race      - run with Go race detector"
	@echo "  test-coverage  - produce coverage.html and print total %"
	@echo "  test-e2e       - run both binaries against a fake kDrive API (needs FUSE)"
	@echo "  test-e2e-live  - run them against the real API (needs KDRIVE_API_TOKEN, KDRIVE_DRIVE_ID, KDRIVE_E2E_FOLDER_ID)"
	@echo "  lint           - run golangci-lint"
	@echo "  tidy           - go mod tidy"
	@echo "  build          - build the kdrive-fuse and kdrive binaries into ./bin"
	@echo "  install        - build and install both binaries to ~/bin"
	@echo "  clean          - remove build artifacts"

test:
	go test ./pkg/... ./cmd/...

test-race:
	go test -race ./pkg/... ./cmd/...

# Needs FUSE (/dev/fuse + fusermount3); the daemon specs skip without it.
test-e2e:
	go test -race -count=1 ./e2e/...

test-e2e-live:
	go test -race -count=1 -timeout 18m -tags live ./e2e/ -args -ginkgo.label-filter=live

test-coverage:
	go test -race -coverprofile=coverage.out -covermode=atomic \
		-coverpkg=./pkg/... \
		./pkg/... ./cmd/...
	go tool cover -html=coverage.out -o coverage.html
	@go tool cover -func=coverage.out | awk '/^total:/{print "total: "$$3}'

lint:
	golangci-lint run ./...

tidy:
	go mod tidy

build:
	mkdir -p bin
	go build -ldflags "$(LDFLAGS)" -o bin/kdrive-fuse ./cmd/kdrive-fuse
	go build -ldflags "$(LDFLAGS)" -o bin/kdrive ./cmd/kdrive

install: build
	install -m 0755 bin/kdrive-fuse $${HOME}/bin/kdrive-fuse
	install -m 0755 bin/kdrive $${HOME}/bin/kdrive

clean:
	rm -rf bin coverage.out coverage.html cover.out

VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
COMMIT  ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo unknown)
LDFLAGS := -s -w -X github.com/devmoos/kite/internal/version.Version=$(VERSION) -X github.com/devmoos/kite/internal/version.Commit=$(COMMIT)

.PHONY: build test race vet lint dist clean install

build:
	CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o kite ./cmd/kite

install:
	CGO_ENABLED=0 go install -trimpath -ldflags "$(LDFLAGS)" ./cmd/kite

test:
	go test ./...

race:
	go test -race ./...

vet:
	go vet ./...
	GOOS=windows go vet ./...

dist:
	./scripts/build.sh $(VERSION) $(COMMIT)

clean:
	rm -rf dist kite kite.exe

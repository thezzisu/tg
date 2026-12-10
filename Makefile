SHELL := /bin/sh
GO ?= go
VERSION ?= dev
BIN ?= $(CURDIR)/bin/tg
LDFLAGS := -s -w -X main.version=$(VERSION)

.PHONY: all build check test e2e clean

all: check test

build:
	mkdir -p "$(dir $(BIN))"
	CGO_ENABLED=0 $(GO) build -trimpath -ldflags '$(LDFLAGS)' -o "$(BIN)" ./cmd/tg

check:
	@unformatted=$$(gofmt -l skill.go cmd internal e2e); test -z "$$unformatted" || { echo "$$unformatted"; exit 1; }
	$(GO) mod tidy -diff
	CGO_ENABLED=0 $(GO) vet ./...

test: build
	CGO_ENABLED=0 TG_BIN="$(BIN)" $(GO) test -count=1 ./...

e2e: build
	CGO_ENABLED=0 TG_BIN="$(BIN)" $(GO) test -count=1 ./e2e/...

clean:
	rm -rf bin dist target

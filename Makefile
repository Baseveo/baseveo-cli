.PHONY: build test lint check

build:
	go build -o bin/baseveo ./cmd/baseveo

test:
	go test -race ./...

lint:
	golangci-lint run ./...

check: lint test build

.PHONY: build test lint check

build:
	go build -o bin/baseforge ./cmd/baseforge

test:
	go test -race ./...

lint:
	golangci-lint run ./...

check: lint test build

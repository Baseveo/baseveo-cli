.PHONY: build test test-integration lint check

build:
	go build -o bin/baseveo ./cmd/baseveo

test:
	go test -race ./...

# Needs BASEVEO_CLI_TEST_DATABASE_URL pointing at a disposable database, as a superuser: the
# tests create roles and schemas. File tests use temporary folders.
test-integration:
	go test -race -count=1 -tags integration ./...

lint:
	golangci-lint run ./...

check: lint test build

.PHONY: build test test-integration lint check licenses release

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

# Copies the license texts of vendor/ into what baseveo licenses prints: run it after go mod vendor.
licenses:
	go test ./internal/licenses -run TestModulesMatchVendor -update

# Release binaries for every supported platform, in dist/<VERSION>/ with SHA256SUMS. VERSION
# is the git tag, such as v0.3.0: the CLI then runs the service images of that same tag.
PLATFORMS := darwin/amd64 darwin/arm64 linux/amd64 linux/arm64 windows/amd64

release:
	@test -n "$(VERSION)" || (echo "VERSION is required, such as make release VERSION=v0.3.0" && exit 1)
	mkdir -p dist/$(VERSION)
	for platform in $(PLATFORMS); do \
		os=$${platform%/*}; arch=$${platform#*/}; extension=; \
		if [ "$$os" = windows ]; then extension=.exe; fi; \
		CGO_ENABLED=0 GOOS=$$os GOARCH=$$arch go build -trimpath \
			-ldflags "-s -w -X main.version=$(VERSION)" \
			-o dist/$(VERSION)/baseveo_$(VERSION)_$${os}_$${arch}$$extension ./cmd/baseveo || exit 1; \
	done
	cd dist/$(VERSION) && shasum -a 256 baseveo_* > SHA256SUMS

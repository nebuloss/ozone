BINARIES := ozone ozonectl
DIST     := dist
VERSION  ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)

PLATFORMS := linux/amd64 linux/arm64

PKG     := github.com/nebuloss/ozone/internal/version
LDFLAGS := -s -w -buildid= -X $(PKG).Version=$(VERSION)
# -trimpath and -buildvcs=false keep paths and git state out of the binary,
# so the same source and VERSION give the same bytes (CI checks it).
GOFLAGS := -trimpath -buildvcs=false

.PHONY: all build test vet fmt fmt-check tidy verify dist-all clean

all: verify build

## build: dist/ozone (the agent) and dist/ozonectl (the controller)
build:
	@mkdir -p $(DIST)
	@set -e; for b in $(BINARIES); do \
		CGO_ENABLED=0 go build $(GOFLAGS) -ldflags '$(LDFLAGS)' -o $(DIST)/$$b ./cmd/$$b; \
	done

test:
	CGO_ENABLED=1 go test -race -count=1 ./...

vet:
	go vet ./...

fmt:
	gofmt -l -w .

fmt-check:
	@out="$$(gofmt -l .)"; if [ -n "$$out" ]; then echo "not gofmt-ed:"; echo "$$out"; exit 1; fi

tidy:
	go mod tidy

## verify: the checks CI runs, without modifying anything
verify: fmt-check vet test

## dist-all: one archive per platform, plus a checksum file
dist-all:
	@rm -rf $(DIST) && mkdir -p $(DIST)
	@set -e; for platform in $(PLATFORMS); do \
		os=$${platform%%/*}; arch=$${platform##*/}; \
		name=ozone_$(VERSION)_$${os}_$${arch}; stage=$(DIST)/$$name; \
		mkdir -p $$stage; echo "building $$os/$$arch"; \
		for b in $(BINARIES); do \
			CGO_ENABLED=0 GOOS=$$os GOARCH=$$arch \
				go build $(GOFLAGS) -ldflags '$(LDFLAGS)' -o $$stage/$$b ./cmd/$$b; \
		done; \
		cp README.md $$stage/; cp -r deploy $$stage/deploy; \
		tar -C $(DIST) --sort=name --owner=0 --group=0 --numeric-owner \
			--mtime='1970-01-01 00:00:00Z' -czf $(DIST)/$$name.tar.gz $$name; \
		rm -rf $$stage; \
	done
	@cd $(DIST) && sha256sum ozone_*.tar.gz > ozone_$(VERSION)_checksums.txt

clean:
	rm -rf $(DIST)

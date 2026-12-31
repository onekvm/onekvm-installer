export GOWORK := off
export CGO_ENABLED := 0
export GOFLAGS := -mod=vendor

VERSION := $(shell sed -n 's/^var Version = "\(.*\)"/\1/p' internal/buildinfo/version.go)
NANOKVM_PREVIEW_VERSION := 0.1.9-preview-r1
ARCHITECTURES := riscv64 arm64
GO ?= go
export IMAGE_PUBLISHER_CERTS_PEM
publisher-ldflags = -s -w -X github.com/onekvm/onekvm-installer/internal/installer.publisherTrustBase64=$$(printf '%s' "$$IMAGE_PUBLISHER_CERTS_PEM" | base64 | tr -d '\n')

.PHONY: help version build test check release package package-nanokvm-preview clean
.DEFAULT_GOAL := help

help:
	@echo 'make build    Build the installer for this machine'
	@echo 'make test     Run Go tests and vet (including bootstrap tests)'
	@echo 'make check    Check formatting, shell syntax, tests and vet'
	@echo 'make release  Build Linux riscv64 and arm64 binaries'
	@echo 'make package  Create dist/v$(VERSION)/ release assets'
	@echo 'make package-nanokvm-preview PREVIEW_CERT=publisher.pem  Package the RISC-V preview'
	@echo 'make clean    Remove dist/'

version:
	@echo '$(VERSION)'

build:
	$(GO) build -trimpath -ldflags="$(publisher-ldflags)" -o dist/onekvm-installer ./cmd/onekvm-installer
test:
	$(GO) test -tags=onekvm_test ./...
	$(GO) vet -tags=onekvm_test ./...
check:
	@test -z "$$(gofmt -l cmd internal)" || { gofmt -l cmd internal; exit 1; }
	sh -n onekvm.sh
	sh -n scripts/package.sh
	$(MAKE) test
release:
	@set -e; for architecture in $(ARCHITECTURES); do \
		echo "Building Linux $$architecture"; \
		GOOS=linux GOARCH=$$architecture $(GO) build -trimpath -ldflags="$(publisher-ldflags)" \
			-o dist/onekvm-installer-linux-$$architecture ./cmd/onekvm-installer; \
	done
package: release
	sh scripts/package.sh "$(VERSION)"
package-nanokvm-preview:
	@set -eu; \
		cert=$$(openssl x509 -in "$${PREVIEW_CERT:?set PREVIEW_CERT to the NanoKVM preview publisher certificate}" -outform PEM); \
		printf '%s\n' "$$cert" | openssl x509 -noout -text | grep -q 'ASN1 OID: prime256v1' || \
			{ echo 'Expected a P-256 preview publisher certificate' >&2; exit 1; }; \
		IMAGE_PUBLISHER_CERTS_PEM="$$cert"; \
		GOOS=linux GOARCH=riscv64 $(GO) build -trimpath \
			-ldflags="$(publisher-ldflags) -X github.com/onekvm/onekvm-installer/internal/buildinfo.Version=$(NANOKVM_PREVIEW_VERSION)" \
			-o dist/nanokvm-preview/onekvm-installer-linux-riscv64 ./cmd/onekvm-installer
	sh scripts/package.sh "$(NANOKVM_PREVIEW_VERSION)" nanokvm-preview
clean:
	rm -rf dist

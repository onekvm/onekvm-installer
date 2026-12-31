export GOWORK := off
export CGO_ENABLED := 0
export GOFLAGS := -mod=vendor

VERSION := $(shell sed -n 's/^var Version = "\(.*\)"/\1/p' internal/buildinfo/version.go)
PREVIEW_VERSION ?= $(VERSION)-preview
PREVIEW_URL ?= https://tmp-file.onekvm.org/nanokvm/preview
export PREVIEW_CERT_RISCV64 PREVIEW_CERT_ARM64 PREVIEW_URL PREVIEW_VERSION
ARCHITECTURES := riscv64 arm64
GO ?= go
export IMAGE_PUBLISHER_CERTS_PEM
publisher-ldflags = -s -w -X github.com/onekvm/onekvm-installer/internal/installer.publisherTrustBase64=$$(printf '%s' "$$IMAGE_PUBLISHER_CERTS_PEM" | base64 | tr -d '\n')

.PHONY: help version build test check release package package-preview clean
.DEFAULT_GOAL := help

help:
	@echo 'make build    Build the installer for this machine'
	@echo 'make test     Run Go tests and vet (including bootstrap tests)'
	@echo 'make check    Check formatting, shell syntax, tests and vet'
	@echo 'make release  Build Linux riscv64 and arm64 binaries'
	@echo 'make package  Create dist/v$(VERSION)/ release assets'
	@echo 'make package-preview  Package both architectures with PREVIEW_CERT_RISCV64 and PREVIEW_CERT_ARM64'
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
package-preview:
	@set -eu; \
		: "$${PREVIEW_CERT_RISCV64:?set PREVIEW_CERT_RISCV64}" "$${PREVIEW_CERT_ARM64:?set PREVIEW_CERT_ARM64}"; \
		for architecture in $(ARCHITECTURES); do \
			case $$architecture in \
				riscv64) file=$$PREVIEW_CERT_RISCV64 ;; \
				arm64) file=$$PREVIEW_CERT_ARM64 ;; \
				*) echo "Missing preview certificate for $$architecture" >&2; exit 1 ;; \
			esac; \
			cert=$$(openssl x509 -in "$$file" -outform PEM); \
			printf '%s\n' "$$cert" | openssl x509 -noout -text | grep -q 'ASN1 OID: prime256v1' || \
				{ echo "Expected a P-256 preview certificate for $$architecture" >&2; exit 1; }; \
			IMAGE_PUBLISHER_CERTS_PEM="$$cert"; \
			GOOS=linux GOARCH=$$architecture $(GO) build -trimpath \
				-ldflags="$(publisher-ldflags) -X github.com/onekvm/onekvm-installer/internal/buildinfo.Version=$$PREVIEW_VERSION -X github.com/onekvm/onekvm-installer/internal/buildinfo.PreviewURL=$$PREVIEW_URL" \
				-o dist/preview-bin/onekvm-installer-linux-$$architecture ./cmd/onekvm-installer; \
		done
	sh scripts/package.sh "$$PREVIEW_VERSION" preview
clean:
	rm -rf dist

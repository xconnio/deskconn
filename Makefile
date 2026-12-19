# Router the binaries connect to by default, e.g. `make build CLOUD_QUIC_ADDRESS=127.0.0.1:8081`
CLOUD_QUIC_ADDRESS ?=
LDFLAGS := $(if $(CLOUD_QUIC_ADDRESS),-X github.com/xconnio/deskconn/internal/common.cloudQUICAddress=$(CLOUD_QUIC_ADDRESS))

# The SDK installer configures pkg-config; an explicit SDK directory is optional.
ifdef XCONN_SDK_DIR
export PKG_CONFIG_PATH := $(abspath $(XCONN_SDK_DIR))/lib/pkgconfig$(if $(PKG_CONFIG_PATH),:$(PKG_CONFIG_PATH))
endif
export CGO_ENABLED := 1

.PHONY: native-check native-sdk
native-check:
	@pkg-config --exists xconn || (echo "Run make native-sdk once; see docs/native-xconn.md"; exit 1)

native-sdk:
	@set -e; script=$$(mktemp); \
	trap 'rm -f "$$script"' EXIT; \
	curl -fLsS https://raw.githubusercontent.com/xconnio/xconn/v0.10.0/scripts/install-xconn-sdk.sh -o "$$script"; \
	sh "$$script"

# 'desk' is reserved by Windows for Display Settings (desk.cpl) and can't be safely
# overridden (see install.ps1), so there's no 'desk' built on Windows - use the
# 'deskconn' binary itself there.
BIN_DIR ?= bin

ifeq ($(OS),Windows_NT)
DESKCONN_BIN := $(BIN_DIR)/deskconn.exe
else
DESKCONN_BIN := $(BIN_DIR)/deskconn
endif

test: native-check
	go test -count=1 ./... -v

.PHONY: lint format

lint:
	golangci-lint run

format:
	golangci-lint fmt
	golangci-lint run --fix

release-snapshot:
	goreleaser release --snapshot --clean

release-check:
	goreleaser check

# One binary: the CLI, and with "serve managed|standalone|privileged" the user daemon or the
# privileged helper. desk is built as a copy (rather than symlinked) so this works under whichever
# shell make ends up using, including cmd.exe on Windows. On Windows, it also fetches the Wintun
# driver "deskconn vpn connect" needs next to the binary, as installs have it.
build: native-check
	go build -ldflags "$(LDFLAGS)" -o $(DESKCONN_BIN) github.com/xconnio/deskconn/cmd/deskconn
ifneq ($(OS),Windows_NT)
	cp $(DESKCONN_BIN) $(BIN_DIR)/desk
else
	powershell -NoProfile -ExecutionPolicy Bypass -File scripts/fetch-wintun.ps1 -Dest "$(BIN_DIR)"

endif

run-userd:
	go run github.com/xconnio/deskconn/cmd/deskconn serve managed

run-desk:
	go run github.com/xconnio/deskconn/cmd/deskconn

.PHONY: install
ifeq ($(OS),Windows_NT)
install:
	powershell -ExecutionPolicy Bypass -File install.ps1
else
install:
	sh install.sh
endif

# Fully static Linux executable; needs the host's static libc libraries.
.PHONY: native-sdk-static build-static
native-sdk-static: native-sdk

build-static: native-check
	@test "$$(uname -s)" = Linux || (echo "Fully static builds support Linux only"; exit 1)
	@pkg-config --exists xconn-static || (echo "Run make native-sdk to install the static SDK"; exit 1)
	go build -a -tags xconn_static,netgo,osusergo -ldflags "$(LDFLAGS) -linkmode external -extldflags '-static -Wl,--gc-sections'" -o $(DESKCONN_BIN) github.com/xconnio/deskconn/cmd/deskconn
	cp $(DESKCONN_BIN) $(BIN_DIR)/desk

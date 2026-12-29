# Change these variables as necessary.
MAIN_PACKAGE_PATH := ./main.go
TMP_DIR := ./tmp
BINARY_NAME := asset-dumper

# ==================================================================================== #
# HELPERS
# ==================================================================================== #

.PHONY: prepare
prepare:
	mkdir -p "${TMP_DIR}/bin"

## help: print this help message
.PHONY: help
help:
	@echo 'Usage:'
	@sed -n 's/^##//p' ${MAKEFILE_LIST} | column -t -s ':' | sed -e 's/^/ /'

.PHONY: confirm
confirm:
	@echo -n 'Are you sure? [y/N] ' && read ans && [ $${ans:-N} = y ]

.PHONY: no-dirty
no-dirty:
	git diff --exit-code

# ==================================================================================== #
# QUALITY CONTROL
# ==================================================================================== #

## tidy: format code and tidy modfile
.PHONY: tidy
tidy:
	task fmt
	task tidy

## audit: run quality control checks
.PHONY: audit
audit:
	task quality
	task vulncheck

# ==================================================================================== #
# DEVELOPMENT
# ==================================================================================== #

## test: run unit tests with race detector and cross-package coverage
.PHONY: test
test:
	task test:cover

## build: build the application
.PHONY: build
build:
	task build:bin MAIN_PACKAGE_PATH="${MAIN_PACKAGE_PATH}" TMP_DIR="${TMP_DIR}" BINARY_NAME="${BINARY_NAME}"

## run: run the application
.PHONY: run
run: build
	"${TMP_DIR}/bin/${BINARY_NAME}"

# ==================================================================================== #
# OPERATIONS
# ==================================================================================== #

## push: push changes to the remote Git repository
.PHONY: push
push: audit no-dirty
	git push

## production/build: build the Linux amd64 application binary
.PHONY: production/build
production/build:
	task build:production MAIN_PACKAGE_PATH="${MAIN_PACKAGE_PATH}" TMP_DIR="${TMP_DIR}" BINARY_NAME="${BINARY_NAME}"

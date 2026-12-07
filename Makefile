GO ?= go
APP_NAME := ocloud
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
COVERAGE_FILE := coverage.out
COVERAGE_THRESHOLD ?= 95
DIST_DIR := dist
PLATFORMS ?= linux/amd64 linux/arm64 darwin/amd64 darwin/arm64
# Linux CI has sha256sum; macOS ships shasum instead.
SHA256 ?= $(shell command -v sha256sum >/dev/null 2>&1 && echo sha256sum || echo "shasum -a 256")

.PHONY: help build install dist fmt vet lint test tidy-check coverage check-coverage coverage-funcs check-fixtures smoke

help: ## Show the targets
	@grep -E '^[a-zA-Z0-9_-]+:.*?## ' $(MAKEFILE_LIST) | awk 'BEGIN {FS = ":.*?## "}; {printf "  %-16s %s\n", $$1, $$2}'

build: ## Build ./ocloud
	$(GO) build -ldflags "-X main.version=$(VERSION)" -o $(APP_NAME) .

install: build ## Install ocloud into $GOPATH/bin
	$(GO) install -ldflags "-X main.version=$(VERSION)" .

dist: ## Build the release tarballs and SHA256SUMS into dist/
	rm -rf $(DIST_DIR)
	mkdir -p $(DIST_DIR)
	cp LICENSE $(DIST_DIR)/
	for platform in $(PLATFORMS); do \
		os=$${platform%/*}; arch=$${platform#*/}; \
		echo "building $(DIST_DIR)/$(APP_NAME)_$(VERSION)_$${os}_$${arch}.tar.gz"; \
		CGO_ENABLED=0 GOOS=$$os GOARCH=$$arch \
			$(GO) build -trimpath -ldflags "-s -w -X main.version=$(VERSION)" -o $(DIST_DIR)/$(APP_NAME) . || exit 1; \
		tar -czf $(DIST_DIR)/$(APP_NAME)_$(VERSION)_$${os}_$${arch}.tar.gz -C $(DIST_DIR) $(APP_NAME) LICENSE || exit 1; \
		rm $(DIST_DIR)/$(APP_NAME); \
	done
	rm $(DIST_DIR)/LICENSE
	cd $(DIST_DIR) && $(SHA256) *.tar.gz > SHA256SUMS
	cat $(DIST_DIR)/SHA256SUMS

fmt: ## Format the code
	gofmt -w .

vet: ## Run go vet
	$(GO) vet ./...

lint: ## Run golangci-lint
	golangci-lint run ./...

test: check-fixtures ## Run the unit tests (CI runs this)
	$(GO) test ./... -race

tidy-check: ## Fail if go.mod or go.sum is not tidy
	$(GO) mod tidy -diff

coverage: ## Print total coverage
	$(GO) test ./... -coverprofile=$(COVERAGE_FILE) -covermode=atomic
	$(GO) tool cover -func=$(COVERAGE_FILE) | tail -1

coverage-funcs: coverage ## List functions under 100% coverage
	@$(GO) tool cover -func=$(COVERAGE_FILE) | awk '$$3 != "100.0%" && $$1 != "total:"'

check-coverage: coverage ## Fail below COVERAGE_THRESHOLD
	@total=$$($(GO) tool cover -func=$(COVERAGE_FILE) | tail -1 | awk '{print $$3}' | tr -d '%'); \
	echo "total coverage: $$total%"; \
	awk -v total="$$total" -v min="$(COVERAGE_THRESHOLD)" 'BEGIN { if (total+0 < min+0) { printf "coverage %.1f%% below threshold %d%%\n", total, min; exit 1 } }'

check-fixtures: ## Fail if fixtures contain lab data or secrets
	./hack/check-fixtures.sh

smoke: build ## Run the offline smoke test
	./$(APP_NAME) version
	./$(APP_NAME) --help >/dev/null

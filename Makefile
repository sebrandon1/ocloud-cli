GO ?= go
APP_NAME := ocloud
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
COVERAGE_FILE := coverage.out
COVERAGE_THRESHOLD ?= 95
COVERAGE_FLOOR ?= 85
DIST_DIR := dist
PLATFORMS ?= linux/amd64 linux/arm64 darwin/amd64 darwin/arm64
# Linux CI has sha256sum; macOS ships shasum instead.
SHA256 ?= $(shell command -v sha256sum >/dev/null 2>&1 && echo sha256sum || echo "shasum -a 256")

.PHONY: help build install dist fmt vet lint test tidy-check coverage check-coverage coverage-funcs check-fixtures check-schema schema smoke smoke-test

help: ## Show the targets
	@grep -E '^[a-zA-Z0-9_-]+:.*?## ' $(MAKEFILE_LIST) | awk 'BEGIN {FS = ":.*?## "}; {printf "  %-16s %s\n", $$1, $$2}'

# Installs the stamped build, so the checkout's `git describe` version is what
# the installed command reports.
INSTALL_DIR ?= $(or $(shell $(GO) env GOBIN),$(shell $(GO) env GOPATH)/bin)

build: ## Build ./ocloud
	$(GO) build -ldflags "-X main.version=$(VERSION)" -o $(APP_NAME) .

install: build ## Install ocloud into $GOBIN, or $GOPATH/bin
	mkdir -p $(INSTALL_DIR)
	install -m 0755 $(APP_NAME) $(INSTALL_DIR)/$(APP_NAME)

schema: ## Regenerate schema.json from the live command tree
	$(GO) run . schema > schema.json

check-schema: ## Fail if schema.json is stale
	@tmp=$$(mktemp); trap 'rm -f $$tmp' EXIT; \
	$(GO) run . schema > $$tmp; \
	diff -u schema.json $$tmp

dist: schema ## Build the release tarballs and SHA256SUMS into dist/
	rm -rf $(DIST_DIR)
	mkdir -p $(DIST_DIR)
	cp LICENSE schema.json SKILL.md $(DIST_DIR)/
	for platform in $(PLATFORMS); do \
		os=$${platform%/*}; arch=$${platform#*/}; \
		echo "building $(DIST_DIR)/$(APP_NAME)_$(VERSION)_$${os}_$${arch}.tar.gz"; \
		CGO_ENABLED=0 GOOS=$$os GOARCH=$$arch \
			$(GO) build -trimpath -ldflags "-s -w -X main.version=$(VERSION)" -o $(DIST_DIR)/$(APP_NAME) . || exit 1; \
		tar -czf $(DIST_DIR)/$(APP_NAME)_$(VERSION)_$${os}_$${arch}.tar.gz -C $(DIST_DIR) $(APP_NAME) LICENSE schema.json SKILL.md || exit 1; \
		rm $(DIST_DIR)/$(APP_NAME); \
	done
	rm $(DIST_DIR)/LICENSE $(DIST_DIR)/schema.json $(DIST_DIR)/SKILL.md
	cd $(DIST_DIR) && $(SHA256) *.tar.gz > SHA256SUMS
	cat $(DIST_DIR)/SHA256SUMS

fmt: ## Format the code
	gofmt -w .

vet: ## Run go vet
	$(GO) vet ./...

lint: ## Run golangci-lint
	golangci-lint run ./...

TEST_FLAGS ?= -race -count=1

test: check-fixtures check-schema ## Run the unit tests once, writing the coverage profile
	$(GO) test ./... $(TEST_FLAGS) -covermode=atomic -coverprofile=$(COVERAGE_FILE)

tidy-check: ## Fail if go.mod or go.sum is not tidy
	$(GO) mod tidy -diff

coverage: test ## Print total and per-package coverage
	@./hack/check-coverage.sh --report $(COVERAGE_FILE)

coverage-funcs: test ## List functions under 100% coverage
	@$(GO) tool cover -func=$(COVERAGE_FILE) | awk '$$3 != "100.0%" && $$1 != "total:"'

check-coverage: test ## Fail below COVERAGE_THRESHOLD overall or COVERAGE_FLOOR per package
	@./hack/check-coverage.sh --threshold $(COVERAGE_THRESHOLD) --floor $(COVERAGE_FLOOR) $(COVERAGE_FILE)

check-fixtures: ## Fail if fixtures contain lab data or secrets
	./hack/check-fixtures.sh

smoke: build ## Run the offline smoke test
	./$(APP_NAME) version
	./$(APP_NAME) --help >/dev/null
	./$(APP_NAME) completion bash >/dev/null

smoke-test: build ## Drive the binary against a cluster (needs a kubeconfig; --offline skips)
	./hack/smoke-test.sh

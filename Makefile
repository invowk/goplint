# goplint - a go/analysis linter enforcing DDD Value Type conventions.

GOCMD ?= go
GOBUILD := $(GOCMD) build
BUILD_DIR := bin
GOLANGCI_LINT := GO_CMD="$(GOCMD)" ./scripts/golangci-lint.sh

$(BUILD_DIR):
	mkdir -p $(BUILD_DIR)

.PHONY: clean
clean:
	rm -rf $(BUILD_DIR)

# ---------------------------------------------------------------------------
# Lint (normalized golangci-lint gate)
# ---------------------------------------------------------------------------

.PHONY: lint lint-fmt lint-config-verify lint-linters
lint: lint-config-verify lint-fmt
	$(GOLANGCI_LINT) run

lint-fmt:
	$(GOLANGCI_LINT) fmt

lint-config-verify:
	$(GOLANGCI_LINT) config-verify

lint-linters:
	$(GOLANGCI_LINT) linters

# ---------------------------------------------------------------------------
# Build and test
# ---------------------------------------------------------------------------

.PHONY: build-goplint
build-goplint: $(BUILD_DIR)
	@echo "Building goplint..."
	$(GOBUILD) -buildvcs=false -trimpath -o $(BUILD_DIR)/goplint .

.PHONY: test test-race
test:
	$(GOCMD) test -count=1 -timeout=15m ./...

test-race:
	$(GOCMD) test -race -count=1 -timeout=20m ./...

# ---------------------------------------------------------------------------
# Self-scan (dogfood): goplint applied to its own module
# ---------------------------------------------------------------------------

.PHONY: check-types check-types-json check-types-all check-types-all-json
check-types: build-goplint
	@echo "Checking primitive type usage..."
	./$(BUILD_DIR)/goplint -config=exceptions.toml ./...

check-types-json: build-goplint
	./$(BUILD_DIR)/goplint -json -config=exceptions.toml ./... 2>/dev/null || true

check-types-all: build-goplint
	@echo "Checking DDD type compliance (all modes)..."
	./$(BUILD_DIR)/goplint -check-all -config=exceptions.toml ./...

check-types-all-json: build-goplint
	./$(BUILD_DIR)/goplint -check-all -json -config=exceptions.toml ./... 2>/dev/null || true

# ---------------------------------------------------------------------------
# Soundness-assurance gates (6 non-overlapping gates)
# ---------------------------------------------------------------------------

.PHONY: check-goplint-soundness check-goplint-protocol-oracle-scheduled check-goplint-determinism check-goplint-targeted-mutation check-goplint-dogfood check-goplint-benchmarks check-baseline check-goplint-exceptions update-baseline
check-goplint-soundness: \
	test-race \
	check-goplint-protocol-oracle-scheduled \
	check-goplint-determinism \
	check-goplint-targeted-mutation \
	check-goplint-dogfood \
	check-goplint-benchmarks

check-goplint-protocol-oracle-scheduled:
	GOPLINT_PROTOCOL_ORACLE_PROFILE=scheduled $(GOCMD) test -count=1 -timeout=15m ./goplint -run '^TestProtocolOracleScheduledGeneratedGo$$'

check-goplint-determinism:
	./scripts/check-protocol-determinism.sh

check-goplint-targeted-mutation:
	$(GOCMD) run ./cmd/targeted-mutation -profile testdata/mutation/profiles/blocking-v2.json

check-goplint-dogfood: build-goplint
	@set -eu; \
	audit_dir="$$(mktemp -d "$${TMPDIR:-/tmp}/goplint-audit-XXXXXX")"; \
	trap 'rm -rf "$$audit_dir"' EXIT INT TERM; \
	audit_file="$$audit_dir/audit.json"; \
	$(GOCMD) run ./cmd/repository-audit -mode produce -output "$$audit_file" >/dev/null && \
	$(GOCMD) run ./cmd/repository-audit -mode baseline -output "$$audit_file" && \
	$(GOCMD) run ./cmd/repository-audit -mode exceptions -output "$$audit_file" && \
	$(GOCMD) run ./cmd/repository-audit -mode review-dates

check-goplint-benchmarks:
	./scripts/check-cfg-bench-thresholds.sh

# Check for self-scan regressions against the committed baseline.
# Reports only NEW findings not present in baseline.toml. Exit code 0 = clean.
check-baseline: build-goplint
	@echo "Checking goplint baseline..."
	$(GOCMD) run ./cmd/repository-audit -mode baseline

# Audit goplint exception governance.
check-goplint-exceptions: build-goplint
	@echo "Auditing goplint stale exceptions..."
	$(GOCMD) run ./cmd/repository-audit -mode exceptions
	@echo "Auditing goplint exception review dates..."
	$(GOCMD) run ./cmd/repository-audit -mode review-dates

# Update the self-scan baseline from the current module state.
update-baseline: build-goplint
	@echo "Updating goplint baseline..."
	./$(BUILD_DIR)/goplint -test=false -check-all -check-enum-sync -update-baseline=baseline.toml -config=exceptions.toml ./...
	@echo "Baseline updated: baseline.toml"

# Check SPDX license headers in all Go files
.PHONY: license-check
license-check:
	@echo "Checking SPDX license headers..."
	@missing=0; \
	for file in $$(find . -name "*.go" -type f); do \
		if ! head -1 "$$file" | grep -q "SPDX-License-Identifier: MPL-2.0"; then \
			echo "Missing SPDX header: $$file"; \
			missing=$$((missing + 1)); \
		fi; \
	done; \
	if [ $$missing -gt 0 ]; then \
		echo ""; \
		echo "ERROR: $$missing file(s) missing SPDX license header"; \
		echo "All Go source files must start with: // SPDX-License-Identifier: MPL-2.0"; \
		exit 1; \
	else \
		echo "All Go files have proper SPDX license headers."; \
	fi

# Check that all Go files stay under the 1000-line limit
.PHONY: check-file-length
check-file-length:
	./scripts/check-file-length.sh

# Cross-compile and vet for Windows to catch platform-divergent code early
.PHONY: check-windows-build
check-windows-build:
	@echo "[1/2] Cross-compiling for windows/amd64..."
	GOOS=windows GOARCH=amd64 $(GOCMD) build ./...
	@echo "[2/2] Vetting for windows/amd64..."
	GOOS=windows GOARCH=amd64 $(GOCMD) vet ./...

# ---------------------------------------------------------------------------
# Mutation testing (advisory go-mutesting profile; blocking targeted mutation
# is a soundness gate, see check-goplint-targeted-mutation)
# ---------------------------------------------------------------------------

MUTATION_MODULE ?= goplint
MUTATION_BASE_REF ?= origin/main
MUTATION_MODE ?= advisory
MUTATION_REPORT_DIR ?= artifacts/mutation

.PHONY: mutation-dry-run mutation-pr mutation-full mutation-baseline-update mutation-rerun
mutation-dry-run:
	@./scripts/mutation.sh dry-run --module "$(MUTATION_MODULE)" --report-dir "$(MUTATION_REPORT_DIR)"

mutation-pr:
	@./scripts/mutation.sh pr --module "$(MUTATION_MODULE)" --base "$(MUTATION_BASE_REF)" --mode "$(MUTATION_MODE)" --report-dir "$(MUTATION_REPORT_DIR)"

mutation-full:
	@./scripts/mutation.sh full --module "$(MUTATION_MODULE)" --mode "$(MUTATION_MODE)" --report-dir "$(MUTATION_REPORT_DIR)"

mutation-baseline-update:
	@./scripts/mutation.sh baseline-update --module "$(MUTATION_MODULE)" --report-dir "$(MUTATION_REPORT_DIR)"

mutation-rerun:
	@test -n "$(MUTATION_MUTANT_ID)" || { echo "MUTATION_MUTANT_ID is required"; exit 2; }
	@MUTATION_MUTANT_ID="$(MUTATION_MUTANT_ID)" ./scripts/mutation.sh rerun --module "$(MUTATION_MODULE)" --mutant-id "$(MUTATION_MUTANT_ID)" --report-dir "$(MUTATION_REPORT_DIR)"

# Lint shell scripts with shellcheck (optional tool)
SHELLCHECK := $(shell command -v shellcheck 2>/dev/null)

.PHONY: lint-scripts
lint-scripts:
	@echo "Linting shell scripts..."
ifdef SHELLCHECK
	shellcheck scripts/*.sh
else
	@echo "  (shellcheck not found, skipping shell script linting)"
endif

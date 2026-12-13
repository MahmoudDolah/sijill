# Sijill build targets. See CLAUDE.md "Commands".

GOLANGCI_LINT_VERSION := v2.15.0
GOVULNCHECK_VERSION   := v1.11.0
BIN                   := $(CURDIR)/bin
GOLANGCI_LINT         := $(BIN)/golangci-lint

.PHONY: all build test lint conformance spike spec-check eval tools vuln clean

all: build test lint

build:
	CGO_ENABLED=0 go build -o $(BIN)/sijill ./cmd/sijill

test:
	go test -race ./...

lint: $(GOLANGCI_LINT)
	$(GOLANGCI_LINT) run

# The conformance suite (SPEC §13) arrives in M1 under internal/conformance.
conformance:
	@if [ -d internal/conformance ]; then go test -race ./internal/conformance/...; \
	else echo "conformance: no suite yet (internal/conformance arrives in M1)"; fi

# M0 driver spike, both candidates. mattn needs cgo and the sqlite_fts5 tag.
spike:
	CGO_ENABLED=1 go test -race -tags sqlite_fts5 -v ./internal/store/spike/

# The Python spec checks (DDL behavior, schema samples, cross-file consistency).
spec-check:
	python3 spec/checks/test_ddl.py spec/schemas/sqlite.sql
	uv run --no-project --with jsonschema python spec/checks/check_spec.py .

# The eval harness (eval/, Python + uv). `make eval` runs its tests; see
# eval/README.md for reproducing results (make -C eval ablate ...).
eval:
	$(MAKE) -C eval

tools: $(GOLANGCI_LINT)

# Known vulnerabilities in the code paths the binary uses.
vuln:
	go run golang.org/x/vuln/cmd/govulncheck@$(GOVULNCHECK_VERSION) ./...

# Installs the pinned golangci-lint into ./bin so local and CI versions match.
$(GOLANGCI_LINT):
	GOBIN=$(BIN) go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_LINT_VERSION)

clean:
	rm -rf $(BIN)

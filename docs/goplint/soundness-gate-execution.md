# Goplint soundness-gate execution

The goplint verification suite consists of six non-overlapping soundness gates
orchestrated via [`Makefile`](../../Makefile), plus repository hygiene targets.

## Soundness gates (`make check-goplint-soundness`)

`make check-goplint-soundness` runs six independent gates in sequence:

| Gate target | What it executes | Claim |
|---|---|---|
| `test-race` | `go test -race -count=1 -timeout=20m ./...` | Runs all unit, integration, protocol, oracle, fuzz-seed, and audit tests under the Go race detector |
| `check-goplint-protocol-oracle-scheduled` | `GOPLINT_PROTOCOL_ORACLE_PROFILE=scheduled go test -count=1 -timeout=15m ./goplint -run '^TestProtocolOracleScheduledGeneratedGo$'` | Runs the manifest-derived strict-superset generated-Go oracle comparison against the reference interpreter |
| `check-goplint-determinism` | `./scripts/check-protocol-determinism.sh` | Verifies byte-identical normalized findings, facts, witnesses, summaries, and refinement evidence across repeated runs and reordered inputs |
| `check-goplint-targeted-mutation` | `go run ./cmd/targeted-mutation -profile testdata/mutation/profiles/blocking-v2.json` | Requires every configured mutant to pass clean controls, compile, fail at its declared structured assertion-level mismatch (repeatedly), restore cleanly, and pass post-controls |
| `check-goplint-dogfood` | `make build-goplint` + `go run ./cmd/repository-audit` (`produce` once, then `baseline`, `exceptions`, `review-dates`) | Runs one canonical full-module scan and verifies zero unbaselined findings, zero stale exceptions, and zero overdue review dates |
| `check-goplint-benchmarks` | `./scripts/check-cfg-bench-thresholds.sh` | Runs benchmark-policy validation and five-sample solver/analyzer/full-scan timing, allocation, memory, and state-count certification against `bench/thresholds.toml` |

## Additional verification targets

```bash
make test                  # go test -count=1 -timeout=15m ./...
make lint                  # ./scripts/golangci-lint.sh (config-verify + fmt + run)
make check-file-length     # ./scripts/check-file-length.sh (all .go files <= 1000 lines)
make license-check         # all .go files start with // SPDX-License-Identifier: MPL-2.0
make check-windows-build   # GOOS=windows GOARCH=amd64 go build ./... && go vet ./...
make check-baseline        # standalone baseline regression check via cmd/repository-audit
make check-goplint-exceptions # standalone exceptions + review-dates check via cmd/repository-audit
make update-baseline       # regenerate baseline.toml from canonical --check-all --check-enum-sync scan
```

## Benchmark runner policies

`./scripts/check-cfg-bench-thresholds.sh` validates the selected TOML policy via
`go run ./cmd/benchmark-policy -manifest <file> -policy certification` and accepts:

- `--phase all|algorithms|full-scan` (default `all`);
- an explicit threshold manifest path (default `bench/thresholds.toml` or
  `GOPLINT_BENCH_THRESHOLDS`).
- Target overrides (`GOPLINT_SCAN_ROOT`, `GOPLINT_SCAN_BASELINE`,
  `GOPLINT_SCAN_EXCEPTIONS`, `GOPLINT_SCAN_PACKAGES`) for external consumer
  corpus benchmarking; threshold manifests themselves must reside inside the
  repository.

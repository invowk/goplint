# Goplint soundness-gate performance

This note documents the reviewed benchmark thresholds and performance structure
of `goplint`'s test suite and verification gates.

## Benchmark certification (`check-goplint-benchmarks`)

`./scripts/check-cfg-bench-thresholds.sh` runs five fresh samples using
`bench/thresholds.toml` (workstation class) or
`bench/thresholds.github-ubuntu-x64-4cpu.toml` (hosted CI class). Each run checks:

- Algorithm microbenchmarks (`BenchmarkCFGCastValidationChain`,
  `BenchmarkRecursiveInterprocTabulation`, etc.) for wall time, allocations,
  and bytes allocated per op;
- Generated-Go end-to-end oracle throughput;
- Repository full scan duration and peak RSS under `goplint -check-all`.

## Root performance & gate consolidation history

The gate suite previously relied on separate heavyweight certification layers
(`cmd/soundness-gate`, repeated race/repeat census runs, synthetic clean-tree
materialization, and duplicated audit passes). Those layers were consolidated
into six non-overlapping gates under `make check-goplint-soundness`:

1. `test-race`: single race-enabled pass across all module packages;
2. `check-goplint-protocol-oracle-scheduled`: strict-superset oracle pass;
3. `check-goplint-determinism`: 5x determinism check;
4. `check-goplint-targeted-mutation`: targeted causal mutation kill check (`blocking-v2`);
5. `check-goplint-dogfood`: single canonical audit scan shared across `baseline`,
   `exceptions`, and `review-dates`;
6. `check-goplint-benchmarks`: five-sample certification via `check-cfg-bench-thresholds.sh`.

In parallel, quadratic ($O(N^2)$) traversals in AST call/position lookup,
supergraph edge indexing, SSA value identity lookup, IFDS fact copying, and
per-callee summary caching were replaced with linear indexed lookups so both
the race test suite and full-repository analysis scale cleanly.

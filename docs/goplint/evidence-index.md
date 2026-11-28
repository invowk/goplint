# goplint Soundness Evidence Index

This index maps each canonical guarantee to a live production boundary and to
blocking proof surfaces verified in this repository.

| Guarantee | Live production boundary | Blocking proof surface |
|---|---|---|
| Exact category ownership and baseline policy | `diagnosticCategoryRegistry`, `semanticOwnerRegistry`, `routeProtocolCFADiagnostics` | `semantic_catalog_registry_test.go`, `semantic_spec_oracle_test.go`, `baseline_inconclusive_test.go` |
| Ordered evaluation of every relevant call | `protocolCallEvent`, `buildProtocolCallEventIndex`, interprocedural graph expansion | `cfa_call_events_test.go`, `protocol_correctness_regression_test.go`, `cfa_bench_test.go` |
| Path-sensitive deferred validation | constructor SSA identity, canonical procedure summaries, IFDS return effects | `protocol_review_gaps_blackbox_test.go`, `protocol_correctness_adversarial_test.go` |
| Escaping closure analysis | procedure index, SSA closure bindings, ordinary call/return edges | `cfa_integration_test.go`, `protocol_correctness_regression_test.go` |
| Conditional validation on the exact nil-result edge | `protocol_validation_program.go`, `protocol_validation_guards.go`, IFDS/IDE state | `protocol_oracle_e2e_test.go`, `protocol_correctness_adversarial_test.go` |
| SSA/object identity, alias kills, and result-slot correspondence | `protocol_identity.go`, `protocol_alias_analysis.go`, `protocol_alias_snapshot.go`, `protocol_alias_matcher.go`, `constructor_ssa_identity.go` | `constructor_ssa_identity_test.go`, `protocol_alias_analysis_test.go`, `protocol_alias_matcher_test.go`, `protocol_correctness_adversarial_test.go` |
| Unknown relevant effects remain conservative | call-site effect classification, uncertainty state, reporting route | `cfa_ifds_unresolved_test.go`, `inconclusive_surface_contract_test.go` |
| Finite summaries, recursion, and matched returns | `interprocProcedureSummary` procedure summaries, branching SSA summaries, realizable call/return tabulation | `protocol_summary_fact.go`, `protocol_summary_ssa.go`, `protocol_summary_conditional.go`, `protocol_summary_ssa_test.go`, `integration_test.go` (`TestConstructorValidatesCrossPackage`) |
| Exact witnesses and checked refinement | witness edges, direct SSA predicate evidence, refinement validation | `cfa_ssa_constraints.go`, `protocol_ssa_predicates.go`, `cfa_ssa_constraints_test.go`, `protocol_ssa_predicates_test.go`, `cfa_refinement_trace_test.go`, `cfa_refinement_analyzer_limits_test.go`, `check-goplint-protocol-oracle-scheduled` |
| Protocol uncertainty is unsuppressible | always-visible diagnostic sink, baseline parser/collector/updater | `baseline_inconclusive_test.go`, `make check-goplint-dogfood` |
| Reference semantics and generated-Go differential oracle | `internal/protocoloracle/` interpreter + source generator | `TestProtocolOracleScheduledGeneratedGo` (`make check-goplint-protocol-oracle-scheduled`) |
| Historical fuzz seeds prove declared properties | `goplint/testdata/fuzz/` corpus and decoder tests | `soundness_fuzz_seed_coverage_test.go` under `make test-race` |
| Mutations are causally killed | `cmd/targeted-mutation` + `testdata/mutation/profiles/blocking-v2.json` | `make check-goplint-targeted-mutation` |
| Finding IDs are global and layout-stable | `PackageScopedFindingID`, semantic AST keys, collision-safe collectors | `finding_test.go`, `baseline_test.go` |
| Directives are total and fail visibly | `collectDirectiveSites` and `directive_validation.go` | `directive_validation_test.go` |
| Deterministic output | analyzer facts/findings, IFDS worklist, summaries, witnesses, refinements | `make check-goplint-determinism` |
| Performance stays within reviewed limits | `cfa_bench_test.go`, `cmd/benchmark-policy`, `scripts/check-cfg-bench-thresholds.sh` | `make check-goplint-benchmarks` |
| Self-scan dogfood, baseline, and exception governance | `cmd/repository-audit`, `baseline.toml`, `exceptions.toml` | `make check-goplint-dogfood`, `make check-baseline`, `make check-goplint-exceptions` |

## Soundness commands

```bash
make check-goplint-soundness

make test-race
make check-goplint-protocol-oracle-scheduled
make check-goplint-determinism
make check-goplint-targeted-mutation
make check-goplint-dogfood
make check-goplint-benchmarks

make check-baseline
make check-goplint-exceptions
```

`make check-baseline` and `make check-goplint-exceptions` are also executed
together with a single shared repository scan inside `make check-goplint-dogfood`.
Neither surface can suppress a protocol inconclusive outcome.

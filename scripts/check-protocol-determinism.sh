#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
MODULE_DIR="$(cd "${SCRIPT_DIR}/.." && pwd)"

cd "${MODULE_DIR}"
echo "Checking byte-stable real-analyzer findings, facts, witnesses, summaries, and refinement evidence..."
go test -count=1 -timeout=5m ./goplint -run '^TestCategoryDeterminismEvidence$'
go test -count=5 -timeout=15m ./goplint \
  -run '^(TestRealAnalyzerDeterminismAcrossPackageFileAndScheduleOrder|TestProtocolDeterminismAcrossWorklistAndPackageOrder|TestRefinementEvidenceIsByteDeterministic)$'

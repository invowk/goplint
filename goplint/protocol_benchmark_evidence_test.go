// SPDX-License-Identifier: MPL-2.0

package goplint

import (
	"path/filepath"
	"testing"

	"github.com/invowk/goplint/internal/protocoloracle"
)

func TestEmitProtocolBenchmarkEvidence(t *testing.T) {
	t.Parallel()

	manifest, err := protocoloracle.LoadBoundsManifest(filepath.Join("..", "spec", "protocol-oracle-bounds.v1.json"))
	if err != nil {
		t.Fatalf("LoadBoundsManifest() error: %v", err)
	}
	programCount := 0
	if err := protocoloracle.Enumerate(manifest, func(protocoloracle.Program) error {
		programCount++
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if programCount != manifest.Blocking.ExpectedProgramCount || programCount == 0 {
		t.Fatalf("benchmark corpus count = %d, want %d", programCount, manifest.Blocking.ExpectedProgramCount)
	}
}

func TestGeneratedAnalyzerBenchmarkRejectsReferenceOnlyEvidence(t *testing.T) {
	t.Parallel()

	if err := validateGeneratedAnalyzerBenchmarkEvidence(1, generatedAnalyzerPipelineTrace{}); err == nil {
		t.Fatal("reference-only benchmark evidence satisfied the generated-analyzer contract")
	}
	pipeline := generatedAnalyzerPipelineTrace{}
	pipeline.add(requiredGeneratedAnalyzerPipeline()...)
	if err := validateGeneratedAnalyzerBenchmarkEvidence(1, pipeline); err != nil {
		t.Fatalf("complete generated-analyzer evidence rejected: %v", err)
	}
}

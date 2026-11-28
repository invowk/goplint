// SPDX-License-Identifier: MPL-2.0

package goplint

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"sync"
	"testing"

	"github.com/invowk/goplint/internal/protocoloracle"
	"github.com/invowk/goplint/internal/soundnessgate"
)

const (
	envProtocolOracleProfile = "GOPLINT_PROTOCOL_ORACLE_PROFILE"
	envProtocolOracleShard   = "GOPLINT_PROTOCOL_ORACLE_SHARD"
)

func TestProtocolOracleScheduledGeneratedGo(t *testing.T) {
	t.Parallel()

	profileName := os.Getenv(envProtocolOracleProfile)
	if profileName == "" {
		t.Skip("scheduled generated-Go oracle requires GOPLINT_PROTOCOL_ORACLE_PROFILE=scheduled")
	}
	if profileName != "scheduled" {
		t.Fatalf("%s = %q, want scheduled", envProtocolOracleProfile, profileName)
	}
	manifest, err := protocoloracle.LoadBoundsManifest(filepath.Join("..", "spec", "protocol-oracle-bounds.v1.json"))
	if err != nil {
		t.Fatalf("LoadBoundsManifest() error: %v", err)
	}
	profile := manifest.Scheduled
	shards := make([]int, 0, profile.Shards)
	shardValue := os.Getenv(envProtocolOracleShard)
	if shardValue == "" {
		for shard := range profile.Shards {
			shards = append(shards, shard)
		}
	} else {
		shard, parseErr := strconv.Atoi(shardValue)
		if parseErr != nil || shard < 0 || shard >= profile.Shards {
			t.Fatalf("%s = %q, want an integer in [0,%d)", envProtocolOracleShard, shardValue, profile.Shards)
		}
		shards = append(shards, shard)
	}

	type shardResult struct {
		counts       generatedComparisonCounts
		fingerprints []string
		observations []soundnessgate.ObservedMember
		err          error
	}
	shardResults := make([]shardResult, len(shards))
	workers := min(len(shards), max(1, runtime.GOMAXPROCS(0)))
	jobs := make(chan int, len(shards))
	for idx := range shards {
		jobs <- idx
	}
	close(jobs)
	var wg sync.WaitGroup
	for range workers {
		wg.Go(func() {
			for idx := range jobs {
				shard := shards[idx]
				expected, cardinalityErr := protocoloracle.ProfileShardCardinality(manifest, profileName, shard)
				if cardinalityErr != nil {
					shardResults[idx].err = fmt.Errorf("derive scheduled shard %d cardinality: %w", shard, cardinalityErr)
					continue
				}
				var out shardResult
				shardCount := 0
				enumErr := protocoloracle.EnumerateShard(manifest, profileName, shard, func(program protocoloracle.Program) error {
					counts, compareErr := compareGeneratedGoProgramErr(program, profile.MaxStates, "")
					if compareErr != nil {
						return compareErr
					}
					out.counts.add(counts)
					out.fingerprints = append(out.fingerprints, program.Fingerprint())
					out.observations = append(out.observations, soundnessgate.ObservedMember{
						PopulationID: "generated-programs",
						MemberID:     program.Fingerprint(),
					})
					shardCount++
					return nil
				})
				if enumErr != nil {
					shardResults[idx].err = fmt.Errorf("scheduled shard %d: %w", shard, enumErr)
					continue
				}
				if shardCount != expected || shardCount == 0 {
					shardResults[idx].err = fmt.Errorf("scheduled shard %d count = %d, want derived nonzero count %d", shard, shardCount, expected)
					continue
				}
				shardResults[idx] = out
			}
		})
	}
	wg.Wait()

	programCount := 0
	comparisonCounts := generatedComparisonCounts{}
	scheduledFingerprints := make(map[string]bool)
	programObservations := make([]soundnessgate.ObservedMember, 0, profile.ExpectedProgramCount)
	for _, res := range shardResults {
		if res.err != nil {
			t.Fatal(res.err)
		}
		comparisonCounts.add(res.counts)
		for _, fp := range res.fingerprints {
			scheduledFingerprints[fp] = true
		}
		programObservations = append(programObservations, res.observations...)
		programCount += len(res.observations)
	}
	if shardValue != "" {
		return
	}
	if programCount != profile.ExpectedProgramCount || programCount < profile.MinimumPrograms {
		t.Fatalf("scheduled corpus count = %d, want %d and at least %d", programCount, profile.ExpectedProgramCount, profile.MinimumPrograms)
	}
	blockingFingerprints := make(map[string]bool, manifest.Blocking.ExpectedProgramCount)
	if err := protocoloracle.Enumerate(manifest, func(program protocoloracle.Program) error {
		blockingFingerprints[program.Fingerprint()] = true
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(scheduledFingerprints) <= len(blockingFingerprints) {
		t.Fatalf("scheduled corpus contains %d programs, want a strict superset of blocking %d", len(scheduledFingerprints), len(blockingFingerprints))
	}
	for fingerprint := range blockingFingerprints {
		if !scheduledFingerprints[fingerprint] {
			t.Errorf("scheduled analyzer corpus omitted blocking program %s", fingerprint)
		}
	}
	if comparisonCounts.ViolationCases == 0 || comparisonCounts.InconclusiveCases == 0 {
		t.Fatalf("scheduled analyzer outcomes are vacuous: %+v", comparisonCounts)
	}
	observations := programObservations
	if comparisonCounts.ViolationCases > 0 {
		observations = append(observations, soundnessgate.ObservedMember{
			PopulationID: "protocol-categories",
			MemberID:     "violation",
		})
	}
	if comparisonCounts.InconclusiveCases > 0 {
		observations = append(observations, soundnessgate.ObservedMember{
			PopulationID: "protocol-categories",
			MemberID:     "inconclusive",
		})
	}
	emitSoundnessSubgateReport(t, observedPopulations(t, observations))
}

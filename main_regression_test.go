// SPDX-License-Identifier: MPL-2.0

package main

import (
	"slices"
	"testing"
)

func TestCLIFlagParsingRegressions(t *testing.T) {
	t.Parallel()

	t.Run("buildSubprocessArgs_strips_baseline_when_updating_baseline", func(t *testing.T) {
		t.Parallel()
		got := buildSubprocessArgs([]string{
			"-update-baseline=new.toml",
			"-baseline=old.toml",
			"--baseline", "other.toml",
			"-check-all",
			"./...",
		})
		want := []string{"-json", "-check-all", "./..."}
		if !slices.Equal(got, want) {
			t.Fatalf("buildSubprocessArgs() = %v, want %v", got, want)
		}
	})

	t.Run("parseFlagToken_requires_leading_dashes_and_stops_at_terminator", func(t *testing.T) {
		t.Parallel()
		if matched, _, _ := parseFlagToken("global", "global"); matched {
			t.Fatal("bare word 'global' must not match as a flag")
		}
		if matched, _, _ := parseFlagToken("---global", "global"); matched {
			t.Fatal("triple-dash '---global' must not match as a flag")
		}
		if hasFlag([]string{"./pkg", "--", "-global"}, "global") {
			t.Fatal("flags after '--' terminator must be treated as positional args")
		}
		if !hasFlag([]string{"--global", "0"}, "global") {
			t.Fatal("non-true/false token '0' after bool flag must not disable flag")
		}
		stripped := removeFlagWithOptionalValue([]string{"--global", "0", "./..."}, "global", true)
		if !slices.Equal(stripped, []string{"0", "./..."}) {
			t.Fatalf("removeFlagWithOptionalValue() = %v, want [0 ./...]", stripped)
		}
		ensured := filterAndEnsureFlags([]string{"--global", "--", "-json"}, func(string) bool { return false }, []string{"-json"})
		if !slices.Equal(ensured, []string{"-json", "--global", "--", "-json"}) {
			t.Fatalf("filterAndEnsureFlags() = %v, want [-json --global -- -json]", ensured)
		}
	})
}

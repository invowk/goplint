// SPDX-License-Identifier: MPL-2.0

package goplint

import (
	"go/ast"
	"sync"
	"testing"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/analysistest"
	"golang.org/x/tools/go/ssa"
)

// TestSSABuilderProducesDebugRefs verifies that the on-demand SSA builder
// emits DebugRef instructions needed for alias tracking.
func TestSSABuilderProducesDebugRefs(t *testing.T) {
	t.Parallel()

	testdata := analysistest.TestData()

	probeAnalyzer := &analysis.Analyzer{
		Name: "ssaprobe",
		Doc:  "probe SSA for debug refs",
		Run: func(pass *analysis.Pass) (any, error) {
			res := buildSSAForPass(pass)
			if res == nil || res.Pkg == nil {
				t.Fatal("buildSSAForPass() returned nil for probe fixture")
			}

			var foundDebugRef bool
			for _, mem := range res.Pkg.Members {
				fn, ok := mem.(*ssa.Function)
				if !ok || fn.Blocks == nil {
					continue
				}
				for _, block := range fn.Blocks {
					for _, instr := range block.Instrs {
						if _, ok := instr.(*ssa.DebugRef); ok {
							foundDebugRef = true
						}
					}
				}
			}
			if !foundDebugRef {
				t.Error("no DebugRef instructions found; GlobalDebug mode may not be active")
			}
			return nil, nil //nolint:nilnil // probe analyzer has no meaningful result
		},
	}

	analysistestParallelLimiter <- struct{}{}
	defer func() { <-analysistestParallelLimiter }()

	analysistest.Run(t, testdata, probeAnalyzer, "cfa_ssa_alias_probe")
}

// TestSSAFlowAliasCopyReassignAndNestedCall verifies copy alias matching,
// reassignment exclusion, and nested-helper cast selection via ssaFlowAliasMatcher.
func TestSSAFlowAliasCopyReassignAndNestedCall(t *testing.T) {
	t.Parallel()

	t.Run("copy alias matches Validate receiver", func(t *testing.T) {
		t.Parallel()
		runAliasProbeAnalysis(t, "copyaliasmatcher", func(pass *analysis.Pass, res *ssaResult) {
			ssaFn, cast := probeAssignedCast(t, pass, res, "CopyAlias")
			target := cast.target
			target.flowAliases = newSSAFlowAliasMatcher(pass, ssaFn, cast.pos)
			if target.flowAliases == nil {
				t.Fatal("expected ssaFlowAliasMatcher for CopyAlias")
			}
			receiver := findValidateReceiverInFunc(t, findProbeFuncDecl(t, pass, "CopyAlias"))
			if !target.matchesExpr(pass, receiver) {
				t.Fatal("expected flow-alias target to match y.Validate receiver")
			}
		})
	})

	t.Run("reassigned alias stays excluded", func(t *testing.T) {
		t.Parallel()
		runAliasProbeAnalysis(t, "reassignmatcher", func(pass *analysis.Pass, res *ssaResult) {
			ssaFn, cast := probeAssignedCast(t, pass, res, "ReassignedAlias")
			target := cast.target
			target.flowAliases = newSSAFlowAliasMatcher(pass, ssaFn, cast.pos)
			if target.flowAliases == nil {
				t.Fatal("expected ssaFlowAliasMatcher for ReassignedAlias")
			}
			receiver := findValidateReceiverInFunc(t, findProbeFuncDecl(t, pass, "ReassignedAlias"))
			if target.matchesExpr(pass, receiver) {
				t.Fatal("expected reassigned alias receiver to stay excluded")
			}
		})
	})

	t.Run("nested helper prefers cast conversion", func(t *testing.T) {
		t.Parallel()
		runAliasProbeAnalysis(t, "nestedcallmatcher", func(pass *analysis.Pass, res *ssaResult) {
			ssaFn, cast := probeAssignedCast(t, pass, res, "NestedCallAlias")
			matcher := newSSAFlowAliasMatcher(pass, ssaFn, cast.pos)
			if matcher == nil || matcher.castValue == nil {
				t.Fatal("expected cast value for NestedCallAlias")
			}
			receiver := findValidateReceiverInFunc(t, findProbeFuncDecl(t, pass, "NestedCallAlias"))
			if got := matcher.resolution(pass, receiver); got != protocolAliasMust {
				t.Fatalf("NestedCallAlias resolution = %d, want must", got)
			}
		})
	})

	t.Run("high-fanout copy chain resolves cleanly via ssaFlowAliasMatcher", func(t *testing.T) {
		t.Parallel()
		runAliasProbeAnalysis(t, "overflowmatcher", func(pass *analysis.Pass, res *ssaResult) {
			ssaFn, cast := probeAssignedCast(t, pass, res, "OverflowAlias")
			matcher := newSSAFlowAliasMatcher(pass, ssaFn, cast.pos)
			if matcher == nil {
				t.Fatal("expected ssaFlowAliasMatcher for OverflowAlias")
			}
			receiver := findValidateReceiverInFunc(t, findProbeFuncDecl(t, pass, "OverflowAlias"))
			if got := matcher.resolution(pass, receiver); got != protocolAliasMust {
				t.Fatalf("OverflowAlias resolution = %d, want must", got)
			}
		})
	})
}

func TestSSAFlowAliasResolution(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name           string
		funcName       string
		wantResolution protocolAliasResolution
	}{
		{name: "same phi is must alias", funcName: "SamePhiAlias", wantResolution: protocolAliasMust},
		{name: "mixed phi is relevant ambiguity", funcName: "AmbiguousPhiAlias", wantResolution: protocolAliasAmbiguous},
		{name: "unrelated phi is excluded", funcName: "IrrelevantPhiAlias", wantResolution: protocolAliasUnknown},
		{name: "interface round trip is must alias", funcName: "InterfaceAlias", wantResolution: protocolAliasMust},
		{name: "direct pointer load is must alias", funcName: "PointerAlias", wantResolution: protocolAliasMust},
		{name: "joined pointer load is relevant ambiguity", funcName: "AmbiguousPointerAlias", wantResolution: protocolAliasAmbiguous},
		{name: "address receiver is must alias", funcName: "AddressValidateAlias", wantResolution: protocolAliasMust},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := protocolAliasUnknown
			runAliasProbeAnalysis(t, "flowresolutionprobe", func(pass *analysis.Pass, res *ssaResult) {
				ssaFn, cast := probeAssignedCastNamed(t, pass, res, tt.funcName, "x")
				matcher := newSSAFlowAliasMatcher(pass, ssaFn, cast.pos)
				receiver := findValidateReceiverInFunc(t, findProbeFuncDecl(t, pass, tt.funcName))
				got = matcher.resolution(pass, receiver)
			})
			if got != tt.wantResolution {
				t.Fatalf("alias resolution = %d, want %d", got, tt.wantResolution)
			}
		})
	}
}

func TestSSAFlowAliasValidateBeforeUseTransfer(t *testing.T) {
	t.Parallel()

	runAliasProbeAnalysis(t, "validatebeforeuseprobe", func(pass *analysis.Pass, res *ssaResult) {
		ssaFn, cast := probeAssignedCastNamed(t, pass, res, "ValidateBeforeUse", "x")
		target := cast.target
		target.flowAliases = newSSAFlowAliasMatcher(pass, ssaFn, cast.pos)
		fn := findProbeFuncDecl(t, pass, "ValidateBeforeUse")
		ifStatement, ok := fn.Body.List[1].(*ast.IfStmt)
		if !ok {
			t.Fatalf("validation statement = %T, want *ast.IfStmt", fn.Body.List[1])
		}
		receiver := findValidateReceiverInFunc(t, fn)
		if !target.matchesExpr(pass, receiver) {
			t.Fatal("exact validation receiver did not match cast target")
		}
		if got := target.aliasResolution(pass, receiver); got != protocolAliasMust {
			t.Fatalf("validation receiver resolution = %d, want must", got)
		}
		program := buildProtocolValidationProgram(pass, res, nil)
		graph := buildInterprocSupergraphForFunc(pass, fn, res)
		transfer := program.targetEdgeTransfer(pass, target)
		foundValidationEdge := false
		for _, edge := range graph.Edges {
			tag, reason := transfer(edge, ideStateNeedsValidate)
			if reason == pathOutcomeReasonNone && tag == ideEdgeFuncValidate {
				foundValidationEdge = true
			}
		}
		if !foundValidationEdge {
			t.Fatal("canonical SSA transfer did not project validation onto the success edge")
		}
		outcome, reason := isVarEscapeTargetOutcomeWithSummaryStack(
			pass, ifStatement.Init, target, nil, nil, nil, nil, nil,
		)
		if outcome != pathOutcomeSafe || reason != pathOutcomeReasonNone {
			t.Fatalf("validation init escape outcome = (%v, %s), want safe", outcome, reason)
		}
		tag, tagReason := ubvNodeEdgeTag(
			pass, fn.Body.List[2], target, nil, nil, nil,
			ideStateValidated, nil, nil,
		)
		if tag != ideEdgeFuncIdentity || tagReason != pathOutcomeReasonNone {
			t.Fatalf("post-validation use edge = (%s, %s), want identity", tag, tagReason)
		}
	})
}

func TestSSAFlowAliasAddressResolution(t *testing.T) {
	t.Parallel()

	got := protocolAliasUnknown
	debugRefFound := false
	debugRefIsAddr := false
	debugRefValue := ""
	directResolution := protocolAliasUnknown
	pointeeResolution := protocolAliasUnknown
	runAliasProbeAnalysis(t, "addressresolutionprobe", func(pass *analysis.Pass, res *ssaResult) {
		ssaFn, cast := probeAssignedCastNamed(t, pass, res, "AddressValidateAlias", "x")
		matcher := newSSAFlowAliasMatcher(pass, ssaFn, cast.pos)
		fn := findProbeFuncDecl(t, pass, "AddressValidateAlias")
		address := findValidateReceiverInFunc(t, fn)
		debugRef := matcher.debugRefForExpr(pass, address)
		if debugRef != nil {
			debugRefFound = true
			debugRefIsAddr = debugRef.IsAddr
			debugRefValue = debugRef.X.String()
			_, directResolution = matcher.analysis.resolveBefore(debugRef, debugRef.X)
			_, pointeeResolution = matcher.analysis.resolvePointeeBefore(debugRef, debugRef.X)
		}
		got = matcher.resolution(pass, address)
	})
	if got != protocolAliasMust {
		t.Fatalf(
			"address alias resolution = %d, want must (debug-ref=%t is-addr=%t value=%q direct=%d pointee=%d)",
			got,
			debugRefFound,
			debugRefIsAddr,
			debugRefValue,
			directResolution,
			pointeeResolution,
		)
	}
}

func TestSSAFlowAliasStructuralRebinding(t *testing.T) {
	t.Parallel()

	for _, funcName := range []string{"RebasedSelectorAlias", "RebasedIndexAlias"} {
		t.Run(funcName, func(t *testing.T) {
			t.Parallel()
			got := protocolAliasMust
			runAliasProbeAnalysis(t, "structuralrebindprobe", func(pass *analysis.Pass, res *ssaResult) {
				ssaFn, cast := probeAssignedCast(t, pass, res, funcName)
				matcher := newSSAFlowAliasMatcher(pass, ssaFn, cast.pos)
				receiver := findValidateReceiverInFunc(t, findProbeFuncDecl(t, pass, funcName))
				got = matcher.resolution(pass, receiver)
			})
			if got != protocolAliasUnknown {
				t.Fatalf("rebased structural alias resolution = %d, want unknown/disjoint", got)
			}
		})
	}
}

func TestAmbiguousAliasPreservingSummaryIsIrrelevant(t *testing.T) {
	t.Parallel()

	relevant := true
	var summary calleeTargetSummary
	var summaryOK bool
	var summaryReason pathOutcomeReason
	runAliasProbeAnalysis(t, "ambiguouspreserveprobe", func(pass *analysis.Pass, res *ssaResult) {
		ssaFn, cast := probeAssignedCastNamed(t, pass, res, "AmbiguousPreserveAlias", "x")
		target := cast.target
		target.flowAliases = newSSAFlowAliasMatcher(pass, ssaFn, cast.pos)
		fn := findProbeFuncDecl(t, pass, "AmbiguousPreserveAlias")
		var call *ast.CallExpr
		ast.Inspect(fn.Body, func(node ast.Node) bool {
			candidate, ok := node.(*ast.CallExpr)
			if !ok {
				return true
			}
			ident, ok := candidate.Fun.(*ast.Ident)
			if ok && ident.Name == "preservePointer" {
				call = candidate
				return false
			}
			return true
		})
		cache := &sync.Map{}
		summary, summaryOK, summaryReason = callCalleeSummaryForSlotWithStack(
			pass,
			call,
			calleeTargetSlot{kind: calleeTargetSlotArg, argIndex: 0},
			summaryStackScope{seen: make(map[string]bool)},
			cache,
		)
		relevant = nodeHasAmbiguousTargetRelevantCall(pass, call, target, cache)
	})
	if !summaryOK || summaryReason != pathOutcomeReasonNone {
		t.Fatalf("preserving summary = (%+v, %t, %q), want complete", summary, summaryOK, summaryReason)
	}
	if relevant {
		t.Fatalf("preserving summary effects = %+v, want irrelevant ambiguous alias", summary.Effects)
	}
}

func runAliasProbeAnalysis(
	t *testing.T,
	name string,
	check func(pass *analysis.Pass, res *ssaResult),
) {
	t.Helper()

	testdata := analysistest.TestData()
	probeAnalyzer := &analysis.Analyzer{
		Name: name,
		Doc:  "probe canonical SSA alias behavior",
		Run: func(pass *analysis.Pass) (any, error) {
			res := buildSSAForPass(pass)
			if res == nil || res.Pkg == nil {
				t.Fatal("buildSSAForPass() returned nil for probe fixture")
			}
			check(pass, res)
			return nil, nil //nolint:nilnil // probe analyzer has no meaningful result
		},
	}

	analysistestParallelLimiter <- struct{}{}
	defer func() { <-analysistestParallelLimiter }()

	analysistest.Run(t, testdata, probeAnalyzer, "cfa_ssa_alias_probe")
}

func findMemberFunc(pkg *ssa.Package, name string) *ssa.Function {
	for _, mem := range pkg.Members {
		fn, ok := mem.(*ssa.Function)
		if ok && fn.Name() == name {
			return fn
		}
	}
	return nil
}

func probeAssignedCast(
	t *testing.T,
	pass *analysis.Pass,
	res *ssaResult,
	funcName string,
) (*ssa.Function, cfaAssignedCast) {
	t.Helper()

	fn := findMemberFunc(res.Pkg, funcName)
	if fn == nil {
		t.Fatalf("missing SSA function %q", funcName)
	}
	fnDecl := findProbeFuncDecl(t, pass, funcName)
	parentMap := buildParentMap(fnDecl.Body)
	assignedCasts, _, _, _ := collectCFACasts(
		pass,
		fnDecl.Body,
		parentMap,
		func(_ *ast.FuncLit, _ int) {},
	)
	if len(assignedCasts) == 0 {
		t.Fatalf("expected at least 1 assigned cast in %s", funcName)
	}
	return fn, assignedCasts[0]
}

func probeAssignedCastNamed(
	t *testing.T,
	pass *analysis.Pass,
	res *ssaResult,
	funcName string,
	targetName string,
) (*ssa.Function, cfaAssignedCast) {
	t.Helper()

	ssaFn, _ := probeAssignedCast(t, pass, res, funcName)
	fnDecl := findProbeFuncDecl(t, pass, funcName)
	parentMap := buildParentMap(fnDecl.Body)
	assignedCasts, _, _, _ := collectCFACasts(
		pass,
		fnDecl.Body,
		parentMap,
		func(_ *ast.FuncLit, _ int) {},
	)
	for _, cast := range assignedCasts {
		if cast.target.displayName == targetName {
			return ssaFn, cast
		}
	}
	t.Fatalf("missing assigned cast target %q in %s", targetName, funcName)
	return nil, cfaAssignedCast{}
}

func findProbeFuncDecl(t *testing.T, pass *analysis.Pass, name string) *ast.FuncDecl {
	t.Helper()

	for _, file := range pass.Files {
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if ok && fn.Name != nil && fn.Name.Name == name {
				return fn
			}
		}
	}
	t.Fatalf("missing probe func decl %q", name)
	return nil
}

func findValidateReceiverInFunc(t *testing.T, fn *ast.FuncDecl) ast.Expr {
	t.Helper()

	var receiver ast.Expr
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		if receiver != nil {
			return false
		}
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "Validate" {
			return true
		}
		receiver = sel.X
		return false
	})
	if receiver == nil {
		t.Fatalf("missing Validate() call in %s", fn.Name.Name)
	}
	return receiver
}

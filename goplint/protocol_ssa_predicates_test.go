// SPDX-License-Identifier: MPL-2.0

package goplint

import (
	"fmt"
	"go/ast"
	"go/token"
	"strings"
	"testing"

	"golang.org/x/tools/go/ssa"
)

func TestExtractDirectSSAPredicateFormula(t *testing.T) {
	t.Parallel()

	const source = `package probe

func DirectCmp(n int, s string, p *int, flag bool) int {
	if n > 0 {
		return 1
	}
	if 10 <= n {
		return 2
	}
	if s == "ok" {
		return 3
	}
	if p != nil {
		return 4
	}
	if flag {
		return 5
	}
	return 0
}

func TempVarPredicate(s string) bool {
	ok := s == ""
	if ok {
		return true
	}
	return false
}

func BoolPhiJoin(a, b string, choose bool) int {
	var cond bool
	if choose {
		cond = a == "x"
	} else {
		cond = b == "y"
	}
	if cond {
		return 1
	}
	return 0
}

func LoopOrderedPhi(limit int) int {
	for i := 0; i < limit; i++ {
		_ = i
	}
	return 0
}
`

	pass, _ := buildTypedPassFromSource(t, source)
	ssaRes := buildSSAForPass(pass)
	if ssaRes == nil || ssaRes.Pkg == nil {
		t.Fatal("buildSSAForPass() returned nil SSA package")
	}

	t.Run("direct BinOp, UnOp, and nil/constant comparisons", func(t *testing.T) {
		t.Parallel()
		fn := findMemberFunc(ssaRes.Pkg, "DirectCmp")
		if fn == nil {
			t.Fatal("missing DirectCmp")
		}
		var ops []string
		for _, block := range fn.Blocks {
			if len(block.Instrs) == 0 {
				continue
			}
			if ifInstr, ok := block.Instrs[len(block.Instrs)-1].(*ssa.If); ok {
				f := extractDirectSSAPredicateFormula(ifInstr.Cond, true)
				if f.unsupported || len(f.alternatives) != 1 || len(f.alternatives[0]) != 1 {
					t.Fatalf("expected single direct constraint for %v, got %+v", ifInstr.Cond, f)
				}
				ops = append(ops, f.alternatives[0][0].op+":"+f.alternatives[0][0].value)
			}
		}
		want := []string{"gt:0", "ge:10", `eq:"ok"`, "neq:<nil>", "eq:true"}
		if len(ops) != len(want) {
			t.Fatalf("got %v, want %v", ops, want)
		}
		for i := range want {
			if ops[i] != want[i] {
				t.Fatalf("op[%d] = %q, want %q", i, ops[i], want[i])
			}
		}
		negFormula := extractDirectSSAPredicateFormula(&ssa.UnOp{Op: token.NOT, X: fn.Params[3]}, true)
		if negFormula.unsupported || len(negFormula.alternatives) != 1 || len(negFormula.alternatives[0]) != 1 ||
			negFormula.alternatives[0][0].op != "eq" || negFormula.alternatives[0][0].value != "false" {
			t.Fatalf("expected UnOp(NOT, flag) to produce eq:false, got %+v", negFormula)
		}
	})

	t.Run("bool Phi join combines alternatives via OR", func(t *testing.T) {
		t.Parallel()
		fn := findMemberFunc(ssaRes.Pkg, "BoolPhiJoin")
		var phiCond *ssa.Phi
		for _, block := range fn.Blocks {
			for _, instr := range block.Instrs {
				if p, ok := instr.(*ssa.Phi); ok {
					phiCond = p
				}
			}
		}
		if phiCond == nil {
			t.Fatal("missing BoolPhiJoin Phi")
		}
		f := extractDirectSSAPredicateFormula(phiCond, true)
		if f.unsupported || len(f.alternatives) != 2 {
			t.Fatalf("expected 2 OR alternatives for Phi bool join, got %+v", f)
		}
	})

	t.Run("loop Phi rejects ordered comparison", func(t *testing.T) {
		t.Parallel()
		fn := findMemberFunc(ssaRes.Pkg, "LoopOrderedPhi")
		var orderedIf *ssa.If
		for _, block := range fn.Blocks {
			if len(block.Instrs) > 0 {
				if ifInstr, ok := block.Instrs[len(block.Instrs)-1].(*ssa.If); ok {
					orderedIf = ifInstr
				}
			}
		}
		if orderedIf == nil {
			t.Fatal("missing LoopOrderedPhi If")
		}
		f := extractDirectSSAPredicateFormula(orderedIf.Cond, true)
		if !f.unsupported {
			t.Fatalf("expected unsupported for ordered loop Phi comparison, got %+v", f)
		}
	})

	t.Run("temp bool variable resolves underlying comparison through DebugRef", func(t *testing.T) {
		t.Parallel()
		values := buildCFGSSAValueIndexFromResult(ssaRes)
		decl := findProbeFuncDecl(t, pass, "TempVarPredicate")
		var cond ast.Expr
		ast.Inspect(decl.Body, func(n ast.Node) bool {
			if stmt, ok := n.(*ast.IfStmt); ok {
				cond = stmt.Cond
				return false
			}
			return true
		})
		f := extractSSAPredicateFormula(pass, values, cond, true)
		if f.unsupported || len(f.alternatives) != 1 || len(f.alternatives[0]) != 1 {
			t.Fatalf("expected direct SSA constraint via bool temp var, got %+v", f)
		}
		atom := f.alternatives[0][0]
		if atom.op != "eq" || atom.value != "\"\"" {
			t.Fatalf("got (%s, %q), want (eq, %q)", atom.op, atom.value, "\"\"")
		}
		prov := cfgSSAPredicateProvenance(pass, values, buildProtocolCFG(pass, decl.Body, ssaRes).Blocks[0], buildProtocolCFG(pass, decl.Body, ssaRes).Blocks[0].Succs[0])
		if len(prov) != 1 || cfgSSAFormulaFromPredicateProvenance(prov[0]).unsupported {
			t.Fatalf("s == \"\" provenance round-trip degraded unexpectedly: %v", prov)
		}
	})

	t.Run("direct bool const and negated UnOp", func(t *testing.T) {
		t.Parallel()
		trueFormula := extractDirectSSAPredicateFormula(&ssa.Const{Value: nil}, true)
		if !trueFormula.unsupported {
			t.Fatalf("nil without bool constant kind should be unsupported, got %+v", trueFormula)
		}
		unop := &ssa.UnOp{Op: token.NOT}
		state := newDirectSSAPredicateState()
		state.seen[unop] = true
		cycleRes, _ := extractDirectSSAPredicateFormulaWithControl(unop, true, nil, state)
		if !cycleRes.unsupported {
			t.Fatalf("expected unsupported on cyclic SSA value, got %+v", cycleRes)
		}
	})
}

func TestDirectSSAPredicateAdversarialSoundness(t *testing.T) {
	t.Parallel()

	var dagBuf strings.Builder
	dagBuf.WriteString(`package probe

func QuotedAndHexConsistency(s, sNil, sMulti string, x int) {
	ok := s == "ok"
	hex := x == 0x10
	nilStr := sNil == "<nil>"
	multi := sMulti == "a\nb"
	if ok && s == "ok" && hex && x == 16 && nilStr && multi {
		_ = 1
	}
}

func OrderedStringRejected(s string) bool {
	c1 := s == "10"
	c2 := s < "2"
	if c1 && c2 {
		return true
	}
	return false
}

func LoopLoad(p *bool) {
	for {
		ok := *p
		if ok {
			*p = false
			continue
		}
		break
	}
}

func BoolPhiBranches(a, b string, choose bool) int {
	var cond bool
	if choose {
		cond = a == "x"
	} else {
		cond = b == "y"
	}
	if cond {
		return 1
	}
	return 0
}

func DeepPhiDAG(a string, flags [35]bool) bool {
	ok := a == "x"
`)
	for i := range 35 {
		fmt.Fprintf(&dagBuf, "\tif flags[%d] {\n\t\tok = ok && a == \"x\"\n\t}\n", i)
	}
	dagBuf.WriteString("\treturn ok\n}\n")

	pass, _ := buildTypedPassFromSource(t, dagBuf.String())
	ssaRes := buildSSAForPass(pass)
	if ssaRes == nil || ssaRes.Pkg == nil {
		t.Fatal("buildSSAForPass() returned nil SSA package")
	}
	values := buildCFGSSAValueIndexFromResult(ssaRes)

	t.Run("quoted string, hex int, literal <nil>, and multiline constants match AST", func(t *testing.T) {
		t.Parallel()
		decl := findProbeFuncDecl(t, pass, "QuotedAndHexConsistency")
		var cond ast.Expr
		ast.Inspect(decl.Body, func(n ast.Node) bool {
			if stmt, ok := n.(*ast.IfStmt); ok {
				cond = stmt.Cond
				return false
			}
			return true
		})
		f := extractSSAPredicateFormula(pass, values, cond, true)
		if f.unsupported || len(f.alternatives) != 1 {
			t.Fatalf("expected feasible conjunction, got %+v", f)
		}
		left, right, contradicted, _ := findSSAConstraintContradictionWithDeadline(f.alternatives[0], nil)
		if contradicted {
			t.Fatalf("false contradiction (%+v vs %+v) between direct SSA and AST literals: %+v", left, right, f)
		}
	})

	t.Run("ordered string comparisons stay unsupported", func(t *testing.T) {
		t.Parallel()
		decl := findProbeFuncDecl(t, pass, "OrderedStringRejected")
		var cond ast.Expr
		ast.Inspect(decl.Body, func(n ast.Node) bool {
			if stmt, ok := n.(*ast.IfStmt); ok {
				cond = stmt.Cond
				return false
			}
			return true
		})
		f := extractSSAPredicateFormula(pass, values, cond, true)
		if !f.unsupported {
			t.Fatalf("ordered string comparison should remain unsupported, got %+v", f)
		}
	})

	t.Run("loop-variant deref load stays unsupported across iterations", func(t *testing.T) {
		t.Parallel()
		fn := findMemberFunc(ssaRes.Pkg, "LoopLoad")
		var ifInstr *ssa.If
		for _, b := range fn.Blocks {
			if len(b.Instrs) > 0 {
				if cand, ok := b.Instrs[len(b.Instrs)-1].(*ssa.If); ok {
					ifInstr = cand
					break
				}
			}
		}
		if ifInstr == nil {
			t.Fatal("missing If in LoopLoad")
		}
		f := extractDirectSSAPredicateFormula(ifInstr.Cond, true)
		if !f.unsupported {
			t.Fatalf("loop load condition must stay unsupported, got %+v", f)
		}
	})

	t.Run("bool Phi join negated truthy=false and provenance round-trip", func(t *testing.T) {
		t.Parallel()
		fn := findMemberFunc(ssaRes.Pkg, "BoolPhiBranches")
		var phiCond *ssa.Phi
		for _, b := range fn.Blocks {
			for _, instr := range b.Instrs {
				if p, ok := instr.(*ssa.Phi); ok {
					phiCond = p
				}
			}
		}
		if phiCond == nil {
			t.Fatal("missing BoolPhiBranches Phi")
		}
		negF := extractDirectSSAPredicateFormula(phiCond, false)
		if negF.unsupported || len(negF.alternatives) != 2 {
			t.Fatalf("expected 2 OR alternatives for Phi truthy=false, got %+v", negF)
		}
		decl := findProbeFuncDecl(t, pass, "BoolPhiBranches")
		cfg := buildProtocolCFG(pass, decl.Body, ssaRes)
		foundNonTrivial := false
		for _, block := range cfg.Blocks {
			if len(block.Succs) == 2 && len(block.Nodes) > 0 {
				if prov := cfgSSAPredicateProvenance(pass, values, block, block.Succs[1]); len(prov) == 1 && !cfgSSAFormulaFromPredicateProvenance(prov[0]).unsupported {
					if len(cfgSSAFormulaFromPredicateProvenance(prov[0]).alternatives) >= 1 {
						foundNonTrivial = true
					}
				}
			}
		}
		if !foundNonTrivial {
			t.Fatal("expected valid provenance round-trip for BoolPhiBranches")
		}
	})

	t.Run("deep shared Phi DAG stays linear under visit budget", func(t *testing.T) {
		t.Parallel()
		fn := findMemberFunc(ssaRes.Pkg, "DeepPhiDAG")
		var lastPhi *ssa.Phi
		for _, b := range fn.Blocks {
			for _, instr := range b.Instrs {
				if p, ok := instr.(*ssa.Phi); ok {
					lastPhi = p
				}
			}
		}
		if lastPhi == nil {
			t.Fatal("missing Phi in DeepPhiDAG")
		}
		f := extractDirectSSAPredicateFormula(lastPhi, true)
		_ = f
	})
}

func TestJointAuditLoopPhiAndRecursiveWitnessFrames(t *testing.T) {
	t.Parallel()

	t.Run("loop equality on loop Phi and call stays unsupported (no false UNSAT)", func(t *testing.T) {
		t.Parallel()
		const src = `package probe

import "errors"

type CommandName string

func (c CommandName) Validate() error {
	if c == "" {
		return errors.New("empty")
	}
	return nil
}

//plint:ignore -- raw test input
func LoopFalseUNSAT(raw string) {
	var x CommandName
	state := 0
	for range 2 {
		if state == 1 {
			_ = string(x)
		}
		if state == 0 {
			x = CommandName(raw) // want "type conversion to CommandName from non-constant has inconclusive Validate\\(\\) path analysis"
			state = 1
		}
	}
}
`
		diags := runRegressionAnalyzer(t, map[string]string{"probe/probe.go": src}, map[string]string{
			"check-cast-validation":     "true",
			"check-use-before-validate": "true",
		}, "probe")
		assertHasCategory(t, diags, CategoryUnvalidatedCastInconclusive, 1)
	})

	t.Run("recursive call witness separates caller and callee predicate frames", func(t *testing.T) {
		t.Parallel()
		const src = `package probe

import "errors"

type CommandName string

func (c CommandName) Validate() error {
	if c == "" {
		return errors.New("empty")
	}
	return nil
}

//plint:ignore -- raw test input
func RecursiveEscape(mode int, raw string) {
	if mode == 1 {
		return
	}
	x := CommandName(raw) // want "type conversion to CommandName from non-constant without Validate\\(\\) check"
	RecursiveEscape(1, string(x))
	_ = string(x)
}
`
		diags := runRegressionAnalyzer(t, map[string]string{"probe/probe.go": src}, map[string]string{
			"check-cast-validation":     "true",
			"check-use-before-validate": "true",
		}, "probe")
		assertHasCategory(t, diags, CategoryUnvalidatedCast, 1)
	})
}

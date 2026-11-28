// SPDX-License-Identifier: MPL-2.0

package goplint

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"

	"golang.org/x/tools/go/analysis"
)

// inspectConstructorErrorUsage walks a function body to detect NewXxx()
// constructor calls whose error return is assigned to a blank identifier (_).
//
// Flagged patterns:
//   - result, _ := NewFoo(input) — error explicitly blanked in short declaration
//   - result, _ = NewFoo(input)  — error explicitly blanked in regular assignment
//
// Not flagged:
//   - Functions that don't start with "New"
//   - Functions that don't return error as the last return type
//   - _, err := NewFoo() where the value is blanked but error is captured
//   - Calls inside closures (consistent with other modes)
func inspectConstructorErrorUsage(pass *analysis.Pass, fn *ast.FuncDecl, cfg *ExceptionConfig, bl *BaselineConfig) {
	if fn.Body == nil || shouldSkipFunc(fn) || hasIgnoreDirective(fn.Doc, nil) {
		return
	}

	// Build the qualified function name for exception matching.
	funcQualName := qualFuncName(pass, fn)

	inspectConstructorErrorUsageInBody(pass, fn.Body, funcQualName, cfg, bl)
}

// inspectConstructorErrorUsageInBody checks a block statement for constructor
// calls with blanked or discarded error returns. Closures are analyzed independently.
func inspectConstructorErrorUsageInBody(
	pass *analysis.Pass,
	body *ast.BlockStmt,
	qualFuncName string,
	cfg *ExceptionConfig,
	bl *BaselineConfig,
) {
	parentMap := buildParentMap(body)
	ast.Inspect(body, func(n ast.Node) bool {
		// Analyze closure bodies independently.
		if lit, ok := n.(*ast.FuncLit); ok {
			inspectConstructorErrorUsageInBody(pass, lit.Body, qualFuncName, cfg, bl)
			return false
		}

		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}

		ctorName := constructorCallName(call)
		if ctorName == "" || !returnsErrorLast(pass, call) || hasIgnoreAtPos(pass, call.Pos()) {
			return true
		}

		var topExpr ast.Expr = call
		parent := parentMap[call]
		for {
			paren, isParen := parent.(*ast.ParenExpr)
			if !isParen {
				break
			}
			topExpr = paren
			parent = parentMap[paren]
		}

		switch p := parent.(type) {
		case *ast.ExprStmt, *ast.DeferStmt, *ast.GoStmt:
			reportConstructorErrorUsageFinding(pass, call.Pos(), qualFuncName, ctorName, cfg, bl)
		case *ast.AssignStmt:
			if isErrorReturnBlanked(p, topExpr) {
				reportConstructorErrorUsageFinding(pass, call.Pos(), qualFuncName, ctorName, cfg, bl)
			}
		case *ast.ValueSpec:
			if isErrorReturnBlankedValueSpec(p, topExpr) {
				reportConstructorErrorUsageFinding(pass, call.Pos(), qualFuncName, ctorName, cfg, bl)
			}
		}

		return true
	})
}

// isErrorReturnBlankedValueSpec reports whether the constructor call's error
// return is assigned to a blank identifier in a var declaration ValueSpec.
func isErrorReturnBlankedValueSpec(valueSpec *ast.ValueSpec, call ast.Expr) bool {
	// Multi-value return assigned from a single RHS call.
	// Pattern: var result, _ = NewFoo(...)
	if len(valueSpec.Values) == 1 && valueSpec.Values[0] == call && len(valueSpec.Names) >= 2 {
		return valueSpec.Names[len(valueSpec.Names)-1].Name == "_"
	}

	// One-to-one assignment form.
	// Pattern: var _ = NewFoo(...), where call is single-return.
	for i, rhs := range valueSpec.Values {
		if rhs != call {
			continue
		}
		return i < len(valueSpec.Names) && valueSpec.Names[i].Name == "_"
	}
	return false
}

// constructorCallName extracts the function name from a call expression if
// it starts with "New". Handles both local calls (NewFoo) and selector
// expression calls (pkg.NewFoo, receiver.NewFoo).
// Returns "" if the function name doesn't start with "New".
func constructorCallName(call *ast.CallExpr) string {
	expr := stripParens(call.Fun)
	for {
		switch fn := expr.(type) {
		case *ast.IndexExpr:
			expr = stripParens(fn.X)
		case *ast.IndexListExpr:
			expr = stripParens(fn.X)
		case *ast.Ident:
			if len(fn.Name) > 3 && fn.Name[:3] == "New" {
				return fn.Name
			}
			return ""
		case *ast.SelectorExpr:
			if len(fn.Sel.Name) > 3 && fn.Sel.Name[:3] == "New" {
				return fn.Sel.Name
			}
			return ""
		default:
			return ""
		}
	}
}

// returnsErrorLast reports whether the called function returns at least 2
// values with the last being the error type. Uses the type checker to
// resolve the function's signature.
func returnsErrorLast(pass *analysis.Pass, call *ast.CallExpr) bool {
	if pass == nil || pass.TypesInfo == nil || call == nil {
		return false
	}
	sigType := pass.TypesInfo.TypeOf(call.Fun)
	if sigType == nil {
		return false
	}
	sig, ok := types.Unalias(sigType).(*types.Signature)
	if !ok || sig == nil {
		return false
	}

	results := sig.Results()
	if results.Len() < 2 {
		return false
	}

	lastResult := results.At(results.Len() - 1)
	return isErrorType(lastResult.Type())
}

// isErrorReturnBlanked reports whether the error return (last LHS entry)
// of a constructor call is assigned to a blank identifier (_) in the
// given assignment statement.
func isErrorReturnBlanked(assign *ast.AssignStmt, call ast.Expr) bool {
	// For multi-value returns assigned via a single RHS expression,
	// the LHS has multiple entries and the RHS has one entry.
	if len(assign.Rhs) == 1 && assign.Rhs[0] == call && len(assign.Lhs) >= 2 {
		// The last LHS position corresponds to the error return.
		lastLHS := assign.Lhs[len(assign.Lhs)-1]
		ident, ok := lastLHS.(*ast.Ident)
		return ok && ident.Name == "_"
	}
	return false
}

// reportConstructorErrorUsageFinding emits a diagnostic for a constructor
// error return assigned to blank identifier, respecting exception patterns
// and baseline suppression.
func reportConstructorErrorUsageFinding(
	pass *analysis.Pass,
	pos token.Pos,
	qualFuncName string,
	ctorName string,
	cfg *ExceptionConfig,
	bl *BaselineConfig,
) {
	excKey := qualFuncName + ".constructor-error-usage"
	if cfg.isExcepted(excKey) {
		return
	}

	msg := fmt.Sprintf("constructor %s error return assigned to blank identifier", ctorName)
	findingID := PackageScopedFindingID(pass, CategoryUnusedConstructorError, qualFuncName, ctorName, semanticNodeKey(pass, pos))
	if bl.ContainsFinding(CategoryUnusedConstructorError, findingID, msg) {
		return
	}

	reportDiagnostic(pass, pos, CategoryUnusedConstructorError, findingID, msg)
}

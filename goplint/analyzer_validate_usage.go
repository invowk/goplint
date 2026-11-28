// SPDX-License-Identifier: MPL-2.0

package goplint

import (
	"go/ast"
	"go/token"

	"golang.org/x/tools/go/analysis"
)

// inspectValidateUsage walks a function body to detect misuse of Validate()
// calls on DDD Value Types where the error return is completely discarded:
//
//   - unused-validate-result: The error return is discarded as a bare
//     expression statement (x.Validate()) or assigned to blank identifier
//     (_ = x.Validate()).
func inspectValidateUsage(pass *analysis.Pass, fn *ast.FuncDecl, cfg *ExceptionConfig, bl *BaselineConfig) {
	if fn.Body == nil || shouldSkipFunc(fn) || hasIgnoreDirective(fn.Doc, nil) {
		return
	}

	// Build the qualified function name for exception matching.
	funcQualName := qualFuncName(pass, fn)

	// Build a parent map for detecting expression statements and blank
	// assignments containing Validate() calls.
	parentMap := buildParentMap(fn.Body)

	inspectValidateUsageInBody(pass, fn.Body, parentMap, funcQualName, cfg, bl)
}

// inspectValidateUsageInBody checks a block statement for discarded
// Validate() results. Closures are analyzed independently with their
// own parent maps and fresh scopes.
func inspectValidateUsageInBody(
	pass *analysis.Pass,
	body *ast.BlockStmt,
	parentMap map[ast.Node]ast.Node,
	qualFuncName string,
	cfg *ExceptionConfig,
	bl *BaselineConfig,
) {
	ast.Inspect(body, func(n ast.Node) bool {
		// Analyze closure bodies independently with their own parent maps.
		if lit, ok := n.(*ast.FuncLit); ok {
			closureParentMap := buildParentMap(lit.Body)
			inspectValidateUsageInBody(pass, lit.Body, closureParentMap, qualFuncName, cfg, bl)
			return false
		}

		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}

		// Check for x.Validate() pattern (unwrapping parenthesized function refs).
		sel, ok := stripParens(call.Fun).(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != validateMethodName {
			return true
		}

		// Verify the receiver type actually has Validate() error.
		recvType := pass.TypesInfo.TypeOf(sel.X)
		if recvType == nil || !hasValidateMethod(recvType) {
			return true
		}
		if hasIgnoreAtPos(pass, call.Pos()) {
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
			// Result completely discarded as standalone statement, defer, or go call.
			reportValidateUsageFinding(pass, call.Pos(), qualFuncName, cfg, bl,
				"Validate() result discarded — error return is unused")
		case *ast.AssignStmt:
			if isAllBlankForValidate(p, topExpr) {
				reportValidateUsageFinding(pass, call.Pos(), qualFuncName, cfg, bl,
					"Validate() result discarded — error return is unused")
			}
		case *ast.ValueSpec:
			if isBlankValueSpecForValidate(p, topExpr) {
				reportValidateUsageFinding(pass, call.Pos(), qualFuncName, cfg, bl,
					"Validate() result discarded — error return is unused")
			}
		}

		return true
	})
}

// isAllBlankForValidate reports whether the LHS of the assignment for the
// Validate() call is a blank identifier (_). Since Validate() returns a
// single error, we check if the corresponding LHS is blank.
func isAllBlankForValidate(assign *ast.AssignStmt, call ast.Expr) bool {
	// Find which RHS position this call occupies.
	rhsIdx := -1
	for i, rhs := range assign.Rhs {
		if rhs == call {
			rhsIdx = i
			break
		}
	}
	if rhsIdx < 0 {
		return false
	}

	// For single-value returns, the LHS has one entry matching the RHS.
	if rhsIdx < len(assign.Lhs) {
		ident, ok := assign.Lhs[rhsIdx].(*ast.Ident)
		return ok && ident.Name == "_"
	}

	return false
}

// isBlankValueSpecForValidate reports whether a ValueSpec assigns the
// Validate() call result to blank identifier.
func isBlankValueSpecForValidate(valueSpec *ast.ValueSpec, call ast.Expr) bool {
	valueIdx := -1
	for i, value := range valueSpec.Values {
		if value == call {
			valueIdx = i
			break
		}
	}
	if valueIdx < 0 || valueIdx >= len(valueSpec.Names) {
		return false
	}
	return valueSpec.Names[valueIdx].Name == "_"
}

// reportValidateUsageFinding emits a diagnostic for a Validate() usage issue,
// respecting exception patterns and baseline suppression.
func reportValidateUsageFinding(
	pass *analysis.Pass,
	pos token.Pos,
	qualFuncName string,
	cfg *ExceptionConfig,
	bl *BaselineConfig,
	message string,
) {
	excKey := qualFuncName + ".validate-usage"
	if cfg.isExcepted(excKey) {
		return
	}

	findingID := PackageScopedFindingID(pass, CategoryUnusedValidateResult, qualFuncName, semanticNodeKey(pass, pos))
	if bl.ContainsFinding(CategoryUnusedValidateResult, findingID, message) {
		return
	}

	reportDiagnostic(pass, pos, CategoryUnusedValidateResult, findingID, message)
}

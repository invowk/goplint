// SPDX-License-Identifier: MPL-2.0

package goplint

import (
	"fmt"
	"go/ast"
	"go/types"

	"golang.org/x/tools/go/analysis"
)

// inspectPathmatrixDivergent flags the test-side counterpart of the
// cross-platform-path bug class: pathmatrix.PassRelative used on a
// platform-divergent input constant without a matching OnWindows
// override on the surrounding Expectations literal.
//
// Background: pathmatrix.PassRelative encodes a single host-relative
// expectation across every platform. Three of the canonical seven-vector
// inputs — InputUNC ("\\server\share"), InputWindowsDriveAbs
// ("C:\absolute\path"), and InputWindowsRooted ("\absolute\path") —
// have absoluteness that diverges by platform. When a resolver's
// contract is "pass-through if filepath.IsAbs, else join", PassRelative
// is wrong on Windows for these three inputs because filepath.IsAbs
// returns true (UNC, WindowsDriveAbs) or false (WindowsRooted) per
// platform. The result is that the test passes on Linux/macOS but fails
// on Windows CI.
//
// The fix is one of:
//   - Use pathmatrix.PassHostNativeAbs(input), which delegates the
//     pass-through-vs-join decision to filepath.IsAbs at test runtime.
//   - Provide an OnWindows override for the field; the analyzer treats
//     a present override as proof the author considered Windows
//     behavior.
//   - //goplint:ignore on the call line for resolver shapes that
//     genuinely treat all three as relative on every platform.
//
// Detection: visits each FuncDecl, finds calls to
// internal/testutil/pathmatrix.PassRelative whose argument transitively
// references one of the three input constants. Suppresses when the call
// appears as a value for an Expectations field that is overridden on
// OnWindows in the same composite literal.
func inspectPathmatrixDivergent(pass *analysis.Pass, fn *ast.FuncDecl, cfg *ExceptionConfig, bl *BaselineConfig) {
	if fn == nil || fn.Body == nil {
		return
	}
	if shouldSkipFunc(fn) {
		return
	}
	if hasIgnoreDirective(fn.Doc, nil) {
		return
	}

	funcQualName := qualFuncName(pass, fn)
	excKey := funcQualName + ".pathmatrix-divergent"
	if cfg != nil && cfg.isCategoryExcepted(excKey, "pathmatrix-divergent") {
		return
	}

	varBindings := make(map[*types.Var]ast.Expr)
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		if n == nil {
			return false
		}
		switch node := n.(type) {
		case *ast.AssignStmt:
			for idx, lhs := range node.Lhs {
				if idx >= len(node.Rhs) {
					continue
				}
				if v := varFromIdentExpr(pass, lhs); v != nil {
					varBindings[v] = node.Rhs[idx]
				}
			}
		case *ast.ValueSpec:
			for idx, lhs := range node.Names {
				if idx >= len(node.Values) {
					continue
				}
				if v := varFromIdentExpr(pass, lhs); v != nil {
					varBindings[v] = node.Values[idx]
				}
			}
		case *ast.CompositeLit:
			if !isPathmatrixExpectationsType(pass, node) {
				return true
			}
			overriddenWindowsFields := windowsOverrideFields(pass, node)
			for _, elt := range node.Elts {
				kv, ok := elt.(*ast.KeyValueExpr)
				if !ok {
					continue
				}
				fieldName := keyExprName(kv.Key)
				if !isDivergentExpectationField(fieldName) {
					continue
				}
				if overriddenWindowsFields[fieldName] {
					continue
				}
				passRelativeCall, found := findPassRelativeCall(pass, kv.Value)
				if !found {
					continue
				}
				if hasIgnoreAtPos(pass, passRelativeCall.Pos()) {
					continue
				}
				constName, found := referencedDivergentInputConstant(pass, passRelativeCall.Args[0], varBindings)
				if !found {
					continue
				}
				reportPathmatrixDivergentFinding(pass, passRelativeCall, funcQualName, fieldName, constName, bl)
			}
		}
		return true
	})
}

// isPathmatrixExpectationsType reports whether lit is a composite literal
// of the pathmatrix.Expectations struct type. Used to scope the check to
// matrix call sites (including elided composite literals in slice/map literals).
func isPathmatrixExpectationsType(pass *analysis.Pass, lit *ast.CompositeLit) bool {
	if pass == nil || pass.TypesInfo == nil || lit == nil {
		return false
	}
	t := pass.TypesInfo.TypeOf(lit)
	if t == nil && lit.Type != nil {
		t = pass.TypesInfo.TypeOf(lit.Type)
	}
	if t == nil {
		return false
	}
	named := unwrapNamedType(t, false)
	if named == nil {
		return false
	}
	obj := named.Obj()
	return isPathmatrixObject(obj) && obj.Name() == "Expectations"
}

// windowsOverrideFields returns the set of Expectations field names that
// have an explicit override in the composite literal's OnWindows entry.
// Dynamic helper/variable OnWindows overrides that cannot be inspected as a
// composite literal conservatively mark the three divergent fields overridden.
func windowsOverrideFields(pass *analysis.Pass, lit *ast.CompositeLit) map[string]bool {
	overridden := make(map[string]bool)
	for _, elt := range lit.Elts {
		kv, ok := elt.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		if keyExprName(kv.Key) != "OnWindows" {
			continue
		}
		if isNilIdent(kv.Value) {
			continue
		}
		overlit := unwrapPlatformOverrideLiteral(kv.Value)
		if overlit == nil {
			overridden["WindowsDriveAbs"] = true
			overridden["WindowsRooted"] = true
			overridden["UNC"] = true
			continue
		}
		for _, oElt := range overlit.Elts {
			oKV, ok := oElt.(*ast.KeyValueExpr)
			if !ok {
				continue
			}
			overridden[keyExprName(oKV.Key)] = true
		}
		_ = pass
	}
	return overridden
}

// unwrapPlatformOverrideLiteral peels &PlatformOverride{...} or a
// helper-call returning *PlatformOverride down to the inner composite
// literal so windowsOverrideFields can read its keyed entries.
func unwrapPlatformOverrideLiteral(expr ast.Expr) *ast.CompositeLit {
	switch e := expr.(type) {
	case *ast.UnaryExpr:
		if lit, ok := e.X.(*ast.CompositeLit); ok {
			return lit
		}
	case *ast.CompositeLit:
		return e
	}
	return nil
}

// keyExprName extracts the field name from an Expectations literal key.
// Returns the empty string for non-identifier keys.
func keyExprName(expr ast.Expr) string {
	if id, ok := expr.(*ast.Ident); ok {
		return id.Name
	}
	return ""
}

// isDivergentExpectationField reports whether fieldName is one of the
// three Expectations base-vector fields whose absoluteness diverges by
// platform.
func isDivergentExpectationField(fieldName string) bool {
	switch fieldName {
	case "WindowsDriveAbs", "WindowsRooted", "UNC":
		return true
	}
	return false
}

// findPassRelativeCall searches expr for a top-level call to
// pathmatrix.PassRelative(arg). Returns the call expression and true
// when matched.
func findPassRelativeCall(pass *analysis.Pass, expr ast.Expr) (*ast.CallExpr, bool) {
	call, ok := expr.(*ast.CallExpr)
	if !ok {
		return nil, false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel == nil || sel.Sel.Name != "PassRelative" {
		return nil, false
	}
	obj := pass.TypesInfo.ObjectOf(sel.Sel)
	if !isPathmatrixObject(obj) {
		return nil, false
	}
	if len(call.Args) != 1 {
		return nil, false
	}
	return call, true
}

// referencedDivergentInputConstant reports whether expr transitively
// references one of the three platform-divergent pathmatrix input
// constants (InputUNC, InputWindowsDriveAbs, InputWindowsRooted), and
// returns the constant's name if so. The walk handles direct
// identifiers, binary-expression concatenation (e.g.
// `pathmatrix.InputUNC + ".sh"`), and parenthesized expressions.
func referencedDivergentInputConstant(pass *analysis.Pass, expr ast.Expr, varBindings map[*types.Var]ast.Expr) (string, bool) {
	return referencedDivergentInputConstantVisited(pass, expr, varBindings, nil)
}

func referencedDivergentInputConstantVisited(
	pass *analysis.Pass,
	expr ast.Expr,
	varBindings map[*types.Var]ast.Expr,
	visited map[*types.Var]bool,
) (string, bool) {
	if pass == nil || pass.TypesInfo == nil || expr == nil {
		return "", false
	}
	switch e := stripParens(expr).(type) {
	case *ast.Ident:
		if v := varFromIdentExpr(pass, e); v != nil && varBindings[v] != nil {
			if visited == nil {
				visited = make(map[*types.Var]bool)
			}
			if !visited[v] {
				visited[v] = true
				return referencedDivergentInputConstantVisited(pass, varBindings[v], varBindings, visited)
			}
		}
	case *ast.SelectorExpr:
		if e.Sel == nil {
			return "", false
		}
		obj := pass.TypesInfo.ObjectOf(e.Sel)
		if !isPathmatrixObject(obj) {
			return "", false
		}
		switch obj.Name() {
		case "InputUNC", "InputWindowsDriveAbs", "InputWindowsRooted":
			return obj.Name(), true
		}
	case *ast.BinaryExpr:
		if name, ok := referencedDivergentInputConstantVisited(pass, e.X, varBindings, visited); ok {
			return name, true
		}
		if name, ok := referencedDivergentInputConstantVisited(pass, e.Y, varBindings, visited); ok {
			return name, true
		}
	}
	return "", false
}

// reportPathmatrixDivergentFinding emits the diagnostic at the
// PassRelative call site, honoring baseline suppression.
func reportPathmatrixDivergentFinding(
	pass *analysis.Pass,
	call *ast.CallExpr,
	funcQualName, fieldName, constName string,
	bl *BaselineConfig,
) {
	posKey := semanticNodeKey(pass, call.Pos())
	msg := fmt.Sprintf(
		"pathmatrix.PassRelative on platform-divergent vector %s in %s "+
			"(argument references %s); on Windows, filepath.IsAbs treats this "+
			"input differently than on Linux/macOS, so a single PassRelative "+
			"expectation will fail on the divergent platform. "+
			"Use pathmatrix.PassHostNativeAbs(input) (recommended), or set "+
			"an OnWindows override on the surrounding Expectations literal",
		fieldName, funcQualName, constName,
	)
	findingID := PackageScopedFindingID(pass, CategoryPathmatrixDivergent, funcQualName, fieldName, posKey)
	if bl != nil && bl.ContainsFinding(CategoryPathmatrixDivergent, findingID, msg) {
		return
	}
	reportDiagnostic(pass, call.Pos(), CategoryPathmatrixDivergent, findingID, msg)
}

// pathmatrixPkgName is the canonical package name. Symbols are matched
// by package name rather than full import path so test fixtures with a
// fixture-local stub `pathmatrix` package exercise the same code paths
// as the real package consumers.
const pathmatrixPkgName = "pathmatrix"

// isPathmatrixObject reports whether the given types.Object resolves to
// a symbol whose package is named `pathmatrix`. Used as the scope for
// PassRelative, Expectations, and Input* constant detection.
func isPathmatrixObject(obj types.Object) bool {
	if obj == nil || obj.Pkg() == nil {
		return false
	}
	return obj.Pkg().Name() == pathmatrixPkgName
}

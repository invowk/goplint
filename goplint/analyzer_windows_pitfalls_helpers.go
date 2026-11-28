// SPDX-License-Identifier: MPL-2.0

package goplint

import (
	"go/ast"
	"go/token"
	"go/types"

	"golang.org/x/tools/go/analysis"
)

func cobraCommandParamListVars(pass *analysis.Pass, fields *ast.FieldList) map[*types.Var]bool {
	out := make(map[*types.Var]bool)
	if pass == nil || pass.TypesInfo == nil || fields == nil {
		return out
	}
	for _, field := range fields.List {
		if !isCobraCommandType(field.Type, pass.TypesInfo) {
			continue
		}
		for _, name := range field.Names {
			if v, ok := pass.TypesInfo.ObjectOf(name).(*types.Var); ok {
				out[v] = true
			}
		}
	}
	return out
}

func collectCobraCommandContextVars(pass *analysis.Pass, body *ast.BlockStmt, cobraVars map[*types.Var]bool) map[*types.Var]bool {
	out := make(map[*types.Var]bool)
	if pass == nil || pass.TypesInfo == nil || body == nil || len(cobraVars) == 0 {
		return out
	}
	ast.Inspect(body, func(n ast.Node) bool {
		if _, ok := n.(*ast.FuncLit); ok {
			return false
		}
		switch node := n.(type) {
		case *ast.AssignStmt:
			for idx, lhs := range node.Lhs {
				if idx >= len(node.Rhs) {
					continue
				}
				if v := varFromIdentExpr(pass, lhs); v != nil && isCobraCommandContextCall(pass, node.Rhs[idx], cobraVars) {
					out[v] = true
				}
			}
		case *ast.ValueSpec:
			for idx, lhs := range node.Names {
				if idx >= len(node.Values) {
					continue
				}
				if v := varFromIdentExpr(pass, lhs); v != nil && isCobraCommandContextCall(pass, node.Values[idx], cobraVars) {
					out[v] = true
				}
			}
		}
		return true
	})
	return out
}

func isCobraCommandContextCall(pass *analysis.Pass, expr ast.Expr, cobraVars map[*types.Var]bool) bool {
	call, ok := stripParens(expr).(*ast.CallExpr)
	if !ok || len(call.Args) != 0 {
		return false
	}
	sel, ok := stripParens(call.Fun).(*ast.SelectorExpr)
	if !ok || sel.Sel == nil || sel.Sel.Name != "Context" {
		return false
	}
	cmdVar := varFromIdentExpr(pass, sel.X)
	return cmdVar != nil && cobraVars[cmdVar]
}

func isDefensiveNilContextFallback(
	pass *analysis.Pass,
	call *ast.CallExpr,
	cmdCtxVars, cobraVars map[*types.Var]bool,
	parentMap map[ast.Node]ast.Node,
) bool {
	child := ast.Node(call)
	for child != nil {
		if ifStmt, ok := parentMap[child].(*ast.IfStmt); ok && isDescendantOrSelf(child, ifStmt.Body, parentMap) {
			if bin, ok := stripParens(ifStmt.Cond).(*ast.BinaryExpr); ok && bin.Op == token.EQL {
				if isNilCheckOnCmdCtx(pass, bin, cmdCtxVars, cobraVars) {
					return true
				}
			}
		}
		child = parentMap[child]
	}
	return false
}

func isNilCheckOnCmdCtx(pass *analysis.Pass, bin *ast.BinaryExpr, cmdCtxVars, cobraVars map[*types.Var]bool) bool {
	var target ast.Expr
	switch {
	case isNilIdent(bin.X):
		target = bin.Y
	case isNilIdent(bin.Y):
		target = bin.X
	default:
		return false
	}
	if v := varFromIdentExpr(pass, target); v != nil && cmdCtxVars[v] {
		return true
	}
	return isCobraCommandContextCall(pass, target, cobraVars)
}

func recordBoundaryVarAssignment(pass *analysis.Pass, lhs, rhs ast.Expr, relVars, cleanVars map[*types.Var]bool) {
	v := varFromIdentExpr(pass, lhs)
	if v == nil {
		return
	}
	switch exprBoundaryVarKind(pass, rhs, relVars, cleanVars) {
	case "rel":
		relVars[v] = true
		delete(cleanVars, v)
	case "clean":
		cleanVars[v] = true
		delete(relVars, v)
	default:
		delete(relVars, v)
		delete(cleanVars, v)
	}
}

func exprBoundaryVarKind(pass *analysis.Pass, expr ast.Expr, relVars, cleanVars map[*types.Var]bool) string {
	expr = unwrapStringConversion(pass, expr)
	if call, ok := stripParens(expr).(*ast.CallExpr); ok {
		if isCallToPathFilepathFunc(pass, call, "ToSlash") && len(call.Args) == 1 {
			return exprBoundaryVarKind(pass, call.Args[0], relVars, cleanVars)
		}
		if isCallToPathFilepathFunc(pass, call, "Rel") {
			return "rel"
		}
		if isCallToPathFilepathFunc(pass, call, "Clean") || isCallToPathFilepathFunc(pass, call, "Abs") || isCallToPathFilepathFunc(pass, call, "EvalSymlinks") {
			return "clean"
		}
	}
	if v := varFromIdentExpr(pass, expr); v != nil {
		if relVars[v] {
			return "rel"
		}
		if cleanVars[v] {
			return "clean"
		}
	}
	return ""
}

func hasManualPathBoundaryGuard(pass *analysis.Pass, call *ast.CallExpr, parentMap map[ast.Node]ast.Node) bool {
	child := ast.Node(call)
	for child != nil {
		if bin, ok := parentMap[child].(*ast.BinaryExpr); ok && bin.Op == token.LAND {
			sibling := bin.Y
			if child == bin.Y {
				sibling = bin.X
			}
			hasGuard := false
			ast.Inspect(sibling, func(n ast.Node) bool {
				switch node := n.(type) {
				case *ast.SelectorExpr:
					if node.Sel != nil && node.Sel.Name == "Separator" {
						hasGuard = true
						return false
					}
				case *ast.BasicLit:
					if node.Kind == token.CHAR && (node.Value == `'/'` || node.Value == `'\\'`) {
						hasGuard = true
						return false
					}
				case *ast.BinaryExpr:
					if node.Op == token.EQL && (isLenCallExpr(node.X) || isLenCallExpr(node.Y)) {
						hasGuard = true
						return false
					}
				}
				return true
			})
			if hasGuard {
				return true
			}
		}
		child = parentMap[child]
	}
	_ = pass
	return false
}

func isLenCallExpr(expr ast.Expr) bool {
	call, ok := stripParens(expr).(*ast.CallExpr)
	if !ok || len(call.Args) != 1 {
		return false
	}
	ident, ok := stripParens(call.Fun).(*ast.Ident)
	return ok && ident.Name == "len"
}

func isCobraCommandType(expr ast.Expr, info *types.Info) bool {
	if expr == nil || info == nil {
		return false
	}
	return isNamedCobraCommand(info.TypeOf(expr))
}

func isNamedCobraCommand(t types.Type) bool {
	ptr, ok := types.Unalias(t).(*types.Pointer)
	if ok {
		t = ptr.Elem()
	}
	named, ok := types.Unalias(t).(*types.Named)
	if !ok || named.Obj() == nil || named.Obj().Pkg() == nil {
		return false
	}
	return named.Obj().Name() == "Command" && named.Obj().Pkg().Path() == "github.com/spf13/cobra"
}

func isContextBackgroundCall(pass *analysis.Pass, call *ast.CallExpr) bool {
	return isPackageFuncMatch(pass, call, "context", func(name string) bool {
		return name == "Background"
	})
}

func unwrapStringConversion(pass *analysis.Pass, expr ast.Expr) ast.Expr {
	for {
		call, ok := stripParens(expr).(*ast.CallExpr)
		if !ok || len(call.Args) != 1 {
			return expr
		}
		tv, ok := pass.TypesInfo.Types[call.Fun]
		if !ok || !tv.IsType() {
			return expr
		}
		if basic, ok := types.Unalias(tv.Type).(*types.Basic); !ok || basic.Kind() != types.String {
			return expr
		}
		expr = call.Args[0]
	}
}

func varFromIdentExpr(pass *analysis.Pass, expr ast.Expr) *types.Var {
	ident, ok := stripParens(expr).(*ast.Ident)
	if !ok {
		return nil
	}
	obj := pass.TypesInfo.ObjectOf(ident)
	v, ok := obj.(*types.Var)
	if !ok {
		return nil
	}
	return v
}

func typeNameString(t types.Type) string {
	if t == nil {
		return ""
	}
	return types.TypeString(types.Unalias(t), func(pkg *types.Package) string {
		if pkg == nil {
			return ""
		}
		return pkg.Name()
	})
}

func typeNameStringFromExpr(expr ast.Expr) string {
	switch e := stripParens(expr).(type) {
	case *ast.Ident:
		return e.Name
	case *ast.StarExpr:
		return typeNameStringFromExpr(e.X)
	case *ast.SelectorExpr:
		return e.Sel.Name
	default:
		return ""
	}
}

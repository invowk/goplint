// SPDX-License-Identifier: MPL-2.0

package goplint

import (
	"go/ast"
	"go/token"
	"go/types"

	"golang.org/x/tools/go/analysis"
)

// resolveCastAssignmentTarget resolves whether a cast call is assigned to a
// trackable LHS target. It handles parenthesized RHS forms like:
//   - x := (DDDType(raw))
//   - var x DDDType = ((DDDType(raw)))
//   - h := Holder{Name: DDDType(raw)} / h := &Holder{Name: DDDType(raw)}
//
// The returned assignment node is either *ast.AssignStmt or *ast.ValueSpec.
func resolveCastAssignmentTarget(
	pass *analysis.Pass,
	call *ast.CallExpr,
	parentMap map[ast.Node]ast.Node,
) (target castTarget, assignment ast.Node, ok bool) {
	assignedNode, parent := parentAfterParens(call, parentMap)
	if parent == nil {
		return castTarget{}, nil, false
	}

	switch p := parent.(type) {
	case *ast.AssignStmt:
		idx := exprNodeIndex(p.Rhs, assignedNode)
		if idx < 0 || idx >= len(p.Lhs) {
			return castTarget{}, nil, false
		}
		target, ok := castTargetFromExpr(pass, p.Lhs[idx])
		if !ok {
			return castTarget{}, nil, false
		}
		return target, p, true
	case *ast.ValueSpec:
		idx := exprNodeIndex(p.Values, assignedNode)
		if idx < 0 || idx >= len(p.Names) {
			return castTarget{}, nil, false
		}
		target, ok := castTargetFromExpr(pass, p.Names[idx])
		if !ok {
			return castTarget{}, nil, false
		}
		return target, p, true
	default:
		return resolveCompositeLitFieldCastTarget(pass, call, assignedNode, parent, parentMap)
	}
}

func resolveCompositeLitFieldCastTarget(
	pass *analysis.Pass,
	call *ast.CallExpr,
	assignedNode ast.Node,
	parent ast.Node,
	parentMap map[ast.Node]ast.Node,
) (castTarget, ast.Node, bool) {
	if pass == nil || pass.TypesInfo == nil || call == nil {
		return castTarget{}, nil, false
	}
	var compLit *ast.CompositeLit
	var fieldName string
	switch container := parent.(type) {
	case *ast.KeyValueExpr:
		if container.Value != assignedNode {
			return castTarget{}, nil, false
		}
		keyIdent, ok := container.Key.(*ast.Ident)
		if !ok {
			return castTarget{}, nil, false
		}
		fieldName = keyIdent.Name
		comp, ok := parentMap[container].(*ast.CompositeLit)
		if !ok {
			return castTarget{}, nil, false
		}
		compLit = comp
	case *ast.CompositeLit:
		elemIdx := exprNodeIndex(container.Elts, assignedNode)
		if elemIdx < 0 {
			return castTarget{}, nil, false
		}
		structType := structTypeForExpr(pass, container)
		if structType == nil || elemIdx >= structType.NumFields() {
			return castTarget{}, nil, false
		}
		fieldName = structType.Field(elemIdx).Name()
		compLit = container
	default:
		return castTarget{}, nil, false
	}
	if compLit == nil || fieldName == "" {
		return castTarget{}, nil, false
	}
	structType := structTypeForExpr(pass, compLit)
	if structType == nil {
		return castTarget{}, nil, false
	}
	valueNode, outerParent := parentAfterParens(compLit, parentMap)
	if addr, ok := outerParent.(*ast.UnaryExpr); ok && addr.Op == token.AND && addr.X == valueNode {
		valueNode, outerParent = parentAfterParens(addr, parentMap)
	}
	var lhsExpr ast.Expr
	switch p := outerParent.(type) {
	case *ast.AssignStmt:
		idx := exprNodeIndex(p.Rhs, valueNode)
		if idx < 0 || idx >= len(p.Lhs) {
			return castTarget{}, nil, false
		}
		lhsExpr = p.Lhs[idx]
	case *ast.ValueSpec:
		idx := exprNodeIndex(p.Values, valueNode)
		if idx < 0 || idx >= len(p.Names) {
			return castTarget{}, nil, false
		}
		lhsExpr = p.Names[idx]
	default:
		return castTarget{}, nil, false
	}
	baseTarget, ok := castTargetFromExpr(pass, lhsExpr)
	if !ok || baseTarget.targetKey == "" {
		return castTarget{}, nil, false
	}
	fieldType := pass.TypesInfo.TypeOf(call)
	fieldTarget := castTarget{
		displayName:      baseTarget.displayName + "." + fieldName,
		targetKey:        baseTarget.targetKey + "." + fieldName,
		staticType:       fieldType,
		dynamicIndexBase: baseTarget.dynamicIndexBase,
		originExpr:       call,
		declarationExpr:  baseTarget.originExpr,
	}
	return fieldTarget, outerParent, true
}

func structTypeForExpr(pass *analysis.Pass, expr ast.Expr) *types.Struct {
	if pass == nil || pass.TypesInfo == nil || expr == nil {
		return nil
	}
	t := pass.TypesInfo.TypeOf(expr)
	if t == nil {
		return nil
	}
	if ptr, ok := types.Unalias(t).Underlying().(*types.Pointer); ok {
		t = ptr.Elem()
	}
	s, _ := types.Unalias(t).Underlying().(*types.Struct)
	return s
}

// parentAfterParens walks upward through parenthesized expression wrappers and
// returns the outer-most parenthesized node (or the original node) plus its
// immediate non-paren parent.
func parentAfterParens(start ast.Node, parentMap map[ast.Node]ast.Node) (ast.Node, ast.Node) {
	current := start
	for {
		parent := parentMap[current]
		paren, ok := parent.(*ast.ParenExpr)
		if !ok || paren.X != current {
			return current, parent
		}
		current = paren
	}
}

func exprNodeIndex(exprs []ast.Expr, target ast.Node) int {
	for i, expr := range exprs {
		if expr == target {
			return i
		}
	}
	return -1
}

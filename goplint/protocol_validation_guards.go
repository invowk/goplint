// SPDX-License-Identifier: MPL-2.0

package goplint

import (
	"go/ast"
	"go/token"
	"go/types"
	"slices"
	"strings"

	"golang.org/x/tools/go/analysis"
)

func protocolValidationFailureDischargesObligation(
	pass *analysis.Pass,
	decl *ast.FuncDecl,
	ssaRes *ssaResult,
	parentMap map[ast.Node]ast.Node,
	target castTarget,
	invocation protocolValidationInvocation,
) bool {
	if pass == nil || len(parentMap) == 0 || target.originExpr == nil || invocation.Call == nil {
		return false
	}
	call := protocolASTCallAtPositionWithSSA(pass, ssaRes, protocolCallInstructionPosition(invocation.Call))
	if call == nil {
		return false
	}
	conditional := protocolValidationGuardForCall(pass, call, parentMap)
	if conditional == nil {
		return false
	}
	failureUsesTrue, relationOK := protocolInvocationFailureBranch(invocation)
	if !relationOK {
		return false
	}
	failureBranch := ast.Stmt(conditional.Body)
	if !failureUsesTrue {
		failureBranch = conditional.Else
	}
	if protocolStatementTerminatesProcedure(failureBranch) &&
		!protocolStatementReferencesTarget(pass, decl, failureBranch, target) {
		return true
	}
	block, ok := failureBranch.(*ast.BlockStmt)
	if !ok || len(block.List) == 0 {
		return false
	}
	lastIdx := len(block.List) - 1
	branch, ok := block.List[lastIdx].(*ast.BranchStmt)
	if !ok || (branch.Tok != token.CONTINUE && branch.Tok != token.BREAK) {
		return false
	}
	for _, stmt := range block.List[:lastIdx] {
		if protocolStatementReferencesTarget(pass, nil, stmt, target) {
			return false
		}
	}
	loopBody := protocolBranchLoopBody(pass, branch, parentMap)
	return loopBody != nil &&
		target.originExpr.Pos() >= loopBody.Pos() &&
		target.originExpr.End() <= loopBody.End() &&
		protocolTargetDeclaredInBlock(pass, target, loopBody)
}

func protocolTargetDeclaredInBlock(pass *analysis.Pass, target castTarget, block *ast.BlockStmt) bool {
	if pass == nil || pass.TypesInfo == nil || block == nil {
		return false
	}
	expr := target.originExpr
	if target.declarationExpr != nil {
		expr = target.declarationExpr
	}
	for expr != nil {
		switch e := stripParensAndStar(expr).(type) {
		case *ast.Ident:
			obj := objectForIdent(pass, e)
			if obj == nil || !obj.Pos().IsValid() {
				return false
			}
			return obj.Pos() >= block.Pos() && obj.Pos() <= block.End()
		case *ast.SelectorExpr:
			expr = e.X
		default:
			return false
		}
	}
	return false
}

func protocolStatementReferencesTarget(pass *analysis.Pass, decl *ast.FuncDecl, statement ast.Stmt, target castTarget) bool {
	return protocolSubtreeReferencesTarget(pass, decl, statement, target, false)
}

func protocolSubtreeReferencesTarget(
	pass *analysis.Pass,
	decl *ast.FuncDecl,
	root ast.Node,
	target castTarget,
	skipDirectDisplay bool,
) bool {
	if pass == nil || root == nil {
		return false
	}
	found := false
	ast.Inspect(root, func(node ast.Node) bool {
		if found {
			return false
		}
		if call, ok := node.(*ast.CallExpr); ok && isAutoSkipCall(pass, call) {
			// Skip direct display/comparison value args to auto-skip calls such
			// as fmt.Errorf("...: %w", x, err), but inspect nested non-display
			// calls (for example log.Println(consume(x))) and closures.
			for _, arg := range call.Args {
				if protocolSubtreeReferencesTarget(pass, decl, arg, target, true) {
					found = true
					return false
				}
			}
			return false
		}
		if skipDirectDisplay {
			if _, isLit := node.(*ast.FuncLit); isLit {
				if protocolSubtreeReferencesTarget(pass, decl, node, target, false) {
					found = true
					return false
				}
				return false
			}
			if call, ok := node.(*ast.CallExpr); ok && !isTypeConversionCall(pass, call) {
				if protocolSubtreeReferencesTarget(pass, decl, call, target, false) {
					found = true
					return false
				}
				return false
			}
			return true
		}
		if ret, ok := node.(*ast.ReturnStmt); ok && len(ret.Results) == 0 && decl != nil && decl.Type != nil && decl.Type.Results != nil {
			for _, field := range decl.Type.Results.List {
				for _, name := range field.Names {
					if targetKeyMatchesOrContains(target.key(), targetKeyForExpr(pass, name)) {
						found = true
						return false
					}
				}
			}
		}
		expression, ok := node.(ast.Expr)
		if ok && (target.aliasResolution(pass, expression) != protocolAliasUnknown ||
			targetKeyMatchesOrContains(target.key(), targetKeyForExpr(pass, expression))) {
			found = true
			return false
		}
		return true
	})
	return found
}

func targetKeyMatchesOrContains(targetKey, exprKey string) bool {
	if targetKey == "" || exprKey == "" {
		return false
	}
	return targetKey == exprKey ||
		strings.HasPrefix(targetKey, exprKey+".") ||
		strings.HasPrefix(targetKey, exprKey+"[")
}

func isTypeConversionCall(pass *analysis.Pass, call *ast.CallExpr) bool {
	if pass == nil || pass.TypesInfo == nil || call == nil {
		return false
	}
	tv, ok := pass.TypesInfo.Types[call.Fun]
	return ok && tv.IsType()
}

func protocolInvocationFailureBranch(invocation protocolValidationInvocation) (bool, bool) {
	if invocation.Call == nil || invocation.Call.Parent() == nil {
		return false, false
	}
	for _, effect := range collectProtocolValidationEdgeEffects(
		invocation.Call.Parent(),
		[]protocolValidationInvocation{invocation},
	) {
		if effect.Result != protocolErrorResultNonNil || effect.From == nil || len(effect.From.Succs) != 2 {
			continue
		}
		return effect.To == effect.From.Succs[0], true
	}
	return false, false
}

func protocolStatementTerminatesProcedure(statement ast.Stmt) bool {
	switch typed := statement.(type) {
	case *ast.ReturnStmt:
		return true
	case *ast.BlockStmt:
		return len(typed.List) > 0 && protocolStatementTerminatesProcedure(typed.List[len(typed.List)-1])
	case *ast.IfStmt:
		return typed.Else != nil &&
			protocolStatementTerminatesProcedure(typed.Body) &&
			protocolStatementTerminatesProcedure(typed.Else)
	default:
		return false
	}
}

func protocolValidationGuardForCall(
	pass *analysis.Pass,
	call *ast.CallExpr,
	parentMap map[ast.Node]ast.Node,
) *ast.IfStmt {
	for current := ast.Node(call); current != nil; current = parentMap[current] {
		conditional, ok := current.(*ast.IfStmt)
		if !ok || conditional.Init == nil || conditional.Cond == nil {
			continue
		}
		if !isDescendantOrSelf(call, conditional.Init, parentMap) {
			continue
		}
		errObj := errorVarAssignedByStatement(pass, conditional.Init, call, parentMap)
		if errObj != nil && isSimpleErrorNilComparison(pass, conditional.Cond, errObj) {
			return conditional
		}
	}
	// Also handle err := x.Validate(); if err != nil { ... } on the
	// immediately following statement in the same block.
	var stmt ast.Stmt
	var block *ast.BlockStmt
	for current := ast.Node(call); current != nil; current = parentMap[current] {
		if _, isLit := current.(*ast.FuncLit); isLit {
			return nil
		}
		s, isStmt := current.(ast.Stmt)
		if !isStmt {
			continue
		}
		if parentBlock, ok := parentMap[s].(*ast.BlockStmt); ok {
			stmt = s
			block = parentBlock
			break
		}
	}
	if stmt == nil || block == nil {
		return nil
	}
	errObj := errorVarAssignedByStatement(pass, stmt, call, parentMap)
	if errObj == nil {
		return nil
	}
	stmtIdx := slices.Index(block.List, stmt)
	if stmtIdx < 0 || stmtIdx+1 >= len(block.List) {
		return nil
	}
	nextIf, ok := block.List[stmtIdx+1].(*ast.IfStmt)
	if !ok || nextIf.Init != nil || nextIf.Cond == nil {
		return nil
	}
	if isSimpleErrorNilComparison(pass, nextIf.Cond, errObj) {
		return nextIf
	}
	return nil
}

func isSimpleErrorNilComparison(pass *analysis.Pass, cond ast.Expr, target types.Object) bool {
	if pass == nil || pass.TypesInfo == nil || cond == nil || target == nil {
		return false
	}
	bin, ok := stripParens(cond).(*ast.BinaryExpr)
	if !ok || (bin.Op != token.EQL && bin.Op != token.NEQ) {
		return false
	}
	left := stripParens(bin.X)
	right := stripParens(bin.Y)
	return (identMatchesObject(pass, left, target) && exprIsPredeclaredNil(pass, right)) ||
		(identMatchesObject(pass, right, target) && exprIsPredeclaredNil(pass, left))
}

func identMatchesObject(pass *analysis.Pass, expr ast.Expr, target types.Object) bool {
	ident, ok := expr.(*ast.Ident)
	return ok && objectForIdent(pass, ident) == target
}

func exprIsPredeclaredNil(pass *analysis.Pass, expr ast.Expr) bool {
	ident, ok := expr.(*ast.Ident)
	if !ok || ident.Name != "nil" {
		return false
	}
	_, isNil := objectForIdent(pass, ident).(*types.Nil)
	return isNil
}

func errorVarAssignedByStatement(
	pass *analysis.Pass,
	stmt ast.Stmt,
	call *ast.CallExpr,
	parentMap map[ast.Node]ast.Node,
) types.Object {
	if pass == nil || pass.TypesInfo == nil || stmt == nil {
		return nil
	}
	assign, ok := stmt.(*ast.AssignStmt)
	if !ok || len(assign.Rhs) == 0 {
		return nil
	}
	if len(assign.Rhs) == len(assign.Lhs) {
		for i, rhs := range assign.Rhs {
			if !isDescendantOrSelf(call, rhs, parentMap) {
				continue
			}
			ident, ok := stripParens(assign.Lhs[i]).(*ast.Ident)
			if !ok || ident.Name == "_" {
				return nil
			}
			obj := objectForIdent(pass, ident)
			if obj != nil && isErrorType(obj.Type()) {
				return obj
			}
		}
		return nil
	}
	if len(assign.Rhs) == 1 && isDescendantOrSelf(call, assign.Rhs[0], parentMap) {
		var found types.Object
		for _, lhs := range assign.Lhs {
			ident, ok := stripParens(lhs).(*ast.Ident)
			if !ok || ident.Name == "_" {
				continue
			}
			obj := objectForIdent(pass, ident)
			if obj != nil && isErrorType(obj.Type()) {
				if found != nil {
					return nil
				}
				found = obj
			}
		}
		return found
	}
	return nil
}

func protocolBranchLoopBody(
	pass *analysis.Pass,
	branch *ast.BranchStmt,
	parentMap map[ast.Node]ast.Node,
) *ast.BlockStmt {
	var targetLabel types.Object
	if branch.Label != nil && pass != nil && pass.TypesInfo != nil {
		targetLabel = objectForIdent(pass, branch.Label)
	}
	for current := parentMap[branch]; current != nil; current = parentMap[current] {
		switch statement := current.(type) {
		case *ast.RangeStmt:
			if targetLabel == nil || enclosingLabeledObj(pass, statement, parentMap) == targetLabel {
				return statement.Body
			}
		case *ast.ForStmt:
			if targetLabel == nil || enclosingLabeledObj(pass, statement, parentMap) == targetLabel {
				return statement.Body
			}
		case *ast.SwitchStmt, *ast.TypeSwitchStmt, *ast.SelectStmt:
			// An unlabeled break exits only the innermost switch/select, not
			// an enclosing loop.
			if branch.Tok == token.BREAK && targetLabel == nil {
				return nil
			}
		case *ast.FuncLit:
			return nil
		}
	}
	return nil
}

func enclosingLabeledObj(
	pass *analysis.Pass,
	stmt ast.Stmt,
	parentMap map[ast.Node]ast.Node,
) types.Object {
	if pass == nil || pass.TypesInfo == nil || stmt == nil {
		return nil
	}
	labeled, ok := parentMap[stmt].(*ast.LabeledStmt)
	if !ok || labeled.Label == nil {
		return nil
	}
	return objectForIdent(pass, labeled.Label)
}

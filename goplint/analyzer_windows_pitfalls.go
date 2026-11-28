// SPDX-License-Identifier: MPL-2.0

package goplint

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"strings"

	"golang.org/x/tools/go/analysis"
)

var commandExecutionMethods = map[string]bool{
	"CombinedOutput": true,
	"Output":         true,
	"Run":            true,
	"Start":          true,
	"Wait":           true,
}

func inspectCommandWaitDelay(
	pass *analysis.Pass,
	fn *ast.FuncDecl,
	cfg *ExceptionConfig,
	bl *BaselineConfig,
) {
	if fn == nil || fn.Body == nil || shouldSkipFunc(fn) {
		return
	}
	funcQualName := qualFuncName(pass, fn)
	if isPlatformCategoryExcepted(cfg, funcQualName+".command-waitdelay", "command-waitdelay") {
		return
	}

	tracked := make(map[*types.Var]token.Pos)
	hasWaitDelay := make(map[*types.Var]bool)
	reported := make(map[*types.Var]bool)
	parentMap := buildParentMap(fn.Body)
	unconditionalWaitDelay := collectUnconditionalWaitDelayVars(pass, fn.Body, parentMap)

	ast.Inspect(fn.Body, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.AssignStmt:
			for idx, lhs := range node.Lhs {
				var rhs ast.Expr
				if idx < len(node.Rhs) {
					rhs = node.Rhs[idx]
				}
				if recordWaitDelayAssignment(pass, lhs, rhs, node, fn.Body, parentMap, tracked, hasWaitDelay) {
					continue
				}
				if idx >= len(node.Rhs) {
					continue
				}
				v := varFromIdentExpr(pass, lhs)
				if v == nil {
					continue
				}
				if isExecCommandContextExpr(pass, node.Rhs[idx]) {
					tracked[v] = node.Rhs[idx].Pos()
					hasWaitDelay[v] = false
					reported[v] = false
					continue
				}
				delete(tracked, v)
				delete(hasWaitDelay, v)
				delete(reported, v)
			}
		case *ast.ValueSpec:
			for idx, lhs := range node.Names {
				if idx >= len(node.Values) {
					continue
				}
				v := varFromIdentExpr(pass, lhs)
				if v == nil {
					continue
				}
				if isExecCommandContextExpr(pass, node.Values[idx]) {
					tracked[v] = node.Values[idx].Pos()
					hasWaitDelay[v] = false
					reported[v] = false
					continue
				}
				delete(tracked, v)
				delete(hasWaitDelay, v)
				delete(reported, v)
			}
		case *ast.CallExpr:
			if hasIgnoreAtPos(pass, node.Pos()) {
				return true
			}
			if commandContextImmediateExecution(pass, node) {
				reportCommandWaitDelay(pass, node, funcQualName, bl)
				return true
			}
			v, method := commandMethodCall(pass, node)
			if v == nil || !commandExecutionMethods[method] {
				for _, runnerVar := range commandVarsPassedToRunner(pass, node) {
					if _, ok := tracked[runnerVar]; ok && !hasWaitDelay[runnerVar] && !unconditionalWaitDelay[runnerVar] && !reported[runnerVar] {
						reportCommandWaitDelay(pass, node, funcQualName, bl)
						reported[runnerVar] = true
					}
				}
				return true
			}
			if _, ok := tracked[v]; ok && !hasWaitDelay[v] && !reported[v] {
				reportCommandWaitDelay(pass, node, funcQualName, bl)
				reported[v] = true
			}
		case *ast.ReturnStmt:
			if hasIgnoreAtPos(pass, node.Pos()) {
				return true
			}
			for _, result := range node.Results {
				for _, v := range commandVarsReturnedInPreparedCommand(pass, result) {
					if _, ok := tracked[v]; ok && !hasWaitDelay[v] && !reported[v] {
						reportCommandWaitDelay(pass, result, funcQualName, bl)
						reported[v] = true
					}
				}
			}
		}
		return true
	})
}

func inspectCueFedPathNativeClean(
	pass *analysis.Pass,
	fn *ast.FuncDecl,
	cfg *ExceptionConfig,
	bl *BaselineConfig,
) {
	if fn == nil || fn.Body == nil || shouldSkipFunc(fn) || hasIgnoreDirective(fn.Doc, nil) {
		return
	}
	funcQualName := qualFuncName(pass, fn)
	if isPlatformCategoryExcepted(cfg, funcQualName+".cue-fed-path-native-clean", CategoryCueFedPathNativeClean) {
		return
	}

	pathVars := repoPathParameterVars(pass, fn)
	if len(pathVars) == 0 && !isExportedPathValidatorName(fn.Name.Name) {
		return
	}

	ast.Inspect(fn.Body, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.AssignStmt:
			for idx, lhs := range node.Lhs {
				if idx >= len(node.Rhs) {
					continue
				}
				v := varFromIdentExpr(pass, lhs)
				if v == nil {
					continue
				}
				if exprHasRepoPathProvenance(pass, node.Rhs[idx], pathVars) {
					pathVars[v] = true
					continue
				}
				delete(pathVars, v)
			}
		case *ast.ValueSpec:
			for idx, lhs := range node.Names {
				if idx >= len(node.Values) {
					continue
				}
				v := varFromIdentExpr(pass, lhs)
				if v == nil {
					continue
				}
				if exprHasRepoPathProvenance(pass, node.Values[idx], pathVars) {
					pathVars[v] = true
					continue
				}
				delete(pathVars, v)
			}
		case *ast.CallExpr:
			if !isNativeFilepathClassifierCall(pass, node) || hasIgnoreAtPos(pass, node.Pos()) {
				return true
			}
			for _, arg := range node.Args {
				if exprHasRepoPathProvenance(pass, arg, pathVars) {
					reportCueFedPathNativeClean(pass, node, funcQualName, packageCallFuncName(node), bl)
					return true
				}
			}
		}
		return true
	})
}

func inspectPathBoundaryPrefix(
	pass *analysis.Pass,
	fn *ast.FuncDecl,
	cfg *ExceptionConfig,
	bl *BaselineConfig,
) {
	if fn == nil || fn.Body == nil || shouldSkipFunc(fn) || hasIgnoreDirective(fn.Doc, nil) {
		return
	}
	funcQualName := qualFuncName(pass, fn)
	if isPlatformCategoryExcepted(cfg, funcQualName+".path-boundary-prefix", CategoryPathBoundaryPrefix) {
		return
	}

	relVars := make(map[*types.Var]bool)
	cleanVars := make(map[*types.Var]bool)
	parentMap := buildParentMap(fn.Body)

	ast.Inspect(fn.Body, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.AssignStmt:
			for idx, lhs := range node.Lhs {
				if idx >= len(node.Rhs) {
					continue
				}
				recordBoundaryVarAssignment(pass, lhs, node.Rhs[idx], relVars, cleanVars)
			}
		case *ast.ValueSpec:
			for idx, lhs := range node.Names {
				if idx >= len(node.Values) {
					continue
				}
				recordBoundaryVarAssignment(pass, lhs, node.Values[idx], relVars, cleanVars)
			}
		case *ast.CallExpr:
			if !isStringsHasPrefixCall(pass, node) || len(node.Args) != 2 || hasIgnoreAtPos(pass, node.Pos()) {
				return true
			}
			firstKind := exprBoundaryVarKind(pass, node.Args[0], relVars, cleanVars)
			if firstKind == "rel" && isStringConstant(pass, node.Args[1], "..") {
				reportPathBoundaryPrefix(pass, node, funcQualName, "filepath.Rel result is checked with strings.HasPrefix(rel, \"..\"); require rel == \"..\" or \"..\"+separator boundary", bl)
				return true
			}
			if firstKind == "clean" && exprBoundaryVarKind(pass, node.Args[1], relVars, cleanVars) == "clean" {
				if !hasManualPathBoundaryGuard(pass, node, parentMap) {
					reportPathBoundaryPrefix(pass, node, funcQualName, "cleaned path containment uses strings.HasPrefix(candidate, base) without exact match or separator boundary", bl)
				}
			}
		}
		return true
	})
}

func inspectVolumeMountHostToSlash(
	pass *analysis.Pass,
	fn *ast.FuncDecl,
	cfg *ExceptionConfig,
	bl *BaselineConfig,
) {
	if fn == nil || fn.Body == nil || shouldSkipFunc(fn) || hasIgnoreDirective(fn.Doc, nil) {
		return
	}
	funcQualName := qualFuncName(pass, fn)
	if isPlatformCategoryExcepted(cfg, funcQualName+".volume-mount-host-toslash", CategoryVolumeMountHostToSlash) {
		return
	}

	parentMap := buildParentMap(fn.Body)
	volumeCtx := isVolumeMountFormatterFunc(fn)

	ast.Inspect(fn.Body, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.CallExpr:
			if hasIgnoreAtPos(pass, node.Pos()) {
				return true
			}
			if isVolumeMountSpecConversion(pass, node) && len(node.Args) == 1 {
				if volumeSpecExprNeedsToSlash(pass, node.Args[0], true) {
					reportVolumeMountHostToSlash(pass, node, funcQualName, bl)
					return false
				}
				return true
			}
			if isFmtSprintfVolumeMount(pass, node, volumeCtx) {
				reportVolumeMountHostToSlash(pass, node, funcQualName, bl)
				return true
			}
			if volumeCtx && len(node.Args) == 1 && isWriteStringHostPathCall(pass, node) {
				reportVolumeMountHostToSlash(pass, node, funcQualName, bl)
				return true
			}
		case *ast.BinaryExpr:
			if hasIgnoreAtPos(pass, node.Pos()) {
				return true
			}
			if parent, ok := parentMap[node]; ok {
				if parentBin, ok := parent.(*ast.BinaryExpr); ok && parentBin.Op == token.ADD {
					return true
				}
			}
			if volumeSpecExprNeedsToSlash(pass, node, volumeCtx) {
				reportVolumeMountHostToSlash(pass, node, funcQualName, bl)
				return true
			}
		}
		return true
	})
}

func inspectCobraCommandContext(
	pass *analysis.Pass,
	fn *ast.FuncDecl,
	cfg *ExceptionConfig,
	bl *BaselineConfig,
) {
	if fn == nil || fn.Body == nil || shouldSkipFunc(fn) || hasIgnoreDirective(fn.Doc, nil) {
		return
	}
	funcQualName := qualFuncName(pass, fn)
	if isPlatformCategoryExcepted(cfg, funcQualName+".cobra-command-context", CategoryCobraCommandContext) {
		return
	}
	inspectCobraScope(pass, fn.Type.Params, fn.Body, funcQualName, bl)
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		lit, ok := n.(*ast.FuncLit)
		if !ok || lit.Type == nil || lit.Body == nil {
			return true
		}
		inspectCobraScope(pass, lit.Type.Params, lit.Body, funcQualName, bl)
		return true
	})
}

func inspectCobraScope(
	pass *analysis.Pass,
	params *ast.FieldList,
	body *ast.BlockStmt,
	funcQualName string,
	bl *BaselineConfig,
) {
	cobraVars := cobraCommandParamListVars(pass, params)
	if len(cobraVars) == 0 {
		return
	}
	parentMap := buildParentMap(body)
	cmdCtxVars := collectCobraCommandContextVars(pass, body, cobraVars)
	ast.Inspect(body, func(n ast.Node) bool {
		if _, ok := n.(*ast.FuncLit); ok {
			return false
		}
		call, ok := n.(*ast.CallExpr)
		if !ok || !isContextBackgroundCall(pass, call) || hasIgnoreAtPos(pass, call.Pos()) {
			return true
		}
		if isDefensiveNilContextFallback(pass, call, cmdCtxVars, cobraVars, parentMap) {
			return true
		}
		reportCobraCommandContext(pass, call, funcQualName, bl)
		return true
	})
}

func reportCommandWaitDelay(pass *analysis.Pass, node ast.Node, funcQualName string, bl *BaselineConfig) {
	msg := fmt.Sprintf("exec.CommandContext command in %s is used without setting Cmd.WaitDelay before execution; set WaitDelay to bound pipe waits after Windows process cancellation", funcQualName)
	findingID := PackageScopedFindingID(pass, CategoryMissingCommandWaitDelay, funcQualName, semanticNodeKey(pass, node.Pos()))
	reportFindingIfNotBaselined(pass, bl, node.Pos(), CategoryMissingCommandWaitDelay, findingID, msg)
}

func reportCueFedPathNativeClean(pass *analysis.Pass, node ast.Node, funcQualName, filepathFunc string, bl *BaselineConfig) {
	msg := fmt.Sprintf("CUE-fed or repo-relative path in %s flows into filepath.%s before slash-normalized validation; normalize backslashes and use path.Clean for repo-relative checks", funcQualName, filepathFunc)
	findingID := PackageScopedFindingID(pass, CategoryCueFedPathNativeClean, funcQualName, semanticNodeKey(pass, node.Pos()))
	reportFindingIfNotBaselined(pass, bl, node.Pos(), CategoryCueFedPathNativeClean, findingID, msg)
}

func reportPathBoundaryPrefix(pass *analysis.Pass, node ast.Node, funcQualName, reason string, bl *BaselineConfig) {
	msg := fmt.Sprintf("unsafe path boundary check in %s: %s", funcQualName, reason)
	findingID := PackageScopedFindingID(pass, CategoryPathBoundaryPrefix, funcQualName, semanticNodeKey(pass, node.Pos()))
	reportFindingIfNotBaselined(pass, bl, node.Pos(), CategoryPathBoundaryPrefix, findingID, msg)
}

func reportVolumeMountHostToSlash(pass *analysis.Pass, node ast.Node, funcQualName string, bl *BaselineConfig) {
	msg := fmt.Sprintf("container volume mount host path in %s is formatted before filepath.ToSlash; convert the host path before appending ':' to avoid invalid Windows specs", funcQualName)
	findingID := PackageScopedFindingID(pass, CategoryVolumeMountHostToSlash, funcQualName, semanticNodeKey(pass, node.Pos()))
	reportFindingIfNotBaselined(pass, bl, node.Pos(), CategoryVolumeMountHostToSlash, findingID, msg)
}

func reportCobraCommandContext(pass *analysis.Pass, node ast.Node, funcQualName string, bl *BaselineConfig) {
	msg := fmt.Sprintf("Cobra command handler %s calls context.Background(); use cmd.Context() so signal cancellation and caller deadlines reach execution", funcQualName)
	findingID := PackageScopedFindingID(pass, CategoryCobraCommandContext, funcQualName, semanticNodeKey(pass, node.Pos()))
	reportFindingIfNotBaselined(pass, bl, node.Pos(), CategoryCobraCommandContext, findingID, msg)
}

func isPlatformCategoryExcepted(cfg *ExceptionConfig, key, category string) bool {
	return cfg != nil && cfg.isCategoryExcepted(key, category)
}

func recordWaitDelayAssignment(
	pass *analysis.Pass,
	lhs, rhs ast.Expr,
	assign ast.Node,
	body *ast.BlockStmt,
	parentMap map[ast.Node]ast.Node,
	tracked map[*types.Var]token.Pos,
	hasWaitDelay map[*types.Var]bool,
) bool {
	sel, ok := stripParens(lhs).(*ast.SelectorExpr)
	if !ok || sel.Sel == nil || sel.Sel.Name != "WaitDelay" {
		return false
	}
	v := varFromIdentExpr(pass, sel.X)
	if v == nil {
		return false
	}
	if rhs != nil && isZeroValueExpr(rhs) {
		if _, ok := tracked[v]; ok {
			hasWaitDelay[v] = false
		}
		return true
	}
	if isWaitDelayConditionallyAssigned(assign, body, parentMap) {
		return true
	}
	if _, ok := tracked[v]; ok {
		hasWaitDelay[v] = true
	}
	return true
}

func collectUnconditionalWaitDelayVars(pass *analysis.Pass, body *ast.BlockStmt, parentMap map[ast.Node]ast.Node) map[*types.Var]bool {
	out := make(map[*types.Var]bool)
	ast.Inspect(body, func(n ast.Node) bool {
		assign, ok := n.(*ast.AssignStmt)
		if !ok || isWaitDelayConditionallyAssigned(assign, body, parentMap) {
			return true
		}
		for idx, lhs := range assign.Lhs {
			sel, ok := stripParens(lhs).(*ast.SelectorExpr)
			if !ok || sel.Sel == nil || sel.Sel.Name != "WaitDelay" {
				continue
			}
			v := varFromIdentExpr(pass, sel.X)
			if v == nil {
				continue
			}
			if idx < len(assign.Rhs) && isZeroValueExpr(assign.Rhs[idx]) {
				delete(out, v)
				continue
			}
			out[v] = true
		}
		return true
	})
	return out
}

func isWaitDelayConditionallyAssigned(assign ast.Node, body *ast.BlockStmt, parentMap map[ast.Node]ast.Node) bool {
	child := assign
	for child != nil && child != body {
		parent := parentMap[child]
		switch parent.(type) {
		case *ast.IfStmt, *ast.CaseClause, *ast.CommClause, *ast.FuncLit:
			return true
		}
		child = parent
	}
	return false
}

func isExecCommandContextExpr(pass *analysis.Pass, expr ast.Expr) bool {
	call, ok := stripParens(expr).(*ast.CallExpr)
	return ok && isPackageFuncMatch(pass, call, "os/exec", func(name string) bool {
		return name == "CommandContext"
	})
}

func commandMethodCall(pass *analysis.Pass, call *ast.CallExpr) (*types.Var, string) {
	sel, ok := stripParens(call.Fun).(*ast.SelectorExpr)
	if !ok || sel.Sel == nil {
		return nil, ""
	}
	return varFromIdentExpr(pass, sel.X), sel.Sel.Name
}

func commandContextImmediateExecution(pass *analysis.Pass, call *ast.CallExpr) bool {
	sel, ok := stripParens(call.Fun).(*ast.SelectorExpr)
	if !ok || sel.Sel == nil || !commandExecutionMethods[sel.Sel.Name] {
		return false
	}
	return isExecCommandContextExpr(pass, sel.X)
}

func commandVarsReturnedInPreparedCommand(pass *analysis.Pass, expr ast.Expr) []*types.Var {
	lit, ok := stripParens(expr).(*ast.UnaryExpr)
	if ok && lit.Op == token.AND {
		expr = lit.X
	}
	composite, ok := stripParens(expr).(*ast.CompositeLit)
	if !ok {
		return nil
	}
	typeName := typeNameString(pass.TypesInfo.TypeOf(composite))
	if !strings.HasSuffix(typeName, ".PreparedCommand") && typeName != "PreparedCommand" {
		return nil
	}
	var out []*types.Var
	for _, elt := range composite.Elts {
		kv, ok := elt.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		key, ok := stripParens(kv.Key).(*ast.Ident)
		if !ok || key.Name != "Cmd" {
			continue
		}
		if v := varFromIdentExpr(pass, kv.Value); v != nil {
			out = append(out, v)
		}
	}
	return out
}

func commandVarsPassedToRunner(pass *analysis.Pass, call *ast.CallExpr) []*types.Var {
	if pass == nil || pass.TypesInfo == nil || call == nil {
		return nil
	}
	sig := signatureOfType(pass.TypesInfo.TypeOf(call.Fun))
	if sig == nil || !signatureReturnsError(sig) {
		return nil
	}
	params := sig.Params()
	var out []*types.Var
	for idx, arg := range call.Args {
		if idx >= params.Len() || !isExecCmdPointerType(params.At(idx).Type()) {
			continue
		}
		if v := varFromIdentExpr(pass, arg); v != nil {
			out = append(out, v)
		}
	}
	return out
}

func signatureOfType(t types.Type) *types.Signature {
	t = types.Unalias(t)
	if sig, ok := t.(*types.Signature); ok {
		return sig
	}
	named, ok := t.(*types.Named)
	if !ok {
		return nil
	}
	sig, _ := types.Unalias(named.Underlying()).(*types.Signature)
	return sig
}

func signatureReturnsError(sig *types.Signature) bool {
	if sig == nil || sig.Results() == nil {
		return false
	}
	for resultVar := range sig.Results().Variables() {
		if isErrorType(resultVar.Type()) {
			return true
		}
	}
	return false
}

func isExecCmdPointerType(t types.Type) bool {
	ptr, ok := types.Unalias(t).(*types.Pointer)
	if !ok {
		return false
	}
	named, ok := types.Unalias(ptr.Elem()).(*types.Named)
	if !ok || named.Obj() == nil || named.Obj().Pkg() == nil {
		return false
	}
	return named.Obj().Name() == "Cmd" && named.Obj().Pkg().Path() == "os/exec"
}

func repoPathParameterVars(pass *analysis.Pass, fn *ast.FuncDecl) map[*types.Var]bool {
	out := make(map[*types.Var]bool)
	pathValidator := isExportedPathValidatorName(fn.Name.Name)
	addFieldList := func(fields *ast.FieldList) {
		if fields == nil {
			return
		}
		for _, field := range fields.List {
			for _, name := range field.Names {
				obj := pass.TypesInfo.ObjectOf(name)
				v, ok := obj.(*types.Var)
				if !ok {
					continue
				}
				if isStrictRepoRelativePathType(pass, v.Type()) || (pathValidator && isRepoPathParamName(name.Name)) {
					out[v] = true
				}
			}
		}
	}
	addFieldList(fn.Recv)
	if fn.Type != nil {
		addFieldList(fn.Type.Params)
	}
	return out
}

func isExportedPathValidatorName(name string) bool {
	return strings.HasPrefix(name, "Validate") && strings.Contains(name, "Path")
}

func isRepoPathParamName(name string) bool {
	lower := strings.ToLower(name)
	if strings.Contains(lower, "base") || strings.Contains(lower, "root") || strings.Contains(lower, "dir") || strings.Contains(lower, "host") {
		return false
	}
	return strings.Contains(lower, "path") || strings.Contains(lower, "file") || strings.Contains(lower, "container")
}

func exprHasRepoPathProvenance(pass *analysis.Pass, expr ast.Expr, pathVars map[*types.Var]bool) bool {
	expr = stripParens(expr)
	if isStrictRepoRelativePathType(pass, pass.TypesInfo.TypeOf(expr)) {
		return true
	}
	if v := varFromIdentExpr(pass, expr); v != nil {
		return pathVars[v]
	}
	if call, ok := expr.(*ast.CallExpr); ok {
		if len(call.Args) == 1 {
			if tv, ok := pass.TypesInfo.Types[call.Fun]; ok && tv.IsType() {
				if basic, ok := types.Unalias(tv.Type).(*types.Basic); ok && basic.Kind() == types.String {
					return exprHasRepoPathProvenance(pass, call.Args[0], pathVars)
				}
			}
		}
		if isRepoPathPreservingCall(pass, call) {
			for _, arg := range call.Args {
				if exprHasRepoPathProvenance(pass, arg, pathVars) {
					return true
				}
			}
		}
	}
	return false
}

func isStrictRepoRelativePathType(pass *analysis.Pass, t types.Type) bool {
	typeName := cueFedTypeNameForType(pass, t)
	if typeName == nil {
		return false
	}
	switch typeName.Name() {
	case "ContainerfilePath", "DotenvFilePath", "ScriptContent", "SubdirectoryPath", "WorkDir":
		return true
	default:
		return false
	}
}

func isRepoPathPreservingCall(pass *analysis.Pass, call *ast.CallExpr) bool {
	if isCallToPathFilepathFunc(pass, call, "FromSlash") ||
		isCallToPathFilepathFunc(pass, call, "Clean") ||
		isCallToPathFilepathFunc(pass, call, "Join") ||
		isCallToPathFilepathFunc(pass, call, "Rel") ||
		isCallToPathFilepathFunc(pass, call, "Base") {
		return true
	}
	if isPackageFuncMatch(pass, call, "strings", func(name string) bool {
		switch name {
		case "TrimSpace", "TrimSuffix", "TrimPrefix", "Trim", "ReplaceAll":
			return true
		default:
			return false
		}
	}) {
		return true
	}
	return false
}

func isNativeFilepathClassifierCall(pass *analysis.Pass, call *ast.CallExpr) bool {
	return isCallToPathFilepathFunc(pass, call, "Clean") ||
		isCallToPathFilepathFunc(pass, call, "Join") ||
		isCallToPathFilepathFunc(pass, call, "Rel") ||
		isCallToPathFilepathFunc(pass, call, "Base")
}

func isStringsHasPrefixCall(pass *analysis.Pass, call *ast.CallExpr) bool {
	return isPackageFuncMatch(pass, call, "strings", func(name string) bool {
		return name == "HasPrefix"
	})
}

func isStringConstant(pass *analysis.Pass, expr ast.Expr, want string) bool {
	if pass == nil || pass.TypesInfo == nil || expr == nil {
		return false
	}
	tv, ok := pass.TypesInfo.Types[expr]
	return ok && tv.Value != nil && tv.Value.Kind() == constant.String && constant.StringVal(tv.Value) == want
}

func isVolumeMountSpecConversion(pass *analysis.Pass, call *ast.CallExpr) bool {
	tv, ok := pass.TypesInfo.Types[call.Fun]
	if !ok || !tv.IsType() {
		return false
	}
	return strings.HasSuffix(typeNameString(tv.Type), ".VolumeMountSpec") ||
		strings.HasSuffix(typeNameString(tv.Type), ".ContainerVolumeMountSpec")
}

func volumeSpecExprNeedsToSlash(pass *analysis.Pass, expr ast.Expr, knownVolumeCtx bool) bool {
	hostExpr, ok := hostPathOperandBeforeVolumeColon(pass, expr, knownVolumeCtx)
	return ok && !isFilepathToSlashCall(pass, hostExpr)
}

func hostPathOperandBeforeVolumeColon(pass *analysis.Pass, expr ast.Expr, knownVolumeCtx bool) (ast.Expr, bool) {
	parts := flattenStringConcat(expr)
	for idx, part := range parts {
		if !exprContainsVolumeColon(pass, part) {
			continue
		}
		if !knownVolumeCtx && !isLikelyContainerMountSuffix(pass, parts, idx) {
			continue
		}
		for prev := idx - 1; prev >= 0; prev-- {
			if isLikelyHostPathExpr(pass, parts[prev]) {
				return parts[prev], true
			}
		}
	}
	return nil, false
}

func isLikelyContainerMountSuffix(pass *analysis.Pass, parts []ast.Expr, colonIdx int) bool {
	if isStringConstantContainingSlashAfterColon(pass, parts[colonIdx]) {
		return true
	}
	for next := colonIdx + 1; next < len(parts); next++ {
		name := strings.ToLower(exprHintName(parts[next]) + typeNameString(pass.TypesInfo.TypeOf(parts[next])))
		if strings.Contains(name, "container") || strings.Contains(name, "mount") || strings.Contains(name, "target") || strings.Contains(name, "dest") {
			return true
		}
		if isStringConstantContainingPrefix(pass, parts[next], "/") {
			return true
		}
	}
	return false
}

func isStringConstantContainingSlashAfterColon(pass *analysis.Pass, expr ast.Expr) bool {
	tv, ok := pass.TypesInfo.Types[expr]
	return ok && tv.Value != nil && tv.Value.Kind() == constant.String && strings.Contains(constant.StringVal(tv.Value), ":/")
}

func isStringConstantContainingPrefix(pass *analysis.Pass, expr ast.Expr, prefix string) bool {
	tv, ok := pass.TypesInfo.Types[expr]
	return ok && tv.Value != nil && tv.Value.Kind() == constant.String && strings.HasPrefix(constant.StringVal(tv.Value), prefix)
}

func exprHintName(expr ast.Expr) string {
	switch e := stripParens(expr).(type) {
	case *ast.Ident:
		return e.Name
	case *ast.SelectorExpr:
		return e.Sel.Name
	case *ast.CallExpr:
		if len(e.Args) == 1 {
			return exprHintName(e.Args[0])
		}
	}
	return ""
}

func isFmtSprintfVolumeMount(pass *analysis.Pass, call *ast.CallExpr, knownVolumeCtx bool) bool {
	if len(call.Args) < 3 || !isPackageFuncMatch(pass, call, "fmt", func(name string) bool { return name == "Sprintf" }) {
		return false
	}
	tv, ok := pass.TypesInfo.Types[call.Args[0]]
	if !ok || tv.Value == nil || tv.Value.Kind() != constant.String {
		return false
	}
	formatStr := constant.StringVal(tv.Value)
	if !strings.Contains(formatStr, ":") {
		return false
	}
	hostArg := call.Args[1]
	if !isLikelyHostPathExpr(pass, hostArg) || isFilepathToSlashCall(pass, hostArg) {
		return false
	}
	if knownVolumeCtx || strings.Contains(formatStr, ":/") {
		return true
	}
	targetHint := strings.ToLower(exprHintName(call.Args[2]) + typeNameString(pass.TypesInfo.TypeOf(call.Args[2])))
	return strings.Contains(targetHint, "container") || strings.Contains(targetHint, "mount") || strings.Contains(targetHint, "dest")
}

func flattenStringConcat(expr ast.Expr) []ast.Expr {
	bin, ok := stripParens(expr).(*ast.BinaryExpr)
	if !ok || bin.Op != token.ADD {
		return []ast.Expr{expr}
	}
	out := flattenStringConcat(bin.X)
	out = append(out, flattenStringConcat(bin.Y)...)
	return out
}

func exprContainsVolumeColon(pass *analysis.Pass, expr ast.Expr) bool {
	if isStringConstant(pass, expr, ":") {
		return true
	}
	tv, ok := pass.TypesInfo.Types[expr]
	return ok && tv.Value != nil && tv.Value.Kind() == constant.String && strings.Contains(constant.StringVal(tv.Value), ":/")
}

func isLikelyHostPathExpr(pass *analysis.Pass, expr ast.Expr) bool {
	if isFilepathToSlashCall(pass, expr) {
		return true
	}
	expr = unwrapStringConversion(pass, expr)
	if cueFedTypeNameForType(pass, pass.TypesInfo.TypeOf(expr)) != nil {
		return true
	}
	if strings.Contains(typeNameString(pass.TypesInfo.TypeOf(expr)), "HostFilesystemPath") ||
		strings.Contains(typeNameString(pass.TypesInfo.TypeOf(expr)), "FilesystemPath") {
		return true
	}
	if sel, ok := stripParens(expr).(*ast.SelectorExpr); ok && sel.Sel != nil {
		return strings.Contains(sel.Sel.Name, "HostPath") || strings.Contains(sel.Sel.Name, "FilesystemPath")
	}
	return false
}

func isFilepathToSlashCall(pass *analysis.Pass, expr ast.Expr) bool {
	call, ok := stripParens(expr).(*ast.CallExpr)
	return ok && isCallToPathFilepathFunc(pass, call, "ToSlash")
}

func isVolumeMountFormatterFunc(fn *ast.FuncDecl) bool {
	if fn.Name.Name == "FormatVolumeMount" {
		return true
	}
	if fn.Name.Name != "String" || fn.Recv == nil || len(fn.Recv.List) != 1 {
		return false
	}
	return strings.Contains(typeNameStringFromExpr(fn.Recv.List[0].Type), "VolumeMount")
}

func isWriteStringHostPathCall(pass *analysis.Pass, call *ast.CallExpr) bool {
	sel, ok := stripParens(call.Fun).(*ast.SelectorExpr)
	if !ok || sel.Sel == nil || sel.Sel.Name != "WriteString" || len(call.Args) != 1 {
		return false
	}
	return isLikelyHostPathExpr(pass, call.Args[0]) && !isFilepathToSlashCall(pass, call.Args[0])
}

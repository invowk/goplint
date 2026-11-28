// SPDX-License-Identifier: MPL-2.0

package goplint

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"strings"

	"golang.org/x/tools/go/analysis"
)

// hasValidateAllDirective checks whether a type declaration has the
// //goplint:validate-all directive.
func hasValidateAllDirective(genDoc *ast.CommentGroup, specDoc *ast.CommentGroup) bool {
	return hasDirectiveKey(genDoc, specDoc, "validate-all")
}

func hasValidateAllDirectiveForType(
	pass *analysis.Pass,
	typeName string,
	genDoc *ast.CommentGroup,
	specDoc *ast.CommentGroup,
) bool {
	if hasValidateAllDirective(genDoc, specDoc) {
		return true
	}
	for _, file := range pass.Files {
		for _, declaration := range file.Decls {
			function, ok := declaration.(*ast.FuncDecl)
			if !ok || function.Recv == nil || function.Name.Name != validateMethodName || len(function.Recv.List) == 0 {
				continue
			}
			if receiverTypeName(function.Recv.List[0].Type) == typeName && hasMethodDirective(pass, function, "validate-all") {
				return true
			}
		}
	}
	return false
}

// inspectSuggestValidateAll reports structs that have Validate() and at least
// one field whose type also has Validate(), but are not annotated with
// //goplint:validate-all. This is an advisory mode to help identify candidates
// for the directive — it does not block CI.
func inspectSuggestValidateAll(
	pass *analysis.Pass,
	cfg *ExceptionConfig,
	bl *BaselineConfig,
) {
	pkgName := packageName(pass.Pkg)

	validatableTypes := buildValidatableStructs(pass)

	for _, file := range pass.Files {
		filePath := pass.Fset.Position(file.Pos()).Filename
		if isTestFile(pass, file.Pos()) || cfg.isExcludedPath(filePath) {
			continue
		}
		for _, decl := range file.Decls {
			gd, ok := decl.(*ast.GenDecl)
			if !ok || gd.Tok != token.TYPE {
				continue
			}
			for _, spec := range gd.Specs {
				ts, ok := spec.(*ast.TypeSpec)
				if !ok || ts.Assign.IsValid() {
					continue
				}
				if hasIgnoreDirective(gd.Doc, ts.Doc) || hasIgnoreDirective(nil, ts.Comment) {
					continue
				}
				st, ok := ts.Type.(*ast.StructType)
				if !ok || st.Fields == nil {
					continue
				}

				// Skip if already annotated.
				if hasValidateAllDirectiveForType(pass, ts.Name.Name, gd.Doc, ts.Doc) {
					continue
				}

				// Skip if the struct itself doesn't have Validate().
				if !validatableTypes[ts.Name.Name] {
					continue
				}

				// Count fields whose types have Validate().
				validatableFieldCount := 0
				for _, field := range st.Fields.List {
					fieldType := pass.TypesInfo.TypeOf(field.Type)
					if fieldType == nil {
						continue
					}
					named := resolveNamedType(fieldType)
					if named != nil && hasValidateMethod(named) {
						if len(field.Names) > 0 {
							validatableFieldCount += len(field.Names)
						} else {
							validatableFieldCount++
						}
					}
				}

				if validatableFieldCount == 0 {
					continue
				}

				qualName := fmt.Sprintf("%s.%s", pkgName, ts.Name.Name)
				excKey := qualName + ".suggest-validate-all"
				if cfg.isExcepted(excKey) {
					continue
				}

				msg := fmt.Sprintf(
					"struct %s has Validate() and %d validatable field(s) but no //goplint:validate-all directive",
					qualName, validatableFieldCount)
				findingID := PackageScopedFindingID(pass, CategorySuggestValidateAll, qualName)
				if bl.ContainsFinding(CategorySuggestValidateAll, findingID, msg) {
					continue
				}

				reportDiagnostic(pass, ts.Name.Pos(), CategorySuggestValidateAll, findingID, msg)
			}
		}
	}
}

// collectValidatableFieldKeys collects field names (or embedded type names)
// whose types have Validate() or validatable elements (slice/map with
// Validate() element type), skipping fields with //goplint:no-delegate.
func collectValidatableFieldKeys(pass *analysis.Pass, st *ast.StructType) []string {
	var keys []string
	for _, field := range st.Fields.List {
		fieldType := pass.TypesInfo.TypeOf(field.Type)
		if fieldType == nil {
			continue
		}
		if !hasValidateMethod(fieldType) && !hasValidatableElements(fieldType) {
			continue
		}
		if hasNoDelegateDirective(field.Doc, field.Comment) {
			continue
		}
		if len(field.Names) > 0 {
			for _, name := range field.Names {
				keys = append(keys, name.Name)
			}
		} else {
			// Anonymous embedded field — use the type name as the key.
			if embName := embeddedFieldTypeName(field.Type); embName != "" {
				keys = append(keys, embName)
			}
		}
	}
	return keys
}

// reportIncompleteDelegation checks which validatable fields are delegated in
// the struct's Validate() method and reports any that are missing.
func reportIncompleteDelegation(
	pass *analysis.Pass,
	structName string,
	structPos token.Pos,
	validatableKeys []string,
	cfg *ExceptionConfig,
	bl *BaselineConfig,
) {
	pkgName := packageName(pass.Pkg)
	qualName := fmt.Sprintf("%s.%s", pkgName, structName)
	calledFields := findDelegatedFields(pass, structName)
	for _, fieldName := range validatableKeys {
		if calledFields[fieldName] {
			continue
		}

		excKey := fmt.Sprintf("%s.%s.validate-delegation", qualName, fieldName)
		if cfg.isExcepted(excKey) {
			continue
		}

		msg := fmt.Sprintf(
			"%s.Validate() does not delegate to field %s which has Validate()",
			qualName, fieldName)
		findingID := PackageScopedFindingID(pass, CategoryIncompleteValidateDelegation, qualName, fieldName)
		if bl.ContainsFinding(CategoryIncompleteValidateDelegation, findingID, msg) {
			continue
		}

		reportDiagnostic(pass, structPos, CategoryIncompleteValidateDelegation, findingID, msg)
	}
}

// inspectValidateDelegationAll is the universal version of
// inspectValidateDelegation. It checks ALL structs (not just those with
// //goplint:validate-all) for two conditions:
//
//  1. Struct has validatable fields but no Validate() method -> reports
//     missing-struct-validate-fields.
//  2. Struct has Validate() and validatable fields but does not delegate
//     to all of them -> reports incomplete-validate-delegation.
//
// Error-type structs (name ending in "Error" or implementing the error
// interface) are excluded, consistent with --check-constructors and
// --check-struct-validate.
func inspectValidateDelegationAll(pass *analysis.Pass, cfg *ExceptionConfig, bl *BaselineConfig) {
	pkgName := packageName(pass.Pkg)

	// Build the set of type names with Validate() in this package.
	validatableTypes := buildValidatableStructs(pass)

	for _, file := range pass.Files {
		filePath := pass.Fset.Position(file.Pos()).Filename
		if isTestFile(pass, file.Pos()) || cfg.isExcludedPath(filePath) {
			continue
		}
		for _, decl := range file.Decls {
			gd, ok := decl.(*ast.GenDecl)
			if !ok || gd.Tok != token.TYPE {
				continue
			}
			for _, spec := range gd.Specs {
				ts, ok := spec.(*ast.TypeSpec)
				if !ok || ts.Assign.IsValid() {
					continue
				}
				if hasIgnoreDirective(gd.Doc, ts.Doc) || hasIgnoreDirective(nil, ts.Comment) {
					continue
				}
				st, ok := ts.Type.(*ast.StructType)
				if !ok || st.Fields == nil {
					continue
				}
				structName := ts.Name.Name

				// Skip structs with //goplint:validate-all — those are handled
				// by the opt-in --check-validate-delegation mode. This avoids
				// duplicate findings when both modes are active.
				if hasValidateAllDirectiveForType(pass, ts.Name.Name, gd.Doc, ts.Doc) {
					continue
				}

				// Skip error types — they typically don't need Validate().
				if isErrorStructByAST(pass, structName) {
					continue
				}

				validatableKeys := collectValidatableFieldKeys(pass, st)
				if len(validatableKeys) == 0 {
					continue
				}

				qualName := fmt.Sprintf("%s.%s", pkgName, structName)

				// Sub-case 1: struct has validatable fields but no Validate() at all.
				if !validatableTypes[structName] {
					excKey := qualName + ".struct-validate-fields"
					if cfg.isExcepted(excKey) {
						continue
					}

					msg := fmt.Sprintf(
						"struct %s has %d validatable field(s) but no Validate() method",
						qualName, len(validatableKeys))
					findingID := PackageScopedFindingID(pass, CategoryMissingStructValidateFields, qualName)
					if bl.ContainsFinding(CategoryMissingStructValidateFields, findingID, msg) {
						continue
					}

					reportDiagnostic(pass, ts.Name.Pos(), CategoryMissingStructValidateFields, findingID, msg)
					continue
				}

				// Sub-case 2: struct has Validate() — check delegation completeness.
				reportIncompleteDelegation(pass, structName, ts.Name.Pos(), validatableKeys, cfg, bl)
			}
		}
	}
}

// isErrorStructByAST reports whether the given struct name represents an error
// type. Uses both naming convention (suffix "Error") and method set checking
// (has an Error() string method) via the type checker. Consistent with the
// error-type exclusion in reportMissingConstructors and reportMissingStructValidate.
func isErrorStructByAST(pass *analysis.Pass, structName string) bool {
	if strings.HasSuffix(structName, "Error") {
		return true
	}
	obj := pass.Pkg.Scope().Lookup(structName)
	if obj == nil {
		return false
	}
	// Unalias before Named assertion — required for Go 1.22+ type aliases.
	named, ok := types.Unalias(obj.Type()).(*types.Named)
	if !ok {
		return false
	}
	// Check pointer receiver method set (superset of value receiver).
	mset := types.NewMethodSet(types.NewPointer(named))
	for method := range mset.Methods() {
		if method.Obj().Name() != "Error" {
			continue
		}
		sig, sigOK := method.Obj().Type().(*types.Signature)
		if !sigOK {
			continue
		}
		if sig.Params().Len() == 0 && sig.Results().Len() == 1 {
			if isStringType(sig.Results().At(0).Type()) {
				return true
			}
		}
	}
	return false
}

// resolveNamedType dereferences pointers and aliases to find the underlying
// *types.Named type. Returns nil if the type is not a named type.
func resolveNamedType(t types.Type) *types.Named {
	return unwrapNamedType(t, true)
}

func isAllowedDelegationEval(
	pass *analysis.Pass,
	node ast.Node,
	targetExpr ast.Expr,
	recvVarName string,
	parentMap map[ast.Node]ast.Node,
	allowLoopBody bool,
) bool {
	if node == nil || parentMap == nil {
		return false
	}
	child := node
	for {
		parent := parentMap[child]
		if parent == nil {
			return true
		}
		switch p := parent.(type) {
		case *ast.IfStmt:
			switch {
			case p.Init != nil && isDescendantOrSelf(child, p.Init, parentMap):
				// IfStmt.Init always executes when the enclosing IfStmt is reached;
				// continue checking ancestors above this IfStmt.
			case child == p.Cond:
				// Condition root always evaluates before branching; continue above.
			case isDelegationBranchGuardMatch(pass, p, child, targetExpr, recvVarName, parentMap):
				// Guarded branch proves target non-nil/non-zero or receiver non-nil.
			default:
				return false
			}
		case *ast.BinaryExpr:
			if (p.Op == token.LAND || p.Op == token.LOR) && child == p.Y {
				if p.Op != token.LAND || !isDelegationGuardExprMatch(pass, p.X, targetExpr, recvVarName) {
					return false
				}
			}
		case *ast.CaseClause, *ast.CommClause, *ast.FuncLit:
			return false
		case *ast.RangeStmt:
			if !allowLoopBody || child != p.Body {
				return false
			}
		case *ast.ForStmt:
			if !allowLoopBody || child != p.Body {
				return false
			}
		}
		child = parent
	}
}

func isDelegationBranchGuardMatch(
	pass *analysis.Pass,
	ifStmt *ast.IfStmt,
	branchChild ast.Node,
	targetExpr ast.Expr,
	recvVarName string,
	parentMap map[ast.Node]ast.Node,
) bool {
	if pass == nil || ifStmt == nil || targetExpr == nil {
		return false
	}
	if isDescendantOrSelf(branchChild, ifStmt.Body, parentMap) {
		return isDelegationGuardExprMatch(pass, ifStmt.Cond, targetExpr, recvVarName)
	}
	if ifStmt.Else != nil && isDescendantOrSelf(branchChild, ifStmt.Else, parentMap) {
		targetKey := targetKeyForExpr(pass, targetExpr)
		if targetKey != "" {
			_, elseNonZero, hasGuard := branchValueGuardForTarget(pass, ifStmt.Cond, targetKey)
			if hasGuard && elseNonZero {
				return true
			}
		}
		if recvKey := receiverGuardTargetKey(pass, ifStmt.Cond, recvVarName); recvKey != "" {
			_, elseNonZero, hasGuard := branchValueGuardForTarget(pass, ifStmt.Cond, recvKey)
			if hasGuard && elseNonZero {
				return true
			}
		}
	}
	return false
}

func isDelegationGuardExprMatch(pass *analysis.Pass, cond ast.Expr, targetExpr ast.Expr, recvVarName string) bool {
	if pass == nil || cond == nil || targetExpr == nil {
		return false
	}
	if bin, ok := stripParens(cond).(*ast.BinaryExpr); ok && bin.Op == token.LAND {
		return isDelegationGuardExprMatch(pass, bin.X, targetExpr, recvVarName) ||
			isDelegationGuardExprMatch(pass, bin.Y, targetExpr, recvVarName)
	}
	if targetKey := targetKeyForExpr(pass, targetExpr); targetKey != "" {
		if bodyNonZero, _, hasGuard := branchValueGuardForTarget(pass, cond, targetKey); hasGuard && bodyNonZero {
			return true
		}
	}
	if recvKey := receiverGuardTargetKey(pass, cond, recvVarName); recvKey != "" {
		if bodyNonZero, _, hasGuard := branchValueGuardForTarget(pass, cond, recvKey); hasGuard && bodyNonZero {
			return true
		}
	}
	return false
}

func receiverGuardTargetKey(pass *analysis.Pass, cond ast.Expr, recvVarName string) string {
	if pass == nil || cond == nil || recvVarName == "" {
		return ""
	}
	var key string
	ast.Inspect(cond, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok && id.Name == recvVarName {
			if k := targetKeyForExpr(pass, id); k != "" {
				key = k
				return false
			}
		}
		return true
	})
	return key
}

func collectIndexedOrRangeLoopDelegations(
	pass *analysis.Pass,
	body *ast.BlockStmt,
	recvVarName string,
	parentMap map[ast.Node]ast.Node,
	out map[string]bool,
) {
	if body == nil || recvVarName == "" {
		return
	}
	ast.Inspect(body, func(n ast.Node) bool {
		switch stmt := n.(type) {
		case *ast.RangeStmt:
			if isConditionallyEvaluated(stmt, parentMap) {
				return true
			}
			fieldName := receiverFieldNameExpr(stmt.X, recvVarName)
			if fieldName == "" {
				return true
			}
			valueVar := identNameOrEmpty(stmt.Value)
			keyVar := identNameOrEmpty(stmt.Key)
			collectLoopBodyFieldDelegations(pass, stmt.Body, recvVarName, fieldName, keyVar, valueVar, out)
		case *ast.ForStmt:
			if isConditionallyEvaluated(stmt, parentMap) {
				return true
			}
			keyVar, fieldName := cStyleLenLoopTarget(stmt, recvVarName)
			if keyVar == "" || fieldName == "" {
				return true
			}
			collectLoopBodyFieldDelegations(pass, stmt.Body, recvVarName, fieldName, keyVar, "", out)
		}
		return true
	})
}

func collectLoopBodyFieldDelegations(
	pass *analysis.Pass,
	loopBody *ast.BlockStmt,
	recvVarName, fieldName, keyVar, valueVar string,
	out map[string]bool,
) {
	if loopBody == nil {
		return
	}
	loopParents := buildParentMap(loopBody)
	aliasVars := make(map[string]bool)
	if valueVar != "" && valueVar != "_" {
		aliasVars[valueVar] = true
	}
	if keyVar != "" && keyVar != "_" {
		for _, stmt := range loopBody.List {
			assign, ok := stmt.(*ast.AssignStmt)
			if !ok {
				continue
			}
			for i, rhs := range assign.Rhs {
				if i < len(assign.Lhs) && isIndexedReceiverField(rhs, recvVarName, fieldName, keyVar) {
					if alias := identNameOrEmpty(assign.Lhs[i]); alias != "" && alias != "_" {
						aliasVars[alias] = true
					}
				}
			}
		}
	}

	ast.Inspect(loopBody, func(inner ast.Node) bool {
		call, ok := inner.(*ast.CallExpr)
		if !ok {
			return true
		}
		callSel, ok := stripParens(call.Fun).(*ast.SelectorExpr)
		if !ok || callSel.Sel.Name != validateMethodName {
			return true
		}
		if !isAllowedDelegationEval(pass, call, callSel.X, recvVarName, loopParents, true) {
			return true
		}
		if vi, ok := stripParens(callSel.X).(*ast.Ident); ok && aliasVars[vi.Name] {
			out[fieldName] = true
			return true
		}
		if keyVar != "" && isIndexedReceiverField(callSel.X, recvVarName, fieldName, keyVar) {
			out[fieldName] = true
		}
		return true
	})
}

func receiverFieldNameExpr(expr ast.Expr, recvVarName string) string {
	sel, ok := stripParens(expr).(*ast.SelectorExpr)
	if !ok {
		return ""
	}
	ident, ok := stripParens(sel.X).(*ast.Ident)
	if !ok || ident.Name != recvVarName {
		return ""
	}
	return sel.Sel.Name
}

func identNameOrEmpty(expr ast.Expr) string {
	if ident, ok := stripParens(expr).(*ast.Ident); ok {
		return ident.Name
	}
	return ""
}

func isIndexedReceiverField(expr ast.Expr, recvVarName, fieldName, keyVar string) bool {
	indexExpr, ok := stripParens(expr).(*ast.IndexExpr)
	if !ok {
		return false
	}
	if receiverFieldNameExpr(indexExpr.X, recvVarName) != fieldName {
		return false
	}
	return identNameOrEmpty(indexExpr.Index) == keyVar
}

func cStyleLenLoopTarget(stmt *ast.ForStmt, recvVarName string) (keyVar, fieldName string) {
	if stmt == nil || stmt.Cond == nil {
		return "", ""
	}
	bin, ok := stripParens(stmt.Cond).(*ast.BinaryExpr)
	if !ok || bin.Op != token.LSS {
		return "", ""
	}
	keyVar = identNameOrEmpty(bin.X)
	if keyVar == "" {
		return "", ""
	}
	lenCall, ok := stripParens(bin.Y).(*ast.CallExpr)
	if !ok || len(lenCall.Args) != 1 || identNameOrEmpty(lenCall.Fun) != "len" {
		return "", ""
	}
	fieldName = receiverFieldNameExpr(lenCall.Args[0], recvVarName)
	if fieldName == "" {
		return "", ""
	}
	return keyVar, fieldName
}

func markPromotedEmbeddedDelegations(pass *analysis.Pass, structName string, called map[string]bool) {
	if pass == nil || pass.Pkg == nil || hasExplicitStructMethodDecl(pass, structName, validateMethodName) {
		return
	}
	obj := pass.Pkg.Scope().Lookup(structName)
	if obj == nil {
		return
	}
	named := unwrapNamedType(obj.Type(), false)
	if named == nil {
		return
	}
	st, ok := named.Underlying().(*types.Struct)
	if !ok {
		return
	}
	var promotedSel *types.Selection
	for _, mset := range []*types.MethodSet{types.NewMethodSet(named), types.NewMethodSet(types.NewPointer(named))} {
		if sel := mset.Lookup(pass.Pkg, validateMethodName); sel != nil {
			promotedSel = sel
			break
		}
	}
	if promotedSel == nil {
		return
	}
	for field := range st.Fields() {
		if !field.Embedded() {
			continue
		}
		ft := unwrapNamedType(field.Type(), true)
		if ft == nil {
			continue
		}
		for _, mset := range []*types.MethodSet{types.NewMethodSet(ft), types.NewMethodSet(types.NewPointer(ft))} {
			if sel := mset.Lookup(pass.Pkg, validateMethodName); sel != nil && sel.Obj() == promotedSel.Obj() {
				called[ft.Obj().Name()] = true
				break
			}
		}
	}
}

func hasExplicitStructMethodDecl(pass *analysis.Pass, typeName, methodName string) bool {
	for _, file := range pass.Files {
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Recv == nil || len(fn.Recv.List) == 0 {
				continue
			}
			if receiverTypeName(fn.Recv.List[0].Type) == typeName && fn.Name.Name == methodName {
				return true
			}
		}
	}
	return false
}

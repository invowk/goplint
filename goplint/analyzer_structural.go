// SPDX-License-Identifier: MPL-2.0

package goplint

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"slices"
	"strings"
	"unicode"

	"golang.org/x/tools/go/analysis"
)

// funcOptionsParamThreshold is the maximum number of non-option parameters
// a constructor should have before the functional options pattern is
// suggested. Constructors with more than this many params are flagged.
const funcOptionsParamThreshold = 3

// --- Phase 1: Collectors ---

// collectOptionTypes identifies named func types that follow the functional
// options pattern: type XxxOption func(*Xxx). For each such type, it records
// the option type name → target struct name mapping.
func collectOptionTypes(pass *analysis.Pass, node *ast.GenDecl, out map[string]string) {
	if node.Tok != token.TYPE {
		return
	}

	for _, spec := range node.Specs {
		ts, ok := spec.(*ast.TypeSpec)
		if !ok {
			continue
		}

		// Skip type aliases — they inherit the aliased type's identity.
		if ts.Assign.IsValid() {
			continue
		}

		// Only care about func types at the AST level.
		if _, isFuncType := ts.Type.(*ast.FuncType); !isFuncType {
			continue
		}

		// Use the type checker to resolve the underlying signature and
		// check if it matches the func(*Struct) option pattern.
		obj := pass.TypesInfo.Defs[ts.Name]
		if obj == nil {
			continue
		}

		targetName, ok := isOptionFuncType(obj.Type())
		if !ok {
			continue
		}

		out[ts.Name.Name] = targetName
	}
}

// trackConstructorDetails records constructor functions (NewXxx) with their
// return type, parameter count, and whether they accept variadic options.
// This replaces the simpler trackConstructors when structural checks are active.
func trackConstructorDetails(pass *analysis.Pass, fn *ast.FuncDecl, seen map[string]*constructorFuncInfo) {
	if fn.Recv != nil {
		return // methods are not constructors
	}
	name := fn.Name.Name
	if !strings.HasPrefix(name, "New") || len(name) <= 3 {
		return
	}

	info := &constructorFuncInfo{
		pos: fn.Name.Pos(),
	}

	// Resolve return type name, detect interface returns, and check for
	// error return (last return type is error).
	if fn.Type.Results != nil {
		info.returnTypeName = resolveReturnTypeName(pass, fn.Type.Results)
		if obj := pass.TypesInfo.Defs[fn.Name]; obj != nil {
			if sig, ok := obj.Type().(*types.Signature); ok && sig.Results() != nil {
				for resultVar := range sig.Results().Variables() {
					if isErrorType(resultVar.Type()) {
						continue
					}
					info.returnTypeKey = typeIdentityKey(resultVar.Type())
					break
				}
			}
		}
		info.returnsInterface = returnsInterface(pass, fn.Type.Results)
		info.returnsError = constructorReturnsError(pass, fn.Type.Results)
	}

	// Count parameters and detect variadic option pattern.
	if fn.Type.Params != nil {
		info.paramCount = countParams(fn.Type.Params)

		// Check if the last parameter is a variadic option type.
		if info.paramCount > 0 {
			lastField := fn.Type.Params.List[len(fn.Type.Params.List)-1]
			if ellipsis, isEllipsis := lastField.Type.(*ast.Ellipsis); isEllipsis {
				elemType := pass.TypesInfo.TypeOf(ellipsis.Elt)
				if elemType != nil {
					if targetName, ok := isOptionFuncType(elemType); ok {
						info.hasVariadicOpt = true
						info.variadicOptionTarget = targetName
						if named, isNamed := types.Unalias(elemType).(*types.Named); isNamed {
							info.variadicOptionTypeName = named.Obj().Name()
						}
						// Subtract the variadic option param from the count.
						// countParams counts each name in a field, but variadic
						// is typically unnamed or has one name.
						names := len(lastField.Names)
						if names == 0 {
							names = 1
						}
						info.paramCount -= names
					}
				}
			}
		}
	}

	seen[name] = info
}

// constructorReturnsError checks if the last return type in a constructor's
// result list is the error interface. Constructors for validatable types
// should return (T, error) so Validate() failures can propagate.
func constructorReturnsError(pass *analysis.Pass, results *ast.FieldList) bool {
	if results == nil || len(results.List) == 0 {
		return false
	}
	lastField := results.List[len(results.List)-1]
	resolved := pass.TypesInfo.TypeOf(lastField.Type)
	if resolved == nil {
		return false
	}
	return isErrorType(resolved)
}

// inspectConstructorReturnError checks whether NewXxx() constructors for
// types with Validate() include error in their return signature. If the
// constructed type has Validate(), the constructor should return (T, error)
// so validation failures can be surfaced to the caller.
//
// Types annotated with //goplint:constant-only are exempt — their values
// only come from compile-time constants, so Validate() never fails.
//
// Supports both same-package and cross-package return types. Same-package
// types are checked via buildValidatableStructs (fast path); cross-package
// types are resolved via the type checker using resolveReturnTypeValidateInfo.
func inspectConstructorReturnError(
	pass *analysis.Pass,
	ctors map[string]*constructorFuncInfo,
	constantOnlyTypes map[string]bool,
	cfg *ExceptionConfig,
	bl *BaselineConfig,
) {
	pkgName := packageName(pass.Pkg)

	// Walk file decls to resolve constructor return type and Validate() method.
	for _, file := range pass.Files {
		if isTestFile(pass, file.Pos()) {
			continue
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Recv != nil || fn.Body == nil {
				continue
			}
			if hasIgnoreDirective(fn.Doc, nil) {
				continue
			}

			name := fn.Name.Name
			if !strings.HasPrefix(name, "New") || len(name) <= 3 {
				continue
			}

			ctorInfo, exists := ctors[name]
			if !exists {
				continue
			}

			// Skip constructors returning interfaces.
			if ctorInfo.returnsInterface {
				continue
			}

			returnType := ctorInfo.returnTypeName
			if returnType == "" {
				continue
			}
			retInfo := resolveReturnTypeValidateInfo(pass, fn)
			if !retInfo.HasValidate {
				continue
			}
			returnTypeKey := retInfo.TypeKey
			if returnTypeKey == "" {
				returnTypeKey = pass.Pkg.Path() + "." + returnType
			}
			returnTypePkg := retInfo.TypePkgName
			if returnTypePkg == "" {
				returnTypePkg = pkgName
			}

			// Skip types annotated with //goplint:constant-only.
			if constantOnlyTypes[returnTypeKey] {
				continue
			}

			// Check if the constructor already returns error.
			if ctorInfo.returnsError {
				continue
			}

			qualName := fmt.Sprintf("%s.%s", pkgName, name)
			excKey := qualName + ".constructor-return-error"
			if cfg.isExcepted(excKey) {
				continue
			}

			msg := fmt.Sprintf(
				"constructor %s returns %s.%s which has Validate() but constructor does not return error",
				qualName, returnTypePkg, returnType)
			findingID := PackageScopedFindingID(pass, CategoryMissingConstructorErrorReturn, qualName, returnType)
			if bl.ContainsFinding(CategoryMissingConstructorErrorReturn, findingID, msg) {
				continue
			}

			reportDiagnostic(pass, ctorInfo.pos, CategoryMissingConstructorErrorReturn, findingID, msg)
		}
	}
}

// countParams counts the total number of parameters in a field list,
// accounting for multi-name fields like (a, b int) counting as 2.
func countParams(fields *ast.FieldList) int {
	count := 0
	for _, field := range fields.List {
		if len(field.Names) == 0 {
			count++ // unnamed param
		} else {
			count += len(field.Names)
		}
	}
	return count
}

// withFuncInfo records a WithXxx option function with its resolved
// parameter type for type verification.
type withFuncInfo struct {
	name       string     // function name (e.g., "WithHost")
	paramType  types.Type // resolved type of the first non-option parameter, nil if none
	paramCount int        // total parameter count
	typeParams *types.TypeParamList
}

// trackWithFunctions records free functions named WithXxx that return a
// known option type, mapping them to their target struct.
func trackWithFunctions(pass *analysis.Pass, fn *ast.FuncDecl, optionTypes map[string]string, out map[string][]withFuncInfo) {
	if fn.Recv != nil {
		return // methods are not option functions
	}

	name := fn.Name.Name
	if !strings.HasPrefix(name, "With") || len(name) <= 4 {
		return
	}

	// Must have exactly one return type.
	if fn.Type.Results == nil || len(fn.Type.Results.List) != 1 {
		return
	}

	retType := pass.TypesInfo.TypeOf(fn.Type.Results.List[0].Type)
	if retType == nil {
		return
	}

	// Resolve aliases so type aliases to option types are recognized.
	retType = types.Unalias(retType)

	// Check if return type is a known option type.
	retTypeName := ""
	if named, ok := retType.(*types.Named); ok {
		retTypeName = named.Obj().Name()
	}
	if retTypeName == "" {
		return
	}

	targetStruct, isOption := optionTypes[retTypeName]
	if !isOption {
		return
	}

	// Resolve parameter shape for signature and type verification.
	paramCount := countParams(fn.Type.Params)

	// Resolve the first parameter type and generic type parameters for type verification.
	var paramType types.Type
	if fn.Type.Params != nil && len(fn.Type.Params.List) > 0 {
		paramType = pass.TypesInfo.TypeOf(fn.Type.Params.List[0].Type)
	}
	var typeParams *types.TypeParamList
	if obj := pass.TypesInfo.Defs[fn.Name]; obj != nil {
		if sig, ok := obj.Type().(*types.Signature); ok {
			typeParams = sig.TypeParams()
		}
	}

	out[targetStruct] = append(out[targetStruct], withFuncInfo{
		name:       name,
		paramType:  paramType,
		paramCount: paramCount,
		typeParams: typeParams,
	})
}

// collectExportedStructsWithFields extends the basic struct collection to
// also record field metadata (name, visibility, position) for immutability
// and functional options analysis.
func collectExportedStructsWithFields(pass *analysis.Pass, node *ast.GenDecl, out *[]exportedStructInfo) {
	if node.Tok != token.TYPE {
		return
	}

	for _, spec := range node.Specs {
		ts, ok := spec.(*ast.TypeSpec)
		if !ok {
			continue
		}
		if hasIgnoreDirective(node.Doc, ts.Doc) || hasIgnoreDirective(nil, ts.Comment) {
			continue
		}

		// Skip type aliases (e.g., type Alias = struct{ ... }) since Go
		// does not permit methods or distinct constructors on them.
		if ts.Assign.IsValid() {
			continue
		}

		st, ok := ts.Type.(*ast.StructType)
		if !ok {
			continue
		}

		// Only exported structs.
		if !ts.Name.IsExported() {
			continue
		}

		typeKey := ""
		if obj := pass.TypesInfo.Defs[ts.Name]; obj != nil {
			typeKey = typeIdentityKey(obj.Type())
		}
		info := exportedStructInfo{
			name:    ts.Name.Name,
			pos:     ts.Name.Pos(),
			typeKey: typeKey,
			mutable: hasMutableDirective(node.Doc, ts.Doc) || hasDirectiveKey(nil, ts.Comment, "mutable"),
		}

		// Collect field metadata for structural checks.
		for _, field := range st.Fields.List {
			if hasIgnoreDirective(field.Doc, field.Comment) {
				continue
			}
			isInternal := hasInternalDirective(field.Doc, field.Comment)
			for _, fieldName := range field.Names {
				info.fields = append(info.fields, structFieldMeta{
					name:     fieldName.Name,
					exported: fieldName.IsExported(),
					internal: isInternal,
					pos:      fieldName.Pos(),
				})
			}
			// Skip embedded/anonymous fields — they don't need WithXxx
			// functions and are not individually mutable.
		}

		*out = append(*out, info)
	}
}

// --- Phase 2: Reporters ---

// reportWrongConstructorSig reports constructors whose return type does not
// match the struct they are supposed to construct. Uses exact match for
// the primary constructor (NewXxx) plus prefix match for variants.
// For variants, disambiguation prefers a likely alternate target when the
// constructor name also starts with "New"+returnedType (for example,
// NewFooBar returning FooBar should not be flagged against Foo).
func reportWrongConstructorSig(pass *analysis.Pass, structs []exportedStructInfo, ctors map[string]*constructorFuncInfo, cfg *ExceptionConfig, bl *BaselineConfig) {
	pkgName := packageName(pass.Pkg)

	for _, s := range structs {
		qualName := fmt.Sprintf("%s.%s", pkgName, s.name)
		if cfg.isExcepted(qualName + ".constructor-sig") {
			continue
		}

		// Check all constructors matching this struct by prefix.
		prefix := "New" + s.name
		for ctorName, ctorInfo := range ctors {
			if !strings.HasPrefix(ctorName, prefix) {
				continue
			}

			// For variant constructors (name longer than "New" + structName),
			// disambiguate likely alternate targets by returned type.
			isExact := ctorName == prefix
			returnMatchesStruct := ctorInfo.returnTypeName == s.name
			if s.typeKey != "" && ctorInfo.returnTypeKey != "" {
				returnMatchesStruct = sameStructTypeIdentity(s.typeKey, ctorInfo.returnTypeKey)
			}
			if !isExact && ctorInfo.returnTypeName != "" && !returnMatchesStruct && !ctorInfo.returnsInterface {
				candidatePrefix := "New" + ctorInfo.returnTypeName
				if strings.HasPrefix(ctorName, candidatePrefix) {
					continue
				}
				remainder := strings.TrimPrefix(ctorName, prefix)
				if isNamedTargetStructInPackage(structs, ctorInfo.returnTypeKey, ctorInfo.returnTypeName) &&
					hasReturnTypeSegment(remainder, ctorInfo.returnTypeName) {
					continue
				}
			}

			// Interface returns are valid factory patterns — skip the check.
			if ctorInfo.returnsInterface {
				continue
			}

			var msg string
			switch {
			case ctorInfo.returnTypeName == "":
				msg = fmt.Sprintf("constructor %s() for %s has no return type", ctorName, qualName)
			case returnMatchesStruct:
				continue // correct return type
			default:
				msg = fmt.Sprintf("constructor %s() for %s returns %s, expected %s",
					ctorName, qualName, ctorInfo.returnTypeName, s.name)
			}

			findingID := PackageScopedFindingID(pass, CategoryWrongConstructorSig, qualName, ctorName)
			if bl.ContainsFinding(CategoryWrongConstructorSig, findingID, msg) {
				continue
			}

			reportDiagnostic(pass, ctorInfo.pos, CategoryWrongConstructorSig, findingID, msg)
		}
	}
}

func isNamedTargetStructInPackage(structs []exportedStructInfo, returnTypeKey, returnTypeName string) bool {
	for _, st := range structs {
		if st.typeKey != "" && returnTypeKey != "" {
			if sameStructTypeIdentity(st.typeKey, returnTypeKey) {
				return true
			}
			continue
		}
		if st.name == returnTypeName {
			return true
		}
	}
	return false
}

func hasReturnTypeSegment(remainder, returnTypeName string) bool {
	if remainder == "" || returnTypeName == "" || !strings.HasPrefix(remainder, returnTypeName) {
		return false
	}
	if len(remainder) == len(returnTypeName) {
		return true
	}
	nextRune := rune(remainder[len(returnTypeName)])
	return unicode.IsUpper(nextRune) || unicode.IsDigit(nextRune)
}

// reportMissingFuncOptions reports both:
//   - structs with constructors having too many parameters (should use options)
//   - structs with option types that have incomplete functional options wiring
func reportMissingFuncOptions(
	pass *analysis.Pass,
	structs []exportedStructInfo,
	ctors map[string]*constructorFuncInfo,
	optionTypes map[string]string,
	withFuncs map[string][]withFuncInfo,
	cfg *ExceptionConfig,
	bl *BaselineConfig,
) {
	pkgName := packageName(pass.Pkg)

	// Build reverse lookup: structName → option type names.
	structOptionTypes := make(map[string][]string) // structName → []optionTypeName
	for optName, structName := range optionTypes {
		structOptionTypes[structName] = append(structOptionTypes[structName], optName)
	}

	for _, s := range structs {
		// Prefer the exact NewXxx constructor for param-count analysis.
		// Fall back to prefix match for existence checks.
		ctorName := "New" + s.name
		exactCtor := ctors[ctorName]
		anyCtor := findConstructorForStruct(s, ctors)

		qualName := fmt.Sprintf("%s.%s", pkgName, s.name)
		if cfg.isExcepted(qualName + ".func-options") {
			continue
		}

		optTypeNames := structOptionTypes[s.name]
		hasOptType := len(optTypeNames) > 0
		optTypeName := canonicalOptionTypeName(optTypeNames)

		// Sub-check A: Detection — too many non-option params without options.
		// Uses exact constructor match (NewXxx) for param-count analysis since
		// variant constructors may have different param counts.
		if exactCtor != nil && !hasOptType && exactCtor.paramCount > funcOptionsParamThreshold {
			msg := fmt.Sprintf("constructor %s() for %s has %d non-option parameters; consider using functional options",
				ctorName, qualName, exactCtor.paramCount)
			findingID := PackageScopedFindingID(pass, CategoryMissingFuncOptions, qualName, ctorName, "detection")
			if !bl.ContainsFinding(CategoryMissingFuncOptions, findingID, msg) {
				reportDiagnostic(pass, exactCtor.pos, CategoryMissingFuncOptions, findingID, msg)
			}
		}

		// Sub-check B: Completeness — struct has an option type.
		if !hasOptType {
			continue
		}

		// B1: Constructor should accept variadic option param.
		// Uses exact constructor for variadic check.
		exactCtorHasMatchingVariadic := exactCtor != nil &&
			exactCtor.hasVariadicOpt &&
			exactCtor.variadicOptionTarget == s.name
		if exactCtor != nil && !exactCtorHasMatchingVariadic {
			msg := fmt.Sprintf("constructor %s() for %s does not accept variadic ...%s",
				ctorName, qualName, optTypeName)
			findingID := PackageScopedFindingID(pass, CategoryMissingFuncOptions, qualName, ctorName, "variadic")
			if !bl.ContainsFinding(CategoryMissingFuncOptions, findingID, msg) {
				reportDiagnostic(pass, exactCtor.pos, CategoryMissingFuncOptions, findingID, msg)
			}
		}

		// If no exact constructor but a variant exists, check the variant
		// for variadic option support.
		anyCtorHasMatchingVariadic := anyCtor != nil &&
			anyCtor.hasVariadicOpt &&
			anyCtor.variadicOptionTarget == s.name
		if exactCtor == nil && anyCtor != nil && !anyCtorHasMatchingVariadic {
			msg := fmt.Sprintf("constructor %s() for %s does not accept variadic ...%s",
				ctorName, qualName, optTypeName)
			findingID := PackageScopedFindingID(pass, CategoryMissingFuncOptions, qualName, ctorName, "variadic")
			if !bl.ContainsFinding(CategoryMissingFuncOptions, findingID, msg) {
				reportDiagnostic(pass, anyCtor.pos, CategoryMissingFuncOptions, findingID, msg)
			}
		}

		// B2: Each unexported field should have a WithFieldName() function.
		withMap := make(map[string]withFuncInfo, len(withFuncs[s.name]))
		for _, w := range withFuncs[s.name] {
			withMap[w.name] = w
		}

		for _, f := range s.fields {
			if f.exported {
				continue // exported fields aren't set via options
			}
			if f.internal {
				continue // //plint:internal — internal state, not user-configurable
			}

			expectedWith := "With" + capitalizeFirst(f.name)
			wfi, found := lookupWithFunc(withMap, expectedWith)
			if !found {
				msg := fmt.Sprintf("struct %s has %s type but field %q has no %s() function",
					qualName, optTypeName, f.name, expectedWith)
				findingID := PackageScopedFindingID(pass, CategoryMissingFuncOptions, qualName, f.name, "missing-with")
				if !bl.ContainsFinding(CategoryMissingFuncOptions, findingID, msg) {
					reportDiagnostic(pass, f.pos, CategoryMissingFuncOptions, findingID, msg)
				}
				continue
			}

			// B3: Verify WithXxx signature shape and parameter type.
			actualWith := wfi.name
			if wfi.paramCount != 1 {
				msg := fmt.Sprintf("%s() should accept exactly one parameter matching field %s.%s, got %d parameters",
					actualWith, s.name, f.name, wfi.paramCount)
				findingID := PackageScopedFindingID(pass, CategoryWrongFuncOptionType, qualName, f.name, expectedWith, "arity")
				if !bl.ContainsFinding(CategoryWrongFuncOptionType, findingID, msg) {
					reportDiagnostic(pass, f.pos, CategoryWrongFuncOptionType, findingID, msg)
				}
				continue
			}
			if wfi.paramType != nil && len(s.fields) > 0 {
				fieldType, structTPs := fieldTypeAndParamsForMeta(pass, s.name, f.name)
				if fieldType != nil && !typesMatchModTypeParams(wfi.paramType, fieldType, wfi.typeParams, structTPs) {
					msg := fmt.Sprintf("%s() parameter type %s does not match field %s.%s type %s",
						actualWith,
						types.TypeString(wfi.paramType, nil),
						s.name, f.name,
						types.TypeString(fieldType, nil))
					findingID := PackageScopedFindingID(pass, CategoryWrongFuncOptionType, qualName, f.name, expectedWith)
					if !bl.ContainsFinding(CategoryWrongFuncOptionType, findingID, msg) {
						reportDiagnostic(pass, f.pos, CategoryWrongFuncOptionType, findingID, msg)
					}
				}
			}
		}
	}
}

// reportMissingImmutability reports exported struct fields on types that have
// a constructor. If a struct uses a NewXxx constructor, its fields should be
// unexported to enforce immutability after construction. Uses prefix matching
// to find constructors (e.g., NewConfigFromFile for Config).
func reportMissingImmutability(pass *analysis.Pass, structs []exportedStructInfo, ctors map[string]*constructorFuncInfo, cfg *ExceptionConfig, bl *BaselineConfig) {
	pkgName := packageName(pass.Pkg)

	for _, s := range structs {
		if findConstructorForStruct(s, ctors) == nil {
			continue // no constructor — exported fields are fine
		}

		// Skip structs marked as intentionally mutable.
		if s.mutable {
			continue
		}

		ctorName := "New" + s.name
		qualName := fmt.Sprintf("%s.%s", pkgName, s.name)
		if cfg.isExcepted(qualName + ".immutability") {
			continue
		}

		for _, f := range s.fields {
			if !f.exported {
				continue
			}

			msg := fmt.Sprintf("struct %s has %s() constructor but field %s is exported",
				qualName, ctorName, f.name)
			findingID := PackageScopedFindingID(pass, CategoryMissingImmutability, qualName, f.name)
			if bl.ContainsFinding(CategoryMissingImmutability, findingID, msg) {
				continue
			}

			reportDiagnostic(pass, f.pos, CategoryMissingImmutability, findingID, msg)
		}
	}
}

// reportMissingStructValidate reports exported struct types that have a
// constructor but lack a Validate() error method. Struct types
// with constructors should validate their invariants via Validate().
// Error types are excluded (same logic as --check-constructors).
func reportMissingStructValidate(
	pass *analysis.Pass,
	structs []exportedStructInfo,
	ctors map[string]*constructorFuncInfo,
	methods map[string]*methodInfo,
	cfg *ExceptionConfig,
	bl *BaselineConfig,
) {
	pkgName := packageName(pass.Pkg)

	for _, s := range structs {
		if findConstructorForStruct(s, ctors) == nil {
			continue // no constructor — no obligation
		}

		// Skip error types — they typically don't need Validate().
		if strings.HasSuffix(s.name, "Error") || hasErrorMethodInfo(pass, s.name, methods) {
			continue
		}

		qualName := fmt.Sprintf("%s.%s", pkgName, s.name)
		if cfg.isExcepted(qualName + ".struct-validate") {
			continue
		}

		mi := lookupStructMethodInfo(pass, s.name, validateMethodName, methods)
		if mi != nil {
			// Method exists — verify its signature matches the contract.
			if mi.paramCount != 0 || mi.resultTypes != expectedValidateSig {
				msg := fmt.Sprintf("struct %s has Validate() but wrong signature (want func() error)", qualName)
				findingID := PackageScopedFindingID(pass, CategoryWrongStructValidateSig, qualName, "Validate")
				if bl.ContainsFinding(CategoryWrongStructValidateSig, findingID, msg) {
					continue
				}
				reportDiagnostic(pass, s.pos, CategoryWrongStructValidateSig, findingID, msg)
			}
			continue
		}

		msg := fmt.Sprintf("struct %s has constructor but no Validate() method", qualName)
		findingID := PackageScopedFindingID(pass, CategoryMissingStructValidate, qualName, "Validate")
		if bl.ContainsFinding(CategoryMissingStructValidate, findingID, msg) {
			continue
		}

		reportDiagnostic(pass, s.pos, CategoryMissingStructValidate, findingID, msg)
	}
}

// fieldTypeForMeta looks up the actual types.Type for a struct field by
// struct name and field name. Returns nil if the struct or field is not found.
func fieldTypeForMeta(pass *analysis.Pass, structName, fieldName string) types.Type {
	fieldType, _ := fieldTypeAndParamsForMeta(pass, structName, fieldName)
	return fieldType
}

func fieldTypeAndParamsForMeta(pass *analysis.Pass, structName, fieldName string) (types.Type, *types.TypeParamList) {
	obj := pass.Pkg.Scope().Lookup(structName)
	if obj == nil {
		return nil, nil
	}
	named := unwrapNamedType(obj.Type(), false)
	if named == nil {
		return nil, nil
	}
	st, ok := named.Underlying().(*types.Struct)
	if !ok {
		return nil, nil
	}
	for field := range st.Fields() {
		if field.Name() == fieldName {
			return field.Type(), named.TypeParams()
		}
	}
	return nil, nil
}

func lookupWithFunc(withMap map[string]withFuncInfo, expectedWith string) (withFuncInfo, bool) {
	if wfi, ok := withMap[expectedWith]; ok {
		return wfi, true
	}
	candidates := make([]string, 0, len(withMap))
	for name := range withMap {
		if strings.EqualFold(name, expectedWith) {
			candidates = append(candidates, name)
		}
	}
	if len(candidates) == 0 {
		return withFuncInfo{}, false
	}
	slices.Sort(candidates)
	return withMap[candidates[0]], true
}

func typesMatchModTypeParams(
	a, b types.Type,
	aTPs, bTPs *types.TypeParamList,
) bool {
	if types.Identical(a, b) {
		return true
	}
	if aTPs == nil || bTPs == nil || aTPs.Len() != bTPs.Len() || aTPs.Len() == 0 {
		return false
	}
	return sameTypeWithTPIndex(a, b, aTPs, bTPs)
}

func sameTypeWithTPIndex(a, b types.Type, aTPs, bTPs *types.TypeParamList) bool {
	if types.Identical(a, b) {
		return true
	}
	a, b = types.Unalias(a), types.Unalias(b)
	switch at := a.(type) {
	case *types.TypeParam:
		bt, ok := b.(*types.TypeParam)
		return ok && at.Index() == bt.Index() &&
			at.Index() >= 0 && at.Index() < aTPs.Len() &&
			aTPs.At(at.Index()) == at && bTPs.At(bt.Index()) == bt
	case *types.Pointer:
		bt, ok := b.(*types.Pointer)
		return ok && sameTypeWithTPIndex(at.Elem(), bt.Elem(), aTPs, bTPs)
	case *types.Slice:
		bt, ok := b.(*types.Slice)
		return ok && sameTypeWithTPIndex(at.Elem(), bt.Elem(), aTPs, bTPs)
	case *types.Array:
		bt, ok := b.(*types.Array)
		return ok && at.Len() == bt.Len() && sameTypeWithTPIndex(at.Elem(), bt.Elem(), aTPs, bTPs)
	case *types.Map:
		bt, ok := b.(*types.Map)
		return ok && sameTypeWithTPIndex(at.Key(), bt.Key(), aTPs, bTPs) &&
			sameTypeWithTPIndex(at.Elem(), bt.Elem(), aTPs, bTPs)
	case *types.Chan:
		bt, ok := b.(*types.Chan)
		return ok && at.Dir() == bt.Dir() && sameTypeWithTPIndex(at.Elem(), bt.Elem(), aTPs, bTPs)
	case *types.Named:
		bt, ok := b.(*types.Named)
		if !ok || at.Origin() != bt.Origin() {
			return false
		}
		aArgs, bArgs := at.TypeArgs(), bt.TypeArgs()
		if aArgs.Len() != bArgs.Len() {
			return false
		}
		for i := range aArgs.Len() {
			if !sameTypeWithTPIndex(aArgs.At(i), bArgs.At(i), aTPs, bTPs) {
				return false
			}
		}
		return true
	case *types.Signature:
		bt, ok := b.(*types.Signature)
		if !ok || at.Variadic() != bt.Variadic() {
			return false
		}
		return sameTupleWithTPIndex(at.Params(), bt.Params(), aTPs, bTPs) &&
			sameTupleWithTPIndex(at.Results(), bt.Results(), aTPs, bTPs)
	case *types.Tuple:
		bt, ok := b.(*types.Tuple)
		return ok && sameTupleWithTPIndex(at, bt, aTPs, bTPs)
	default:
		return false
	}
}

func sameTupleWithTPIndex(a, b *types.Tuple, aTPs, bTPs *types.TypeParamList) bool {
	if a.Len() != b.Len() {
		return false
	}
	for i := range a.Len() {
		if !sameTypeWithTPIndex(a.At(i).Type(), b.At(i).Type(), aTPs, bTPs) {
			return false
		}
	}
	return true
}

// canonicalOptionTypeName returns a deterministic option type name from a
// candidate list. When multiple aliases target the same struct, diagnostics
// use the lexicographically smallest name for stable output.
func canonicalOptionTypeName(optionTypeNames []string) string {
	if len(optionTypeNames) == 0 {
		return ""
	}
	names := append([]string(nil), optionTypeNames...)
	slices.Sort(names)
	return names[0]
}

// capitalizeFirst returns s with its first rune uppercased.
// Used to convert field names to expected WithXxx function names
// (e.g., "shell" → "Shell" for "WithShell").
func capitalizeFirst(s string) string {
	if s == "" {
		return s
	}
	runes := []rune(s)
	runes[0] = unicode.ToUpper(runes[0])
	return string(runes)
}

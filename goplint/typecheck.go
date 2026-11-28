// SPDX-License-Identifier: MPL-2.0

package goplint

import (
	"go/ast"
	"go/types"

	"golang.org/x/tools/go/analysis"
)

const validateMethodName = "Validate"

// isPrimitive reports whether t is a bare primitive type that should be
// replaced with a DDD Value Type. Named types wrapping primitives (e.g.,
// type CommandName string) return false — they ARE the Value Types.
//
// bool is exempt per design decision: creating type Verbose bool has
// marginal DDD value.
func isPrimitive(t types.Type) bool {
	switch t := t.(type) {
	case *types.Basic:
		return isPrimitiveBasic(t)
	case *types.Pointer:
		return isPrimitive(t.Elem())
	case *types.Array:
		return isPrimitive(t.Elem())
	case *types.Slice:
		return isPrimitive(t.Elem())
	case *types.Map:
		return isPrimitive(t.Key()) || isPrimitive(t.Elem())
	case *types.TypeParam:
		return isPrimitiveTypeParam(t)
	case *types.Named:
		// Named types are DDD Value Types — never flagged.
		return false
	case *types.Alias:
		// Type aliases (type X = string) are transparent — check
		// the underlying type they resolve to.
		return isPrimitive(types.Unalias(t))
	default:
		// Interfaces, channels, funcs, structs, etc.
		return false
	}
}

func isPrimitiveTypeParam(tp *types.TypeParam) bool {
	if tp == nil || hasValidateMethod(tp) {
		return false
	}
	return primitiveConstraintType(tp.Constraint())
}

// unwrapNamedType resolves type aliases (and optionally a single pointer
// indirection) before extracting the underlying *types.Named type.
func unwrapNamedType(t types.Type, derefPtr bool) *types.Named {
	if t == nil {
		return nil
	}
	t = types.Unalias(t)
	if derefPtr {
		if ptr, ok := t.(*types.Pointer); ok {
			t = types.Unalias(ptr.Elem())
		}
	}
	named, _ := t.(*types.Named)
	return named
}

type primitiveConstraintClass uint8

const (
	primitiveConstraintIrrelevant primitiveConstraintClass = iota
	primitiveConstraintDefinite
	primitiveConstraintUncertain
)

func primitiveConstraintType(t types.Type) bool {
	return classifyPrimitiveConstraint(t) == primitiveConstraintDefinite
}

func classifyPrimitiveConstraint(t types.Type) primitiveConstraintClass {
	if t == nil {
		return primitiveConstraintIrrelevant
	}
	t = types.Unalias(t)
	switch ct := t.(type) {
	case *types.Basic:
		if isPrimitiveBasic(ct) {
			return primitiveConstraintDefinite
		}
		return primitiveConstraintIrrelevant
	case *types.Named:
		if iface, ok := ct.Underlying().(*types.Interface); ok {
			return classifyPrimitiveConstraint(iface)
		}
		return primitiveConstraintIrrelevant
	case *types.Union:
		if ct.Len() == 0 {
			return primitiveConstraintIrrelevant
		}
		seenPrimitive := false
		seenOther := false
		for term := range ct.Terms() {
			switch classifyPrimitiveConstraintTerm(term) {
			case primitiveConstraintDefinite:
				seenPrimitive = true
			case primitiveConstraintUncertain:
				return primitiveConstraintUncertain
			default:
				seenOther = true
			}
		}
		if seenPrimitive && seenOther {
			return primitiveConstraintUncertain
		}
		if seenPrimitive {
			return primitiveConstraintDefinite
		}
		return primitiveConstraintIrrelevant
	case *types.Interface:
		if ct.NumEmbeddeds() == 0 {
			return primitiveConstraintIrrelevant
		}
		result := primitiveConstraintIrrelevant
		for embedded := range ct.EmbeddedTypes() {
			switch classifyPrimitiveConstraint(embedded) {
			case primitiveConstraintDefinite:
				result = primitiveConstraintDefinite
			case primitiveConstraintUncertain:
				return primitiveConstraintUncertain
			case primitiveConstraintIrrelevant:
			}
		}
		return result
	default:
		return primitiveConstraintIrrelevant
	}
}

func classifyPrimitiveConstraintTerm(term *types.Term) primitiveConstraintClass {
	if term == nil {
		return primitiveConstraintIrrelevant
	}
	tt := types.Unalias(term.Type())
	switch t := tt.(type) {
	case *types.Basic:
		if isPrimitiveBasic(t) {
			return primitiveConstraintDefinite
		}
		return primitiveConstraintIrrelevant
	case *types.Named:
		if !term.Tilde() {
			return primitiveConstraintIrrelevant
		}
		return classifyPrimitiveConstraint(t.Underlying())
	default:
		return primitiveConstraintIrrelevant
	}
}

// isPrimitiveBasic checks whether a basic type is one we flag.
// Bool and untyped bool are exempt.
func isPrimitiveBasic(t *types.Basic) bool {
	switch t.Kind() {
	case types.Bool, types.UntypedBool:
		return false
	case types.String, types.UntypedString:
		return true
	case types.Int, types.Int8, types.Int16, types.Int32, types.Int64:
		return true
	case types.Uint, types.Uint8, types.Uint16, types.Uint32, types.Uint64:
		return true
	case types.Float32, types.Float64:
		return true
	case types.Complex64, types.Complex128:
		return true
	case types.Uintptr:
		return true
	case types.UnsafePointer:
		return true
	case types.UntypedInt, types.UntypedFloat:
		return true
	case types.UntypedComplex:
		return true
	default:
		return false
	}
}

// isPrimitiveUnderlying reports whether t resolves to a basic primitive type.
// Used by --check-validate and --check-stringer to restrict checks to types
// backed by string, int, etc. — skipping func types, channels, and other
// non-primitive underlying types that don't need Validate/String methods.
func isPrimitiveUnderlying(t types.Type) bool {
	switch t := t.(type) {
	case *types.Basic:
		return isPrimitiveBasic(t) || t.Kind() == types.Bool || t.Kind() == types.UntypedBool
	case *types.Named:
		return isPrimitiveUnderlying(t.Underlying())
	case *types.Alias:
		return isPrimitiveUnderlying(types.Unalias(t))
	default:
		return false
	}
}

// primitiveTypeName returns a human-readable name for the primitive type
// detected in a finding. For composite types (slices, maps, pointers),
// it shows the full composite form. Type aliases are resolved to their
// underlying type so the diagnostic shows the actual primitive.
func primitiveTypeName(t types.Type) string {
	return types.TypeString(types.Unalias(t), nil)
}

// resolveReturnTypeName resolves the first non-error return type of a
// function's result list. Returns the type name after dereferencing pointers
// (e.g., *Config → "Config"). Returns "" for void functions or when no
// non-error return type can be resolved. Interface returns are detected
// separately by returnsInterface().
func resolveReturnTypeName(pass *analysis.Pass, results *ast.FieldList) string {
	if results == nil || len(results.List) == 0 {
		return ""
	}

	for _, field := range results.List {
		resolved := pass.TypesInfo.TypeOf(field.Type)
		if resolved == nil {
			continue
		}

		// Skip error return types.
		if isErrorType(resolved) {
			continue
		}

		if named := unwrapNamedType(resolved, true); named != nil {
			return named.Obj().Name()
		}

		// Dereference pointer after alias expansion for non-named types so
		// the diagnostic displays the dereferenced non-named type.
		resolved = types.Unalias(resolved)
		if ptr, ok := resolved.(*types.Pointer); ok {
			resolved = types.Unalias(ptr.Elem())
		}

		// Bare primitive or other non-named type — return the type string
		// so the diagnostic can show what the constructor actually returns.
		return types.TypeString(resolved, nil)
	}

	return ""
}

// returnsInterface reports whether the first non-error return type of a
// function result list is an interface. Interface returns are valid factory
// patterns (e.g., NewFoo() returning io.Reader) and should not be flagged
// as wrong return types.
func returnsInterface(pass *analysis.Pass, results *ast.FieldList) bool {
	if results == nil || len(results.List) == 0 {
		return false
	}

	for _, field := range results.List {
		resolved := pass.TypesInfo.TypeOf(field.Type)
		if resolved == nil {
			continue
		}
		if isErrorType(resolved) {
			continue
		}
		if named := unwrapNamedType(resolved, true); named != nil {
			_, isIface := named.Underlying().(*types.Interface)
			return isIface
		}
		return false
	}
	return false
}

// buildValidatableStructs builds a set of type names in the current package
// that have a Validate() method. Used by both inspectConstructorValidates and
// inspectConstructorReturnError to identify types whose constructors should
// enforce validation contracts.
func buildValidatableStructs(pass *analysis.Pass) map[string]bool {
	result := make(map[string]bool)
	if pass == nil || pass.TypesInfo == nil {
		return result
	}
	for _, obj := range pass.TypesInfo.Defs {
		tn, ok := obj.(*types.TypeName)
		if !ok || tn.IsAlias() {
			continue
		}
		if pass.Pkg != nil && tn.Pkg() != pass.Pkg {
			continue
		}
		named := unwrapNamedType(tn.Type(), false)
		if named == nil {
			continue
		}
		if hasValidateMethod(named) {
			result[tn.Name()] = true
		}
	}
	return result
}

// isErrorType reports whether t is the built-in error interface.
func isErrorType(t types.Type) bool {
	t = types.Unalias(t)
	// The error type is a named interface in the universe scope.
	if named, ok := t.(*types.Named); ok {
		return named.Obj().Name() == "error" && named.Obj().Pkg() == nil
	}
	return false
}

// primitiveMapDetail decomposes a map type and returns a targeted diagnostic
// message identifying which part(s) of the map are primitive. For maps with
// both primitive key and value, it reports the underlying primitive type with
// "(in map key and value)". For mixed maps, it specifies which part is the
// problem. Returns ("", false) for non-map types or maps with no primitive
// parts.
func primitiveMapDetail(t types.Type) (string, bool) {
	return primitiveMapDetailWithSkip(t, nil)
}

func primitiveMapPartDetail(t types.Type, cfg *ExceptionConfig) (name string, reportable bool) {
	if !isPrimitive(t) {
		return "", false
	}
	if _, isNestedMap := types.Unalias(t).(*types.Map); isNestedMap {
		if _, nestedOK := primitiveMapDetailWithSkip(t, cfg); !nestedOK {
			return "", false
		}
		return primitiveTypeName(t), true
	}
	typeName := primitiveTypeName(t)
	if cfg != nil && cfg.isSkippedType(typeName) {
		return "", false
	}
	return typeName, true
}

func primitiveMapDetailWithSkip(t types.Type, cfg *ExceptionConfig) (string, bool) {
	m, ok := types.Unalias(t).(*types.Map)
	if !ok {
		return "", false
	}

	keyName, keyReport := primitiveMapPartDetail(m.Key(), cfg)
	valName, valReport := primitiveMapPartDetail(m.Elem(), cfg)

	switch {
	case keyReport && valReport:
		if keyName == valName {
			return keyName + " (in map key and value)", true
		}
		return keyName + " (in map key), " + valName + " (in map value)", true
	case keyReport:
		return keyName + " (in map key)", true
	case valReport:
		return valName + " (in map value)", true
	default:
		return "", false
	}
}

// hasValidateMethod reports whether t is a named type with a
// Validate() error method, indicating it is a DDD Value Type
// that should be validated after construction from raw primitives.
// Checks both value and pointer receiver method sets.
func hasValidateMethod(t types.Type) bool {
	_, ok := resolveProtocolValidateMethod(t)
	return ok
}

// hasValidatableElements reports whether t is a slice, array, or map type
// whose element type has a Validate() error method. Used by validate-delegation
// to recognize range-loop delegation patterns like:
//
//	for _, r := range c.Requires { r.Validate() }
//	for _, v := range c.Items { v.Validate() }
//
// For maps, only the value type is checked — map keys are typically lookup
// identifiers rather than validatable domain values.
func hasValidatableElements(t types.Type) bool {
	t = types.Unalias(t)
	switch ct := t.(type) {
	case *types.Slice:
		return hasValidateMethod(ct.Elem())
	case *types.Array:
		return hasValidateMethod(ct.Elem())
	case *types.Map:
		return hasValidateMethod(ct.Elem())
	default:
		return false
	}
}

// isOptionFuncType checks whether t is a named type whose underlying type
// is a function signature taking exactly one pointer-to-struct parameter.
// This detects the functional options pattern: type XxxOption func(*Xxx).
// Returns the target struct name and true if the pattern matches.
func isOptionFuncType(t types.Type) (targetStructName string, ok bool) {
	// Must be a named type (or alias to one): type XxxOption func(*Xxx).
	named := unwrapNamedType(t, false)
	if named == nil {
		return "", false
	}

	// Underlying must be a function signature.
	sig, isSig := named.Underlying().(*types.Signature)
	if !isSig {
		return "", false
	}

	// Must take exactly one parameter, no results, not variadic.
	if sig.Params().Len() != 1 || sig.Results().Len() != 0 || sig.Variadic() {
		return "", false
	}

	// The parameter must be a pointer (resolving pointer aliases) to a named struct.
	param := types.Unalias(sig.Params().At(0).Type())
	ptr, isPtr := param.(*types.Pointer)
	if !isPtr {
		return "", false
	}

	target := unwrapNamedType(ptr.Elem(), false)
	if target == nil {
		return "", false
	}

	// Verify the target is actually a struct.
	if _, isStruct := target.Underlying().(*types.Struct); !isStruct {
		return "", false
	}

	return target.Obj().Name(), true
}

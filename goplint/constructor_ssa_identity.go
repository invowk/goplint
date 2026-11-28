// SPDX-License-Identifier: MPL-2.0

package goplint

import (
	"go/ast"
	"go/token"
	"go/types"
	"maps"
	"slices"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/ssa"
)

type constructorSSAReturnObligation struct {
	Position   token.Pos
	ObjectKey  string
	Identity   protocolIdentity
	Pointer    bool
	Value      ssa.Value
	Resolution protocolAliasResolution
}

type constructorSSAIdentityModel struct {
	pass              *analysis.Pass
	function          *ssa.Function
	interner          *protocolIdentityInterner
	aliases           *protocolAliasAnalysis
	returnsByPosition map[token.Pos][]constructorSSAReturnObligation
	returnErrors      map[token.Pos]protocolErrorResult
	uncertainReturns  map[token.Pos]protocolAliasResolution
}

func constructorSSAReturnErrorResult(
	function *ssa.Function,
	returned *ssa.Return,
) protocolErrorResult {
	if function == nil || function.Signature == nil || function.Signature.Results() == nil || returned == nil {
		return protocolErrorResultUnknown
	}
	foundError := false
	result := protocolErrorResultNil
	for slot, value := range returned.Results {
		if slot >= function.Signature.Results().Len() ||
			!isErrorType(function.Signature.Results().At(slot).Type()) {
			continue
		}
		foundError = true
		relation := constructorSSAErrorResultAtReturn(function, returned, value)
		if relation == protocolErrorResultNonNil {
			return relation
		}
		if relation == protocolErrorResultUnknown {
			result = relation
		}
	}
	if !foundError {
		return protocolErrorResultNil
	}
	return result
}

func constructorSSAErrorResultAtReturn(
	function *ssa.Function,
	returned *ssa.Return,
	value ssa.Value,
) protocolErrorResult {
	if relation := constructorStaticSSAErrorResult(value, make(map[ssa.Value]bool)); relation != protocolErrorResultUnknown {
		return relation
	}
	if function == nil || returned == nil || returned.Block() == nil || value == nil {
		return protocolErrorResultUnknown
	}

	result := protocolErrorResultUnknown
	for _, block := range function.Blocks {
		if block == nil || len(block.Instrs) == 0 || len(block.Succs) != 2 ||
			block.Succs[0] == nil || block.Succs[1] == nil {
			continue
		}
		branch, ok := block.Instrs[len(block.Instrs)-1].(*ssa.If)
		if !ok {
			continue
		}
		trueResult, falseResult, matches := protocolNilCondition(branch.Cond, value)
		if !matches {
			continue
		}
		trueDominates := block.Succs[0].Dominates(returned.Block())
		falseDominates := block.Succs[1].Dominates(returned.Block())
		if trueDominates == falseDominates {
			continue
		}
		candidate := falseResult
		if trueDominates {
			candidate = trueResult
		}
		if result != protocolErrorResultUnknown && result != candidate {
			return protocolErrorResultUnknown
		}
		result = candidate
	}
	return result
}

func constructorStaticSSAErrorResult(
	value ssa.Value,
	seen map[ssa.Value]bool,
	seenFuncs ...map[*ssa.Function]bool,
) protocolErrorResult {
	if value == nil || seen[value] {
		return protocolErrorResultUnknown
	}
	seen[value] = true
	var visitedFuncs map[*ssa.Function]bool
	if len(seenFuncs) > 0 {
		visitedFuncs = seenFuncs[0]
	}
	switch typed := value.(type) {
	case *ssa.Const:
		if typed.IsNil() {
			return protocolErrorResultNil
		}
		return protocolErrorResultUnknown
	case *ssa.MakeInterface:
		if constant, ok := typed.X.(*ssa.Const); ok && constant.IsNil() {
			return protocolErrorResultUnknown
		}
		return protocolErrorResultNonNil
	case *ssa.ChangeInterface:
		return constructorStaticSSAErrorResult(typed.X, seen, visitedFuncs)
	case *ssa.ChangeType:
		return constructorStaticSSAErrorResult(typed.X, seen, visitedFuncs)
	case *ssa.Phi:
		result := protocolErrorResultUnknown
		for _, edge := range typed.Edges {
			edgeResult := constructorStaticSSAErrorResult(edge, maps.Clone(seen), visitedFuncs)
			if edgeResult == protocolErrorResultUnknown {
				return protocolErrorResultUnknown
			}
			if result != protocolErrorResultUnknown && result != edgeResult {
				return protocolErrorResultUnknown
			}
			result = edgeResult
		}
		return result
	case *ssa.UnOp:
		if typed.Op == token.MUL {
			if global, ok := typed.X.(*ssa.Global); ok && sentinelGlobalGuaranteedNonNil(global, visitedFuncs) {
				return protocolErrorResultNonNil
			}
		}
		return protocolErrorResultUnknown
	case *ssa.Call:
		return constructorKnownCallErrorResult(typed.Parent(), typed.Common(), visitedFuncs)
	default:
		return protocolErrorResultUnknown
	}
}

func constructorKnownCallErrorResult(
	callerFunc *ssa.Function,
	common *ssa.CallCommon,
	seenFuncs map[*ssa.Function]bool,
) protocolErrorResult {
	if common == nil {
		return protocolErrorResultUnknown
	}
	callee := common.StaticCallee()
	if callee == nil {
		return protocolErrorResultUnknown
	}
	function, ok := callee.Object().(*types.Func)
	if !ok || function.Pkg() == nil {
		return protocolErrorResultUnknown
	}
	if function.Pkg().Path() == "errors" && function.Name() == "New" ||
		function.Pkg().Path() == "fmt" && function.Name() == "Errorf" {
		return protocolErrorResultNonNil
	}
	if len(callee.Blocks) == 0 || callee.Signature == nil || callee.Signature.Results() == nil {
		return protocolErrorResultUnknown
	}
	if callerFunc == nil || callerFunc.Pkg != callee.Pkg {
		return protocolErrorResultUnknown
	}
	if seenFuncs == nil {
		seenFuncs = make(map[*ssa.Function]bool)
	}
	if seenFuncs[callee] {
		return protocolErrorResultUnknown
	}
	seenFuncs[callee] = true
	defer delete(seenFuncs, callee)

	foundReturn := false
	for _, block := range callee.Blocks {
		for _, instr := range block.Instrs {
			ret, ok := instr.(*ssa.Return)
			if !ok {
				continue
			}
			foundReturn = true
			hasError := false
			for slot, val := range ret.Results {
				if slot >= callee.Signature.Results().Len() || !isErrorType(callee.Signature.Results().At(slot).Type()) {
					continue
				}
				hasError = true
				if constructorStaticSSAErrorResult(val, make(map[ssa.Value]bool), seenFuncs) != protocolErrorResultNonNil {
					return protocolErrorResultUnknown
				}
			}
			if !hasError {
				return protocolErrorResultUnknown
			}
		}
	}
	if foundReturn {
		return protocolErrorResultNonNil
	}
	return protocolErrorResultUnknown
}

func sentinelGlobalGuaranteedNonNil(global *ssa.Global, seenFuncs map[*ssa.Function]bool) bool {
	if global == nil || global.Pkg == nil || !isErrorType(derefPointerType(global.Type())) {
		return false
	}
	if (global.Object() != nil && global.Object().Exported()) || ast.IsExported(global.Name()) {
		return false
	}
	initFn := global.Pkg.Func("init")
	if initFn == nil {
		return false
	}
	var initStore *ssa.Store
	var rands [8]*ssa.Value
	for _, fn := range collectSSAPackageFunctions(global.Pkg) {
		for _, block := range fn.Blocks {
			if block == nil {
				continue
			}
			for _, instr := range block.Instrs {
				if _, isDebug := instr.(*ssa.DebugRef); isDebug {
					continue
				}
				usesGlobal := false
				for _, randPtr := range instr.Operands(rands[:0]) {
					if randPtr != nil && *randPtr == global {
						usesGlobal = true
						break
					}
				}
				if !usesGlobal {
					continue
				}
				switch typedRef := instr.(type) {
				case *ssa.UnOp:
					if typedRef.Op != token.MUL || typedRef.X != global {
						return false
					}
				case *ssa.Store:
					if typedRef.Addr != global || typedRef.Val == global || fn != initFn || initStore != nil {
						return false
					}
					initStore = typedRef
				default:
					return false
				}
			}
		}
	}
	if initStore == nil || !ssaInitStoreRunsBeforeReturn(initFn, initStore.Block()) {
		return false
	}
	return constructorStaticSSAErrorResult(initStore.Val, make(map[ssa.Value]bool), seenFuncs) == protocolErrorResultNonNil
}

func collectSSAPackageFunctions(pkg *ssa.Package) []*ssa.Function {
	if pkg == nil {
		return nil
	}
	seen := make(map[*ssa.Function]bool)
	var funcs []*ssa.Function
	var visit func(fn *ssa.Function)
	visit = func(fn *ssa.Function) {
		if fn == nil || seen[fn] {
			return
		}
		seen[fn] = true
		funcs = append(funcs, fn)
		for _, anon := range fn.AnonFuncs {
			visit(anon)
		}
	}
	for _, member := range pkg.Members {
		switch typed := member.(type) {
		case *ssa.Function:
			visit(typed)
		case *ssa.Type:
			if pkg.Prog == nil {
				continue
			}
			for _, mset := range []*types.MethodSet{
				pkg.Prog.MethodSets.MethodSet(typed.Type()),
				pkg.Prog.MethodSets.MethodSet(types.NewPointer(typed.Type())),
			} {
				for sel := range mset.Methods() {
					if fnObj, ok := sel.Obj().(*types.Func); ok {
						visit(pkg.Prog.FuncValue(fnObj))
					}
				}
			}
		}
	}
	if initFn := pkg.Func("init"); initFn != nil {
		visit(initFn)
	}
	return funcs
}

func ssaInitStoreRunsBeforeReturn(initFn *ssa.Function, storeBlock *ssa.BasicBlock) bool {
	if initFn == nil || storeBlock == nil || len(initFn.Blocks) == 0 {
		return false
	}
	startBlock := initFn.Blocks[0]
	// go/ssa's generated init() begins with `if *init$guard { return } else { body }`.
	if len(startBlock.Instrs) > 0 {
		if br, ok := startBlock.Instrs[len(startBlock.Instrs)-1].(*ssa.If); ok && len(startBlock.Succs) == 2 {
			if load, ok := br.Cond.(*ssa.UnOp); ok && load.Op == token.MUL {
				if g, ok := load.X.(*ssa.Global); ok && g.Name() == "init$guard" {
					startBlock = startBlock.Succs[1]
				}
			}
		}
	}
	seen := map[*ssa.BasicBlock]bool{storeBlock: true}
	queue := []*ssa.BasicBlock{startBlock}
	for len(queue) > 0 {
		block := queue[0]
		queue = queue[1:]
		if block == nil || seen[block] {
			continue
		}
		seen[block] = true
		for _, instr := range block.Instrs {
			if _, ok := instr.(*ssa.Return); ok {
				return false
			}
		}
		queue = append(queue, block.Succs...)
	}
	return true
}

func derefPointerType(typ types.Type) types.Type {
	if ptr, ok := types.Unalias(typ).(*types.Pointer); ok {
		return ptr.Elem()
	}
	return typ
}

func buildConstructorSSAIdentityModel(
	pass *analysis.Pass,
	ssaRes *ssaResult,
	declaration *ast.FuncDecl,
	resultSlot int,
) (constructorSSAIdentityModel, ssaAvailability) {
	if pass == nil || declaration == nil || declaration.Name == nil {
		return constructorSSAIdentityModel{}, ssaAvailability{Status: ssaAvailabilityMissingFunction}
	}
	functionObject, _ := pass.TypesInfo.Defs[declaration.Name].(*types.Func)
	resolution := resolveSSAFunction(ssaRes, functionObject)
	if !resolution.Availability.ready() {
		return constructorSSAIdentityModel{}, resolution.Availability
	}
	function := resolution.Function
	if function == nil || function.Signature == nil || function.Signature.Results() == nil ||
		resultSlot < 0 || resultSlot >= function.Signature.Results().Len() {
		return constructorSSAIdentityModel{}, ssaAvailability{Status: ssaAvailabilityUnsupportedInstruction}
	}

	aliases := cachedProtocolAliases(ssaRes, function)
	if aliases == nil || aliases.interner == nil {
		return constructorSSAIdentityModel{}, ssaAvailability{Status: ssaAvailabilityUnsupportedInstruction}
	}
	interner := aliases.interner
	model := constructorSSAIdentityModel{
		pass:              pass,
		function:          function,
		interner:          interner,
		aliases:           aliases,
		returnsByPosition: make(map[token.Pos][]constructorSSAReturnObligation),
		returnErrors:      make(map[token.Pos]protocolErrorResult),
		uncertainReturns:  make(map[token.Pos]protocolAliasResolution),
	}
	for _, block := range function.Blocks {
		for _, instruction := range block.Instrs {
			returned, ok := instruction.(*ssa.Return)
			if !ok || resultSlot >= len(returned.Results) {
				continue
			}
			errorResult := constructorSSAReturnErrorResult(function, returned)
			if previous, exists := model.returnErrors[returned.Pos()]; exists {
				errorResult = joinProtocolErrorResults(previous, errorResult)
			}
			model.returnErrors[returned.Pos()] = errorResult
			if errorResult == protocolErrorResultNonNil {
				continue
			}
			value := returned.Results[resultSlot]
			if constant, constantOK := value.(*ssa.Const); constantOK && constant.IsNil() {
				continue
			}
			identity, aliasResolution := model.aliases.resolveBefore(returned, value)
			if constant, ok := value.(*ssa.Const); ok && !constant.IsNil() {
				// SSA does not emit an instruction for immutable constants, so the
				// alias dataflow has no binding to resolve. The constant value itself
				// is nevertheless an exact identity for value-return obligations.
				if id, ok := interner.lookupValue(constant); ok {
					identity = id
					aliasResolution = protocolAliasMust
				}
			}
			if loaded, ok := value.(*ssa.UnOp); ok && loaded.Op == token.MUL {
				if !ssaValueHasPointerType(value) {
					if id, ok := interner.lookupValue(loaded.X); ok {
						identity = id
						aliasResolution = protocolAliasMust
					}
				} else if pointee, resolution := model.aliases.resolvePointeeBefore(returned, loaded.X); resolution != protocolAliasUnknown {
					identity, aliasResolution = pointee, resolution
				}
			}
			if aliasResolution != protocolAliasMust {
				model.uncertainReturns[returned.Pos()] = aliasResolution
				continue
			}
			descriptor, ok := interner.descriptor(identity)
			if !ok || descriptor.ObjectKey == "" {
				model.uncertainReturns[returned.Pos()] = protocolAliasUnknown
				continue
			}
			model.returnsByPosition[returned.Pos()] = append(
				model.returnsByPosition[returned.Pos()],
				constructorSSAReturnObligation{
					Position:   returned.Pos(),
					ObjectKey:  descriptor.ObjectKey,
					Identity:   identity,
					Pointer:    ssaValueHasPointerType(value),
					Value:      value,
					Resolution: protocolAliasMust,
				},
			)
		}
	}
	// SSA emits a synthetic no-position return for the shared defer epilogue.
	// Explicit source returns own the constructor obligations; deferred effects are
	// modeled at those exits by constructorDeferredPlanner.
	if _, syntheticUncertain := model.uncertainReturns[token.NoPos]; syntheticUncertain &&
		len(model.returnsByPosition) > 0 {
		delete(model.uncertainReturns, token.NoPos)
	}
	return model, resolution.Availability
}

func (model constructorSSAIdentityModel) targetForObject(objectKey string) (castTarget, bool) {
	if objectKey == "" || model.function == nil || model.aliases == nil {
		return castTarget{}, false
	}
	for _, position := range slices.Sorted(maps.Keys(model.returnsByPosition)) {
		obligations := model.returnsByPosition[position]
		for _, obligation := range obligations {
			if obligation.ObjectKey != objectKey || obligation.Identity == 0 {
				continue
			}
			matcher := newSSAFlowAliasMatcherForIdentity(
				model.pass,
				model.function,
				model.aliases,
				obligation.Identity,
				obligation.Pointer,
				obligation.Value,
			)
			if matcher == nil {
				return castTarget{}, false
			}
			return castTarget{
				displayName: objectKey,
				targetKey:   objectKey,
				flowAliases: matcher,
			}, true
		}
	}
	return castTarget{}, false
}

func (model constructorSSAIdentityModel) returnPositionHasObject(position token.Pos, objectKey string) bool {
	for _, obligation := range model.returnsByPosition[position] {
		if obligation.ObjectKey == objectKey && obligation.Resolution == protocolAliasMust {
			return true
		}
	}
	return false
}

func (model constructorSSAIdentityModel) returnErrorResult(position token.Pos) protocolErrorResult {
	result, ok := model.returnErrors[position]
	if !ok {
		return protocolErrorResultUnknown
	}
	return result
}

func (model constructorSSAIdentityModel) delegatedCallForObject(
	objectKey string,
) (ssa.CallInstruction, int, bool) {
	for _, position := range slices.Sorted(maps.Keys(model.returnsByPosition)) {
		obligations := model.returnsByPosition[position]
		for _, obligation := range obligations {
			if obligation.ObjectKey != objectKey || obligation.Value == nil {
				continue
			}
			switch value := obligation.Value.(type) {
			case *ssa.Extract:
				call, ok := value.Tuple.(ssa.CallInstruction)
				return call, value.Index, ok
			case ssa.CallInstruction:
				return value, 0, true
			}
		}
	}
	return nil, 0, false
}

func (model constructorSSAIdentityModel) returnObjectKeys() []string {
	unique := make(map[string]struct{})
	for _, position := range slices.Sorted(maps.Keys(model.returnsByPosition)) {
		obligations := model.returnsByPosition[position]
		for _, obligation := range obligations {
			if obligation.ObjectKey != "" {
				unique[obligation.ObjectKey] = struct{}{}
			}
		}
	}
	keys := make([]string, 0, len(unique))
	for key := range unique {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}

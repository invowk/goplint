// SPDX-License-Identifier: MPL-2.0

package goplint

import (
	"go/ast"
	"go/token"
	"go/types"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/ssa"
)

func ssaFunctionEligibleForBranchingSummary(body *ast.BlockStmt, fn *ssa.Function) bool {
	if body == nil || fn == nil || len(fn.Blocks) == 0 || fn.Recover != nil {
		return false
	}
	eligible := true
	ast.Inspect(body, func(node ast.Node) bool {
		if !eligible {
			return false
		}
		switch node.(type) {
		case *ast.GoStmt, *ast.DeferStmt, *ast.SelectStmt, *ast.FuncLit:
			eligible = false
			return false
		default:
			return true
		}
	})
	if !eligible {
		return false
	}
	return ssaFunctionHasSupportedInstructions(fn)
}

func ssaFunctionHasSupportedInstructions(fn *ssa.Function) bool {
	if fn == nil || len(fn.Blocks) == 0 || fn.Recover != nil {
		return false
	}
	for _, block := range reachableSSABlocks(fn) {
		for _, instr := range block.Instrs {
			switch instr.(type) {
			case *ssa.Defer, *ssa.Go, *ssa.Select, *ssa.MakeClosure:
				return false
			}
		}
	}
	return true
}

func reachableSSABlocks(fn *ssa.Function) []*ssa.BasicBlock {
	if fn == nil || len(fn.Blocks) == 0 {
		return nil
	}
	entry := fn.Blocks[0]
	if entry == nil {
		return nil
	}
	seen := make(map[*ssa.BasicBlock]bool, len(fn.Blocks))
	queue := []*ssa.BasicBlock{entry}
	blocks := make([]*ssa.BasicBlock, 0, len(fn.Blocks))
	for len(queue) > 0 {
		block := queue[0]
		queue = queue[1:]
		if block == nil || seen[block] {
			continue
		}
		seen[block] = true
		blocks = append(blocks, block)
		queue = append(queue, block.Succs...)
	}
	return blocks
}

func ssaParamForCalleeSlot(fn *ssa.Function, slot calleeTargetSlot) (*ssa.Parameter, bool) {
	if fn == nil || fn.Signature == nil {
		return nil, false
	}
	hasRecv := fn.Signature.Recv() != nil
	var idx int
	switch slot.kind {
	case calleeTargetSlotReceiver:
		if !hasRecv {
			return nil, false
		}
		idx = 0
	case calleeTargetSlotArg:
		if slot.argIndex < 0 {
			return nil, false
		}
		idx = slot.argIndex
		if hasRecv {
			idx++
		}
	default:
		return nil, false
	}
	if idx < 0 || idx >= len(fn.Params) || fn.Params[idx] == nil {
		return nil, false
	}
	return fn.Params[idx], true
}

type branchingSSASummaryState struct {
	param            *ssa.Parameter
	paramID          protocolIdentity
	paramIsPtr       bool
	paramIsMutable   bool
	localSpillAlloc  *ssa.Alloc
	spillAllocFound  bool
	localParamAllocs map[ssa.Value]bool
	mutatedLocalCopy bool
	interner         *protocolIdentityInterner
	aliases          *protocolAliasAnalysis
	validateByInstr  map[ssa.Instruction]protocolValidationInvocation
	hasNonDebugRef   bool
	hasSafeRead      bool
	hasMutation      bool
	mutations        []branchingSSAEffectPoint
	escapes          []branchingSSAEffectPoint
	consumes         []branchingSSAEffectPoint
	containerRoots   map[ssa.Value]bool
	returnsParamVal  bool
	unresolvedEffect bool
}

type branchingSSAEffectPoint struct {
	block *ssa.BasicBlock
	idx   int
	pos   token.Pos
}

type branchingSSAValidationProof struct {
	invocation   protocolValidationInvocation
	callBlock    *ssa.BasicBlock
	callIdx      int
	ifBlock      *ssa.BasicBlock
	nilBranch    *ssa.BasicBlock
	nonNilBranch *ssa.BasicBlock
	errorSlot    int
}

func buildBranchingSSAProtocolSummaryForSlot(
	pass *analysis.Pass,
	ssaRes *ssaResult,
	fn *ssa.Function,
	slot calleeTargetSlot,
) ([]ProtocolSummaryEffectFact, bool) {
	if !ssaFunctionHasSupportedInstructions(fn) {
		return nil, false
	}
	param, ok := ssaParamForCalleeSlot(fn, slot)
	if !ok {
		return nil, false
	}
	aliases := cachedProtocolAliases(ssaRes, fn)
	if aliases == nil || aliases.interner == nil {
		return nil, false
	}
	interner := aliases.interner
	paramID, found := interner.lookupValue(param)
	if !found || paramID == 0 {
		return nil, false
	}
	invocations := collectProtocolValidationInvocations(fn, interner)
	validateByInstr := make(map[ssa.Instruction]protocolValidationInvocation, len(invocations))
	for _, inv := range invocations {
		validateByInstr[inv.Call] = inv
	}

	state := &branchingSSASummaryState{
		param:           param,
		paramID:         paramID,
		paramIsPtr:      ssaValueHasPointerType(param),
		paramIsMutable:  protocolTypeMayShareMutableIdentity(param.Type(), make(map[types.Type]bool)),
		interner:        interner,
		aliases:         aliases,
		validateByInstr: validateByInstr,
	}
	state.identifyLocalSpillAlloc(fn)
	blocks := reachableSSABlocks(fn)
	for _, block := range blocks {
		for idx, instr := range block.Instrs {
			if !state.inspectInstruction(pass, block, idx, instr) {
				return nil, false
			}
		}
	}
	if state.unresolvedEffect {
		return nil, false
	}

	return state.finalize(fn, slot, invocations)
}

func (s *branchingSSASummaryState) identifyLocalSpillAlloc(fn *ssa.Function) {
	if fn == nil || len(fn.Blocks) == 0 || fn.Blocks[0] == nil {
		return
	}
	entry := fn.Blocks[0]
	for _, instr := range entry.Instrs {
		store, ok := instr.(*ssa.Store)
		if !ok || store.Val != s.param {
			continue
		}
		alloc, ok := store.Addr.(*ssa.Alloc)
		if !ok || s.spillAllocFound {
			continue
		}
		s.localSpillAlloc = alloc
		s.spillAllocFound = true
		if s.localParamAllocs == nil {
			s.localParamAllocs = make(map[ssa.Value]bool)
		}
		s.localParamAllocs[alloc] = true
	}
}

func (s *branchingSSASummaryState) valueSharesParamIdentity(instr ssa.Instruction, val ssa.Value) (mustMatch, anyMatch, ambiguous bool) {
	if val == nil || instr == nil {
		return false, false, false
	}
	if val == s.param {
		return true, true, false
	}
	resVal, res := s.aliases.resolveBefore(instr, val)
	if res == protocolAliasMust && resVal == s.paramID {
		return true, true, false
	}
	if res == protocolAliasAmbiguous && s.aliases.mayAliasBefore(instr, val, s.paramID) {
		return false, true, true
	}
	if ssaValueHasPointerType(val) {
		pointee, pRes := s.aliases.resolvePointeeBefore(instr, val)
		if pRes == protocolAliasMust && pointee == s.paramID {
			return true, true, false
		}
		if pRes == protocolAliasAmbiguous && s.aliases.pointeeMayAliasBefore(instr, val, s.paramID) {
			return false, true, true
		}
	}
	if loaded, ok := val.(*ssa.UnOp); ok && loaded.Op == token.MUL {
		m, a, amb := s.valueSharesParamIdentity(instr, loaded.X)
		if m || a || amb {
			return m, a, amb
		}
	}
	if protocolSSAAddrSharesReceiver(val, s.param) ||
		(s.localSpillAlloc != nil && protocolSSAAddrSharesReceiver(val, s.localSpillAlloc)) ||
		protocolValueDerivedFrom(val, s.param, make(map[ssa.Value]bool)) {
		return false, true, false
	}
	return false, false, false
}

func (s *branchingSSASummaryState) valueInvolvesMemoryCopy(val ssa.Value, seen map[ssa.Value]bool) bool {
	if val == nil || seen[val] {
		return false
	}
	seen[val] = true
	switch typed := val.(type) {
	case *ssa.UnOp:
		return typed.Op == token.MUL
	case *ssa.Field:
		return s.valueInvolvesMemoryCopy(typed.X, seen)
	case *ssa.Phi:
		for _, edge := range typed.Edges {
			if s.valueInvolvesMemoryCopy(edge, seen) {
				return true
			}
		}
	case *ssa.ChangeType:
		return s.valueInvolvesMemoryCopy(typed.X, seen)
	case *ssa.ChangeInterface:
		return s.valueInvolvesMemoryCopy(typed.X, seen)
	case *ssa.MakeInterface:
		return s.valueInvolvesMemoryCopy(typed.X, seen)
	}
	if s.localSpillAlloc != nil && val != s.localSpillAlloc && s.localParamAllocs[val] {
		return true
	}
	return false
}

func (s *branchingSSASummaryState) addrWritesThroughParam(instr ssa.Instruction, addr ssa.Value) (throughParam, localReassign, ambiguous bool) {
	if addr == nil || instr == nil {
		return false, false, false
	}
	if s.localSpillAlloc != nil && protocolSSAAddrSharesReceiver(addr, s.localSpillAlloc) {
		if store, ok := instr.(*ssa.Store); ok && addr == s.localSpillAlloc &&
			store.Val == s.param && store.Block() != nil && store.Block().Index == 0 {
			return false, false, false
		}
		return false, true, false
	}
	if s.paramIsPtr || s.paramIsMutable {
		if addr == s.param {
			return true, false, false
		}
		resVal, valRes := s.aliases.resolveBefore(instr, addr)
		if valRes == protocolAliasAmbiguous && s.aliases.mayAliasBefore(instr, addr, s.paramID) {
			return false, false, true
		}
		if valRes == protocolAliasMust && resVal == s.paramID {
			return true, false, false
		}
		base := ssaEscapeRoot(addr)
		if base != addr {
			baseVal, baseRes := s.aliases.resolveBefore(instr, base)
			if baseRes == protocolAliasAmbiguous && s.aliases.mayAliasBefore(instr, base, s.paramID) {
				return false, false, true
			}
			if baseRes == protocolAliasMust && baseVal == s.paramID {
				return true, false, false
			}
		}
		pointee, res := s.aliases.resolvePointeeBefore(instr, addr)
		if res == protocolAliasAmbiguous && s.aliases.pointeeMayAliasBefore(instr, addr, s.paramID) {
			return false, false, true
		}
		if res == protocolAliasMust && pointee == s.paramID {
			return true, false, false
		}
		if protocolSSAAddrSharesReceiver(addr, s.param) {
			return true, false, false
		}
	}
	return false, false, false
}

func (s *branchingSSASummaryState) valueTouchesParamOrContainer(instr ssa.Instruction, val ssa.Value) (directMatch, containerMatch, amb bool) {
	if val == nil {
		return false, false, false
	}
	_, directMatch, amb = s.valueSharesParamIdentity(instr, val)
	if amb {
		return false, false, true
	}
	containerMatch = s.valueTouchesContainerRoot(val) ||
		protocolSSASliceArgMayContainReceiver(val, s.param) ||
		(s.localSpillAlloc != nil && protocolSSASliceArgMayContainReceiver(val, s.localSpillAlloc))
	return directMatch, containerMatch, false
}

func (s *branchingSSASummaryState) inspectInstruction(
	pass *analysis.Pass,
	block *ssa.BasicBlock,
	idx int,
	instr ssa.Instruction,
) bool {
	if _, isDebug := instr.(*ssa.DebugRef); isDebug {
		return true
	}
	switch typed := instr.(type) {
	case *ssa.Store:
		if s.localSpillAlloc != nil && typed.Addr == s.localSpillAlloc && typed.Val == s.param &&
			block != nil && block.Index == 0 {
			return true
		}
		throughParam, localReassign, amb := s.addrWritesThroughParam(instr, typed.Addr)
		if amb || localReassign {
			return false
		}
		if throughParam {
			s.recordMutation(block, idx)
			return true
		}
		if isReadOnlyVarargsTmpStore(typed.Addr) {
			return true
		}
		directMatch, containerMatch, valAmb := s.valueTouchesParamOrContainer(instr, typed.Val)
		if valAmb {
			return false
		}
		base := ssaContainerBase(typed.Addr)
		if alloc, isAlloc := base.(*ssa.Alloc); isAlloc {
			if s.localParamAllocs[alloc] || s.containerRoots[alloc] {
				if !s.localParamAllocs[alloc] && (directMatch || containerMatch) && typed.Addr != alloc {
					// Initial field population into an outer container (e.g. &Handler{config: cfg})
					// is tracked via containerRoots rather than as a local copy mutation.
				} else if s.localParamAllocs[alloc] {
					s.mutatedLocalCopy = true
				}
			}
			if (directMatch || containerMatch) && typed.Addr == alloc && ssaAllocElemMatchesParam(alloc, s.param) {
				if s.localParamAllocs == nil {
					s.localParamAllocs = make(map[ssa.Value]bool)
				}
				s.localParamAllocs[alloc] = true
			}
		}
		if directMatch || containerMatch {
			s.hasNonDebugRef = true
			s.recordContainerRoot(typed.Addr)
			if s.storeEscapesValue(typed.Addr) {
				s.escapes = append(s.escapes, branchingSSAEffectPoint{block: block, idx: idx, pos: typed.Pos()})
			}
		}
		return true

	case *ssa.MapUpdate:
		throughParam, _, amb := s.addrWritesThroughParam(instr, typed.Map)
		if amb {
			return false
		}
		if throughParam {
			s.recordMutation(block, idx)
		}
		valDirect, valContainer, valAmb := s.valueTouchesParamOrContainer(instr, typed.Value)
		keyDirect, keyContainer, keyAmb := s.valueTouchesParamOrContainer(instr, typed.Key)
		if valAmb || keyAmb {
			return false
		}
		if valDirect || valContainer || keyDirect || keyContainer {
			s.hasNonDebugRef = true
			s.recordContainerRoot(typed.Map)
			if s.mapEscapesValue(typed.Map) {
				s.escapes = append(s.escapes, branchingSSAEffectPoint{block: block, idx: idx, pos: typed.Pos()})
			}
		}
		return true

	case *ssa.Send:
		directMatch, containerMatch, valAmb := s.valueTouchesParamOrContainer(instr, typed.X)
		if valAmb {
			return false
		}
		if directMatch || containerMatch {
			s.hasNonDebugRef = true
			s.escapes = append(s.escapes, branchingSSAEffectPoint{block: block, idx: idx, pos: typed.Pos()})
		}
		return true

	case *ssa.Return:
		for _, res := range typed.Results {
			directMatch, containerMatch, valAmb := s.valueTouchesParamOrContainer(instr, res)
			if valAmb {
				return false
			}
			if directMatch {
				s.hasNonDebugRef = true
				s.returnsParamVal = true
			}
			if containerMatch {
				s.hasNonDebugRef = true
				s.consumes = append(s.consumes, branchingSSAEffectPoint{block: block, idx: idx, pos: typed.Pos()})
			}
		}
		return true

	case ssa.CallInstruction:
		return s.inspectCallInstruction(pass, block, idx, typed)

	default:
		for _, op := range instr.Operands(nil) {
			if op == nil || *op == nil {
				continue
			}
			if *op == s.param || (s.localSpillAlloc != nil && *op == s.localSpillAlloc) {
				s.hasNonDebugRef = true
				break
			}
		}
		return true
	}
}

func (s *branchingSSASummaryState) recordContainerRoot(addr ssa.Value) {
	root := ssaContainerBase(addr)
	if root == nil || root == s.param || root == s.localSpillAlloc {
		return
	}
	if s.containerRoots == nil {
		s.containerRoots = make(map[ssa.Value]bool)
	}
	s.containerRoots[root] = true
}

func (s *branchingSSASummaryState) storeEscapesValue(addr ssa.Value) bool {
	if addr == nil {
		return false
	}
	if s.localSpillAlloc != nil && addr == s.localSpillAlloc {
		return false
	}
	root := ssaEscapeRoot(addr)
	if _, isGlobal := root.(*ssa.Global); isGlobal {
		return true
	}
	if otherParam, isParam := root.(*ssa.Parameter); isParam && otherParam != s.param {
		return true
	}
	if alloc, isAlloc := root.(*ssa.Alloc); isAlloc && !alloc.Heap {
		return false
	}
	return s.paramIsMutable && protocolSSAGlobalOrHeapAddr(addr)
}

func (s *branchingSSASummaryState) mapEscapesValue(m ssa.Value) bool {
	if m == nil {
		return false
	}
	root := ssaEscapeRoot(m)
	if _, isGlobal := root.(*ssa.Global); isGlobal {
		return true
	}
	if otherParam, isParam := root.(*ssa.Parameter); isParam && otherParam != s.param {
		return true
	}
	return protocolSSAGlobalOrHeapAddr(m) || protocolSSAGlobalOrHeapAddr(root)
}

func (s *branchingSSASummaryState) inspectCallInstruction(
	pass *analysis.Pass,
	block *ssa.BasicBlock,
	idx int,
	call ssa.CallInstruction,
) bool {
	common := call.Common()
	if common == nil {
		return false
	}
	if inv, isValidate := s.validateByInstr[call]; isValidate {
		mustMatch, anyMatch, amb := s.valueSharesParamIdentity(call, inv.Receiver)
		if amb {
			return false
		}
		if mustMatch || anyMatch {
			s.hasNonDebugRef = true
			return true
		}
	}
	if builtin, isBuiltin := common.Value.(*ssa.Builtin); isBuiltin {
		for _, arg := range common.Args {
			directMatch, containerMatch, amb := s.valueTouchesParamOrContainer(call, arg)
			if amb {
				return false
			}
			if !directMatch && !containerMatch {
				continue
			}
			s.hasNonDebugRef = true
			switch builtin.Name() {
			case "len", "cap":
				if directMatch {
					s.hasSafeRead = true
				}
			default:
				return false
			}
		}
		return true
	}

	readOnlyStdlib := isKnownSSANonEscapingReadOnlyStdlibCall(common)
	displayMethod := isSSASafeValueDisplayMethod(common)

	touchesParam := false
	touchesMutable := false
	argMatches := make([]bool, len(common.Args))
	for argIdx, arg := range common.Args {
		directMatch, containerMatch, amb := s.valueTouchesParamOrContainer(call, arg)
		if amb {
			return false
		}
		if !directMatch && !containerMatch {
			continue
		}
		argMatches[argIdx] = true
		touchesParam = true
		s.hasNonDebugRef = true
		if containerMatch || protocolValueMayCarryMutableIdentity(arg) {
			touchesMutable = true
		}
	}
	if !touchesParam {
		return true
	}
	if (readOnlyStdlib && !s.paramIsMutable && !touchesMutable) || displayMethod {
		s.hasSafeRead = true
		return true
	}
	if touchesMutable || s.paramIsMutable {
		if callee := common.StaticCallee(); callee != nil {
			if calleeObj, ok := callee.Object().(*types.Func); ok && pass != nil && pass.ImportObjectFact != nil {
				fact := &ProtocolSummaryFact{}
				if pass.ImportObjectFact(calleeObj, fact) && validateProtocolSummaryFact(fact, calleeObj) == protocolSummaryFactValid {
					return applyImportedEffectsToBranchingState(s, block, idx, call, common, fact, argMatches)
				}
			}
		}
		s.unresolvedEffect = true
		return false
	}
	s.consumes = append(s.consumes, branchingSSAEffectPoint{block: block, idx: idx, pos: call.Pos()})
	return true
}

func (s *branchingSSASummaryState) valueTouchesContainerRoot(val ssa.Value) bool {
	if len(s.containerRoots) == 0 || val == nil {
		return false
	}
	return s.valueTouchesContainerRootRec(val, make(map[ssa.Value]bool))
}

func (s *branchingSSASummaryState) valueTouchesContainerRootRec(val ssa.Value, seen map[ssa.Value]bool) bool {
	if val == nil || seen[val] {
		return false
	}
	seen[val] = true
	for root := range s.containerRoots {
		if protocolSSAAddrSharesReceiver(val, root) ||
			protocolValueDerivedFrom(val, root, make(map[ssa.Value]bool)) {
			return true
		}
	}
	switch typed := val.(type) {
	case *ssa.Slice:
		return s.valueTouchesContainerRootRec(typed.X, seen)
	case *ssa.MakeInterface:
		return s.valueTouchesContainerRootRec(typed.X, seen)
	case *ssa.ChangeType:
		return s.valueTouchesContainerRootRec(typed.X, seen)
	case *ssa.ChangeInterface:
		return s.valueTouchesContainerRootRec(typed.X, seen)
	case *ssa.Convert:
		return s.valueTouchesContainerRootRec(typed.X, seen)
	case *ssa.UnOp:
		if typed.Op == token.MUL {
			return s.valueTouchesContainerRootRec(typed.X, seen)
		}
	case *ssa.Phi:
		for _, edge := range typed.Edges {
			if s.valueTouchesContainerRootRec(edge, seen) {
				return true
			}
		}
	}
	return false
}

func applyImportedEffectsToBranchingState(
	s *branchingSSASummaryState,
	block *ssa.BasicBlock,
	idx int,
	call ssa.CallInstruction,
	common *ssa.CallCommon,
	fact *ProtocolSummaryFact,
	argMatches []bool,
) bool {
	for _, effect := range fact.Effects {
		if effect.Kind == protocolSummaryEffectPure || effect.Kind == protocolSummaryEffectTerminal {
			continue
		}
		slotArgIdx := effect.TargetSlot
		if effect.TargetKind == protocolSummaryTargetParameter && common.Signature() != nil && common.Signature().Recv() != nil {
			slotArgIdx++
		}
		if effect.TargetKind == protocolSummaryTargetReceiver {
			slotArgIdx = 0
		}
		if effect.TargetKind != protocolSummaryTargetReceiver && effect.TargetKind != protocolSummaryTargetParameter {
			continue
		}
		if slotArgIdx < 0 || slotArgIdx >= len(common.Args) {
			return false
		}
		if slotArgIdx >= len(argMatches) || !argMatches[slotArgIdx] {
			continue
		}
		switch effect.Kind {
		case protocolSummaryEffectPreserve:
			s.hasSafeRead = true
		case protocolSummaryEffectConsume:
			s.consumes = append(s.consumes, branchingSSAEffectPoint{block: block, idx: idx, pos: call.Pos()})
		case protocolSummaryEffectEscape:
			s.escapes = append(s.escapes, branchingSSAEffectPoint{block: block, idx: idx, pos: call.Pos()})
		case protocolSummaryEffectMutate, protocolSummaryEffectReplace:
			s.recordMutation(block, idx)
		default:
			return false
		}
	}
	return true
}

func (s *branchingSSASummaryState) recordMutation(block *ssa.BasicBlock, idx int) {
	s.hasMutation = true
	s.hasNonDebugRef = true
	s.mutations = append(s.mutations, branchingSSAEffectPoint{block: block, idx: idx})
}

func (s *branchingSSASummaryState) findValidationProof(
	fn *ssa.Function,
	invocations []protocolValidationInvocation,
) (*branchingSSAValidationProof, bool) {
	if fn == nil || fn.Signature == nil || fn.Signature.Results() == nil {
		return nil, true
	}
	var matching []protocolValidationInvocation
	for _, inv := range invocations {
		if inv.Call == nil || inv.Call.Block() == nil || inv.Result == nil {
			continue
		}
		mustMatch, anyMatch, amb := s.valueSharesParamIdentity(inv.Call, inv.Receiver)
		if amb {
			return nil, false
		}
		if mustMatch {
			matching = append(matching, inv)
		} else if anyMatch {
			return nil, false
		}
	}
	if len(matching) == 0 {
		return nil, true
	}
	if s.mutatedLocalCopy && !s.paramIsPtr {
		return nil, false
	}
	for _, inv := range matching {
		if protocolSSAReceiverMutatedAfterCall(fn, inv.Call, inv.Receiver) {
			continue
		}
		if s.hasMutation {
			if s.valueInvolvesMemoryCopy(inv.Receiver, make(map[ssa.Value]bool)) {
				continue
			}
			if !s.allMutationsStrictlyBeforeCall(inv.Call) {
				continue
			}
		}
		for errorSlot := range fn.Signature.Results().Len() {
			if !isErrorType(fn.Signature.Results().At(errorSlot).Type()) {
				continue
			}
			ifBlock, nilBranch, nonNilBranch := protocolValidationGuardBlocks(fn, inv.Result)
			if ssaReturnProvenValidatedByInvocation(fn, inv, errorSlot, ifBlock, nilBranch, nonNilBranch) {
				return &branchingSSAValidationProof{
					invocation:   inv,
					callBlock:    inv.Call.Block(),
					callIdx:      ssaInstrIndexInBlock(inv.Call.Block(), inv.Call),
					ifBlock:      ifBlock,
					nilBranch:    nilBranch,
					nonNilBranch: nonNilBranch,
					errorSlot:    errorSlot,
				}, true
			}
		}
	}
	return nil, true
}

func (s *branchingSSASummaryState) allMutationsStrictlyBeforeCall(call ssa.CallInstruction) bool {
	for _, mut := range s.mutations {
		if !ssaMutationStrictlyBeforeCall(mut.block, mut.idx, call) {
			return false
		}
	}
	return true
}

func (s *branchingSSASummaryState) finalize(
	fn *ssa.Function,
	slot calleeTargetSlot,
	invocations []protocolValidationInvocation,
) ([]ProtocolSummaryEffectFact, bool) {
	proof, ok := s.findValidationProof(fn, invocations)
	if !ok {
		return nil, false
	}
	targetKind, targetSlot := protocolSummaryTargetForCalleeSlot(slot)
	var preValidation []ProtocolSummaryEffectFact
	var postValidation []ProtocolSummaryEffectFact

	if s.hasMutation {
		if proof != nil && !s.allMutationsStrictlyBeforeCall(proof.invocation.Call) {
			proof = nil
		}
		preValidation = append(preValidation, newProtocolTargetSummaryEffect(protocolSummaryEffectMutate, targetKind, targetSlot))
	}

	for _, esc := range s.escapes {
		eff := newProtocolTargetSummaryEffect(protocolSummaryEffectEscape, targetKind, targetSlot)
		if proof == nil {
			preValidation = append(preValidation, eff)
			continue
		}
		after, ambig := pointStrictlyAfterValidation(proof, esc)
		if ambig {
			return nil, false
		}
		if after {
			postValidation = append(postValidation, eff)
		} else {
			preValidation = append(preValidation, eff)
		}
	}

	for _, con := range s.consumes {
		eff := newProtocolTargetSummaryEffect(protocolSummaryEffectConsume, targetKind, targetSlot)
		if proof == nil {
			preValidation = append(preValidation, eff)
			continue
		}
		after, ambig := pointStrictlyAfterValidation(proof, con)
		if ambig {
			return nil, false
		}
		if after {
			postValidation = append(postValidation, eff)
		} else {
			preValidation = append(preValidation, eff)
		}
	}

	effects := make([]ProtocolSummaryEffectFact, 0, 4)
	for _, eff := range preValidation {
		effects = appendUniqueProtocolSummaryEffect(effects, eff)
	}
	if proof != nil {
		effects = appendUniqueProtocolSummaryEffect(
			effects,
			newProtocolSummaryEffect(targetKind, targetSlot, proof.errorSlot),
		)
	}
	for _, eff := range postValidation {
		effects = appendUniqueProtocolSummaryEffect(effects, eff)
	}

	if len(effects) == 0 {
		if s.returnsParamVal {
			return nil, false
		}
		if !s.hasNonDebugRef && ssaFunctionNoSideEffects(fn) {
			return []ProtocolSummaryEffectFact{newProtocolCallSummaryEffect(protocolSummaryEffectPure)}, true
		}
		if s.hasSafeRead || !s.hasNonDebugRef {
			return []ProtocolSummaryEffectFact{newProtocolTargetSummaryEffect(protocolSummaryEffectPreserve, targetKind, targetSlot)}, true
		}
		return nil, false
	}
	return effects, true
}

// SPDX-License-Identifier: MPL-2.0

package goplint

import (
	"cmp"
	"go/token"
	"go/types"
	"slices"

	"golang.org/x/tools/go/ssa"
)

const (
	protocolAliasUnknown protocolAliasResolution = iota
	protocolAliasMust
	protocolAliasAmbiguous
)

type (
	protocolAliasResolution uint8

	protocolAliasSnapshot struct {
		must            map[protocolIdentity]protocolIdentity
		ambiguous       map[protocolIdentity]struct{}
		possible        map[protocolIdentity]map[protocolIdentity]struct{}
		memoryMust      map[protocolIdentity]protocolIdentity
		memoryAmbiguous map[protocolIdentity]struct{}
		memoryPossible  map[protocolIdentity]map[protocolIdentity]struct{}
	}

	protocolAliasAnalysis struct {
		interner *protocolIdentityInterner
		before   map[ssa.Instruction]protocolAliasSnapshot
	}
)

func analyzeProtocolAliases(fn *ssa.Function, interner *protocolIdentityInterner) *protocolAliasAnalysis {
	analysis := &protocolAliasAnalysis{
		interner: interner,
		before:   make(map[ssa.Instruction]protocolAliasSnapshot),
	}
	if fn == nil || interner == nil || len(fn.Blocks) == 0 {
		return analysis
	}

	blocks := slices.Clone(fn.Blocks)
	slices.SortFunc(blocks, func(left, right *ssa.BasicBlock) int {
		return cmp.Compare(left.Index, right.Index)
	})
	out := make(map[*ssa.BasicBlock]protocolAliasSnapshot, len(blocks))
	reached := make(map[*ssa.BasicBlock]bool, len(blocks))
	queue := slices.Clone(blocks)
	inQueue := make(map[*ssa.BasicBlock]bool, len(blocks))
	for _, block := range queue {
		inQueue[block] = true
	}

	for len(queue) > 0 {
		block := queue[0]
		queue = queue[1:]
		inQueue[block] = false

		state, ok := protocolAliasInputState(fn, block, out, reached, interner)
		if !ok {
			continue
		}
		reached[block] = true
		for _, instruction := range block.Instrs {
			analysis.before[instruction] = state.clone()
			state = transferProtocolAliasInstruction(state, instruction, block, out, reached, interner)
		}
		if previous, exists := out[block]; exists && previous.equal(state) {
			continue
		}
		out[block] = state
		for _, successor := range block.Succs {
			if !inQueue[successor] {
				queue = append(queue, successor)
				inQueue[successor] = true
			}
		}
	}

	preInternProtocolFunctionValues(fn, interner)
	return analysis
}

func preInternProtocolFunctionValues(fn *ssa.Function, interner *protocolIdentityInterner) {
	if fn == nil || interner == nil || interner.frozen {
		return
	}
	for _, parameter := range fn.Params {
		if parameter != nil {
			interner.internValue(parameter)
		}
	}
	for _, freeVar := range fn.FreeVars {
		if freeVar != nil {
			interner.internValue(freeVar)
		}
	}
	var ops [8]*ssa.Value
	for _, block := range fn.Blocks {
		if block == nil {
			continue
		}
		for _, instruction := range block.Instrs {
			if value, ok := instruction.(ssa.Value); ok {
				interner.internValue(value)
			}
			for _, op := range instruction.Operands(ops[:0]) {
				if op != nil && *op != nil {
					interner.internValue(*op)
				}
			}
		}
	}
}

func (a *protocolAliasAnalysis) resolveBefore(instruction ssa.Instruction, value ssa.Value) (protocolIdentity, protocolAliasResolution) {
	if a == nil || a.interner == nil || instruction == nil || value == nil {
		return 0, protocolAliasUnknown
	}
	snapshot, ok := a.before[instruction]
	if !ok {
		return 0, protocolAliasUnknown
	}
	identity, found := a.interner.lookupValue(value)
	if !found {
		return 0, protocolAliasUnknown
	}
	return snapshot.resolve(identity)
}

func (a *protocolAliasAnalysis) uncertaintyBefore(instruction ssa.Instruction, value ssa.Value) protocolUncertaintySet {
	_, resolution := a.resolveBefore(instruction, value)
	if resolution == protocolAliasAmbiguous {
		return protocolUncertaintyAmbiguousIdentity
	}
	return 0
}

func (a *protocolAliasAnalysis) resolvePointeeBefore(
	instruction ssa.Instruction,
	address ssa.Value,
) (protocolIdentity, protocolAliasResolution) {
	if a == nil || a.interner == nil || instruction == nil || address == nil {
		return 0, protocolAliasUnknown
	}
	snapshot, ok := a.before[instruction]
	if !ok {
		return 0, protocolAliasUnknown
	}
	identity, found := a.interner.lookupValue(address)
	if !found {
		return 0, protocolAliasUnknown
	}
	return snapshot.resolveMemory(identity)
}

func (a *protocolAliasAnalysis) mayAliasBefore(
	instruction ssa.Instruction,
	value ssa.Value,
	object protocolIdentity,
) bool {
	if a == nil || a.interner == nil || instruction == nil || value == nil || object == 0 {
		return false
	}
	snapshot, ok := a.before[instruction]
	if !ok {
		return false
	}
	identity, found := a.interner.lookupValue(value)
	if !found {
		return false
	}
	return snapshot.mayResolveTo(identity, object)
}

func (a *protocolAliasAnalysis) pointeeMayAliasBefore(
	instruction ssa.Instruction,
	address ssa.Value,
	object protocolIdentity,
) bool {
	if a == nil || a.interner == nil || instruction == nil || address == nil || object == 0 {
		return false
	}
	snapshot, ok := a.before[instruction]
	if !ok {
		return false
	}
	identity, found := a.interner.lookupValue(address)
	if !found {
		return false
	}
	objects, bounded, ambiguous := snapshot.memoryState(identity)
	if bounded {
		return slices.Contains(objects, object)
	}
	return ambiguous
}

func protocolAliasInputState(
	fn *ssa.Function,
	block *ssa.BasicBlock,
	out map[*ssa.BasicBlock]protocolAliasSnapshot,
	reached map[*ssa.BasicBlock]bool,
	interner *protocolIdentityInterner,
) (protocolAliasSnapshot, bool) {
	if block == fn.Blocks[0] {
		state := newProtocolAliasSnapshot()
		for _, parameter := range fn.Params {
			identity := interner.internValue(parameter)
			state.bind(identity, identity)
		}
		for _, freeVar := range fn.FreeVars {
			identity := interner.internValue(freeVar)
			state.bind(identity, identity)
		}
		return state, true
	}

	predecessors := slices.Clone(block.Preds)
	slices.SortFunc(predecessors, func(left, right *ssa.BasicBlock) int {
		return cmp.Compare(left.Index, right.Index)
	})
	var state protocolAliasSnapshot
	hasReachedPredecessor := false
	for _, predecessor := range predecessors {
		if !reached[predecessor] {
			continue
		}
		if !hasReachedPredecessor {
			state = out[predecessor].clone()
			hasReachedPredecessor = true
			continue
		}
		state = state.join(out[predecessor])
	}
	return state, hasReachedPredecessor
}

func transferProtocolAliasInstruction(
	state protocolAliasSnapshot,
	instruction ssa.Instruction,
	block *ssa.BasicBlock,
	out map[*ssa.BasicBlock]protocolAliasSnapshot,
	reached map[*ssa.BasicBlock]bool,
	interner *protocolIdentityInterner,
) protocolAliasSnapshot {
	if store, ok := instruction.(*ssa.Store); ok {
		if _, isConst := store.Val.(*ssa.Const); isConst {
			valID := interner.internValue(store.Val)
			state.bind(valID, valID)
		}
		state.store(interner.internValue(store.Addr), interner.internValue(store.Val))
		state.copyStructFieldCellsOnStore(store, interner)
		if protocolAliasStoreEscapes(store) {
			state.escapeProtocolValue(store.Val, interner)
		}
		return state
	}
	if send, ok := instruction.(*ssa.Send); ok {
		state.escapeProtocolValue(send.X, interner)
		return state
	}
	if update, ok := instruction.(*ssa.MapUpdate); ok {
		state.escapeProtocolValue(update.Key, interner)
		state.escapeProtocolValue(update.Value, interner)
		return state
	}
	if goCall, ok := instruction.(*ssa.Go); ok {
		state.escapeCallArguments(goCall.Common(), interner)
		return state
	}
	if deferCall, ok := instruction.(*ssa.Defer); ok {
		state.invalidateIndirectPointerCallArgs(deferCall.Common(), interner)
		return state
	}
	if returned, ok := instruction.(*ssa.Return); ok {
		for _, result := range returned.Results {
			state.escapeProtocolValue(result, interner)
		}
		return state
	}
	value, ok := instruction.(ssa.Value)
	if !ok {
		return state
	}
	if callInstr, ok := instruction.(ssa.CallInstruction); ok {
		state.invalidateIndirectPointerCallArgs(callInstr.Common(), interner)
	}
	identity := interner.internValue(value)
	if closure, ok := value.(*ssa.MakeClosure); ok && protocolClosureEscapes(closure) {
		for _, binding := range closure.Bindings {
			state.escapeProtocolValue(binding, interner)
		}
	}
	if field, ok := value.(*ssa.FieldAddr); ok {
		base := interner.internValue(field.X)
		state.bindDerivedAddress(identity, base, func(object protocolIdentity) protocolIdentity {
			return interner.internFieldAddress(
				object,
				field.Field,
				protocolStaticFieldName(field.X.Type(), field.Field),
				field.Pos(),
			)
		}, interner.identityIsFreshAllocation)
		return state
	}
	if indexed, ok := value.(*ssa.IndexAddr); ok {
		index, isStatic := protocolStaticIndex(indexed.Index)
		if !isStatic {
			state.markAmbiguous(identity)
			return state
		}
		base := interner.internValue(indexed.X)
		state.bindDerivedAddress(identity, base, func(object protocolIdentity) protocolIdentity {
			return interner.internIndexAddress(object, index, indexed.Pos())
		}, interner.identityIsFreshAllocation)
		return state
	}
	if phi, ok := value.(*ssa.Phi); ok {
		return transferProtocolPhi(state, identity, phi, block, out, reached, interner)
	}
	if load, ok := value.(*ssa.UnOp); ok && load.Op == token.MUL {
		state.load(identity, interner.internValue(load.X))
		state.snapshotStructFieldCellsOnLoad(identity, load, interner)
		return state
	}
	if fieldVal, ok := value.(*ssa.Field); ok {
		root, chain, truncated := unwrapNestedStructFieldChain(fieldVal)
		if !truncated && len(chain) > 0 {
			if load, isLoad := root.(*ssa.UnOp); isLoad && load.Op == token.MUL {
				state.loadNestedStructField(
					identity,
					interner.internValue(load),
					chain,
					interner,
				)
				return state
			}
		}
		state.markAmbiguous(identity)
		return state
	}
	if source, ok := interner.copySource(identity); ok {
		state.copyBinding(identity, source)
		return state
	}
	state.bind(identity, identity)
	return state
}

func (s *protocolAliasSnapshot) bindDerivedAddress(
	identity protocolIdentity,
	base protocolIdentity,
	derive func(protocolIdentity) protocolIdentity,
	isFreshBase func(protocolIdentity) bool,
) {
	if object, resolution := s.resolve(base); resolution == protocolAliasMust {
		derived := derive(object)
		s.initializeFreshCell(derived, object, isFreshBase)
		s.bind(identity, derived)
		return
	}
	objects := s.possibleObjects(base)
	derived := make([]protocolIdentity, 0, len(objects))
	for _, object := range objects {
		cell := derive(object)
		s.initializeFreshCell(cell, object, isFreshBase)
		derived = append(derived, cell)
	}
	s.markAmbiguous(identity, derived...)
}

func (s *protocolAliasSnapshot) initializeFreshCell(
	cell protocolIdentity,
	base protocolIdentity,
	isFreshBase func(protocolIdentity) bool,
) {
	if cell == 0 || isFreshBase == nil || !isFreshBase(base) {
		return
	}
	if _, initialized := s.memoryMust[cell]; initialized {
		return
	}
	if _, ambiguous := s.memoryAmbiguous[cell]; ambiguous {
		return
	}
	s.memoryMust[cell] = cell
}

func protocolAliasStoreEscapes(store *ssa.Store) bool {
	if store == nil || store.Addr == nil {
		return true
	}
	switch address := store.Addr.(type) {
	case *ssa.Global:
		return true
	case *ssa.FieldAddr:
		_, global := address.X.(*ssa.Global)
		return global
	default:
		return false
	}
}

func protocolClosureEscapes(closure *ssa.MakeClosure) bool {
	if closure == nil || closure.Referrers() == nil {
		return true
	}
	for _, referrer := range *closure.Referrers() {
		switch instruction := referrer.(type) {
		case *ssa.DebugRef:
			continue
		case *ssa.Call:
			if instruction.Common() != nil && instruction.Common().Value == closure {
				continue
			}
			return true
		case *ssa.Defer:
			if instruction.Common() != nil && instruction.Common().Value == closure {
				continue
			}
			return true
		default:
			return true
		}
	}
	return false
}

func (s *protocolAliasSnapshot) escapeCallArguments(call *ssa.CallCommon, interner *protocolIdentityInterner) {
	if call == nil {
		return
	}
	if closure, ok := call.Value.(*ssa.MakeClosure); ok {
		for _, binding := range closure.Bindings {
			s.escapeProtocolValue(binding, interner)
		}
	}
	for _, argument := range call.Args {
		s.escapeProtocolValue(unwrapSSACopySource(argument), interner)
	}
}

func (s *protocolAliasSnapshot) escapeProtocolValue(value ssa.Value, interner *protocolIdentityInterner) {
	value = unwrapSSACopySource(value)
	if !protocolValueMayCarryMutableIdentity(value) || interner == nil {
		return
	}
	s.escape(interner.internValue(value))
}

func (s *protocolAliasSnapshot) invalidateIndirectPointerCallArgs(call *ssa.CallCommon, interner *protocolIdentityInterner) {
	if call == nil || interner == nil {
		return
	}
	if _, isValidate := protocolValidateReceiver(call); isValidate {
		return
	}
	if _, isBuiltin := call.Value.(*ssa.Builtin); isBuiltin {
		return
	}
	for _, arg := range call.Args {
		unwrapped := unwrapSSACopySource(arg)
		elemType, ok := ssaArgPointerElemType(unwrapped)
		if !ok {
			continue
		}
		structType, isStruct := types.Unalias(elemType).Underlying().(*types.Struct)
		for _, cell := range s.possibleObjects(interner.internValue(unwrapped)) {
			s.markMemoryAmbiguous(cell)
			if isStruct {
				s.invalidateStructCellsRecursive(cell, structType, 0, interner)
			}
		}
	}
}

func unwrapSSACopySource(value ssa.Value) ssa.Value {
	for value != nil {
		src := protocolCopySource(value)
		if src == nil {
			return value
		}
		value = src
	}
	return value
}

func ssaArgPointerElemType(arg ssa.Value) (types.Type, bool) {
	if arg == nil || arg.Type() == nil {
		return nil, false
	}
	ptr, ok := types.Unalias(arg.Type()).Underlying().(*types.Pointer)
	if !ok || ptr.Elem() == nil {
		return nil, false
	}
	return ptr.Elem(), true
}

func protocolValueMayCarryMutableIdentity(value ssa.Value) bool {
	if value == nil || value.Type() == nil {
		return false
	}
	return protocolTypeMayShareMutableIdentity(value.Type(), make(map[types.Type]bool))
}

func transferProtocolPhi(
	state protocolAliasSnapshot,
	identity protocolIdentity,
	phi *ssa.Phi,
	block *ssa.BasicBlock,
	out map[*ssa.BasicBlock]protocolAliasSnapshot,
	reached map[*ssa.BasicBlock]bool,
	interner *protocolIdentityInterner,
) protocolAliasSnapshot {
	possible := make(map[protocolIdentity]struct{})
	allMust := true
	hasReachedEdge := false
	hasUnbounded := false
	for edgeIndex, edge := range phi.Edges {
		if edgeIndex >= len(block.Preds) || !reached[block.Preds[edgeIndex]] {
			continue
		}
		hasReachedEdge = true
		edgeIdentity := interner.internValue(edge)
		predState := out[block.Preds[edgeIndex]]
		object, resolution := predState.resolve(edgeIdentity)
		if resolution == protocolAliasMust {
			possible[object] = struct{}{}
			continue
		}
		allMust = false
		if resolution == protocolAliasUnknown {
			hasUnbounded = true
			continue
		}
		candidates := predState.possibleObjects(edgeIdentity)
		if len(candidates) == 0 {
			hasUnbounded = true
			continue
		}
		for _, candidate := range candidates {
			possible[candidate] = struct{}{}
		}
	}
	objects := make([]protocolIdentity, 0, len(possible))
	for object := range possible {
		objects = append(objects, object)
	}
	slices.Sort(objects)
	if !hasReachedEdge || hasUnbounded || len(objects) == 0 {
		state.markAmbiguous(identity)
		return state
	}
	if allMust && len(objects) == 1 {
		state.bind(identity, objects[0])
		return state
	}
	state.markAmbiguous(identity, objects...)
	return state
}

func newProtocolAliasSnapshot() protocolAliasSnapshot {
	return protocolAliasSnapshot{
		must:            make(map[protocolIdentity]protocolIdentity),
		ambiguous:       make(map[protocolIdentity]struct{}),
		possible:        make(map[protocolIdentity]map[protocolIdentity]struct{}),
		memoryMust:      make(map[protocolIdentity]protocolIdentity),
		memoryAmbiguous: make(map[protocolIdentity]struct{}),
		memoryPossible:  make(map[protocolIdentity]map[protocolIdentity]struct{}),
	}
}

func (s *protocolAliasSnapshot) bind(identity, object protocolIdentity) {
	s.must[identity] = object
	delete(s.ambiguous, identity)
	delete(s.possible, identity)
}

func (s *protocolAliasSnapshot) markAmbiguous(identity protocolIdentity, objects ...protocolIdentity) {
	delete(s.must, identity)
	s.ambiguous[identity] = struct{}{}
	if len(objects) == 0 {
		delete(s.possible, identity)
		return
	}
	possible := make(map[protocolIdentity]struct{}, len(objects))
	for _, object := range objects {
		if object != 0 {
			possible[object] = struct{}{}
		}
	}
	if len(possible) == 0 {
		delete(s.possible, identity)
		return
	}
	s.possible[identity] = possible
}

func (s *protocolAliasSnapshot) copyBinding(identity, source protocolIdentity) {
	if object, resolution := s.resolve(source); resolution == protocolAliasMust {
		s.bind(identity, object)
		return
	}
	s.markAmbiguous(identity, s.possibleObjects(source)...)
}

func (s *protocolAliasSnapshot) store(address, value protocolIdentity) {
	addressObjects := s.possibleObjects(address)
	if _, resolution := s.resolve(address); resolution == protocolAliasUnknown || len(addressObjects) == 0 {
		for cell := range s.memoryMust {
			s.markMemoryAmbiguous(cell)
		}
		return
	}
	valueObjects := s.possibleObjects(value)
	_, valueResolution := s.resolve(value)
	for _, cell := range addressObjects {
		if len(addressObjects) == 1 && valueResolution == protocolAliasMust && len(valueObjects) == 1 {
			s.memoryMust[cell] = valueObjects[0]
			delete(s.memoryAmbiguous, cell)
			delete(s.memoryPossible, cell)
			continue
		}
		s.markMemoryAmbiguous(cell, valueObjects...)
	}
}

func (s *protocolAliasSnapshot) load(identity, address protocolIdentity) {
	object, resolution := s.resolveMemory(address)
	if resolution == protocolAliasMust {
		s.bind(identity, object)
		return
	}
	if resolution == protocolAliasAmbiguous {
		objects, bounded, _ := s.memoryState(address)
		if bounded {
			s.markAmbiguous(identity, objects...)
		} else {
			s.markAmbiguous(identity)
		}
		return
	}
	s.markAmbiguous(identity)
}

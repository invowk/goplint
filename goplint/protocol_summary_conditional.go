// SPDX-License-Identifier: MPL-2.0

package goplint

import (
	"go/constant"
	"go/token"
	"maps"

	"golang.org/x/tools/go/ssa"
)

func protocolSSASliceContainsDerivedValue(sliceVal, source ssa.Value, seen map[ssa.Value]bool) bool {
	slice, ok := sliceVal.(*ssa.Slice)
	if !ok || slice.X == nil {
		return false
	}
	refs := slice.X.Referrers()
	if refs == nil {
		return false
	}
	type indexStoreInfo struct {
		store      *ssa.Store
		hasConst   bool
		constIndex int64
	}
	var matchingStores []indexStoreInfo
	var allStores []indexStoreInfo
	for _, ref := range *refs {
		switch typedRef := ref.(type) {
		case *ssa.Slice, *ssa.DebugRef:
			continue
		case *ssa.IndexAddr:
			if typedRef.X != slice.X || typedRef.Referrers() == nil {
				continue
			}
			idxVal, hasConst := ssaConstInt64(typedRef.Index)
			idxStoreCount := 0
			for _, idxRef := range *typedRef.Referrers() {
				switch ir := idxRef.(type) {
				case *ssa.DebugRef:
					continue
				case *ssa.UnOp:
					if ir.Op != token.MUL {
						return false
					}
				case *ssa.Store:
					if ir.Addr != typedRef {
						return false
					}
					idxStoreCount++
					info := indexStoreInfo{store: ir, hasConst: hasConst, constIndex: idxVal}
					allStores = append(allStores, info)
					if protocolValueDerivedFrom(ir.Val, source, maps.Clone(seen)) {
						matchingStores = append(matchingStores, info)
					}
				default:
					return false
				}
			}
			if idxStoreCount > 1 {
				return false
			}
		default:
			return false
		}
	}
	if len(matchingStores) == 0 {
		return false
	}
	// Ensure no other store to the same slice slot (or a dynamically indexed
	// store to the same backing array) can overwrite the derived value.
	for _, match := range matchingStores {
		matchOverwritten := false
		for _, other := range allStores {
			if other.store == match.store {
				continue
			}
			if !match.hasConst || !other.hasConst || match.constIndex == other.constIndex {
				matchOverwritten = true
				break
			}
		}
		if !matchOverwritten {
			return true
		}
	}
	return false
}

func ssaConstInt64(v ssa.Value) (int64, bool) {
	c, ok := v.(*ssa.Const)
	if !ok || c.Value == nil {
		return 0, false
	}
	return constant.Int64Val(c.Value)
}

func protocolFunctionValidatesResultConditionally(
	fn *ssa.Function,
	invocation protocolValidationInvocation,
	targetSlot, errorSlot int,
) bool {
	if fn == nil || fn.Signature == nil || fn.Signature.Results() == nil ||
		targetSlot < 0 || errorSlot < 0 || targetSlot == errorSlot ||
		targetSlot >= fn.Signature.Results().Len() || errorSlot >= fn.Signature.Results().Len() ||
		invocation.Call == nil || invocation.Receiver == nil || invocation.Result == nil {
		return false
	}
	if _, isPhi := invocation.Receiver.(*ssa.Phi); isPhi {
		return false
	}
	callBlock := invocation.Call.Block()
	if callBlock == nil {
		return false
	}
	if !isErrorType(fn.Signature.Results().At(errorSlot).Type()) || protocolSSAFunctionHasDefer(fn) {
		return false
	}
	ifBlock, nilBranch, nonNilBranch := protocolValidationGuardBlocks(fn, invocation.Result)
	if protocolSSAReceiverMutatedAfterCall(fn, invocation.Call, invocation.Receiver) {
		return false
	}
	foundReturn := false
	sawSuccessReturn := false
	for _, block := range fn.Blocks {
		for _, instr := range block.Instrs {
			ret, ok := instr.(*ssa.Return)
			if !ok {
				continue
			}
			foundReturn = true
			if targetSlot >= len(ret.Results) || errorSlot >= len(ret.Results) {
				return false
			}
			targetVal := ret.Results[targetSlot]
			errVal := ret.Results[errorSlot]
			if protocolValueDerivedFrom(errVal, invocation.Result, make(map[ssa.Value]bool)) {
				if protocolValueDerivedFrom(targetVal, invocation.Receiver, make(map[ssa.Value]bool)) {
					if !callBlock.Dominates(block) {
						return false
					}
					sawSuccessReturn = true
				}
				continue
			}
			if constructorSSAErrorResultAtReturn(fn, ret, errVal) == protocolErrorResultNonNil {
				continue
			}
			if !protocolValueDerivedFrom(targetVal, invocation.Receiver, make(map[ssa.Value]bool)) {
				return false
			}
			if !callBlock.Dominates(block) || ifBlock == nil || nilBranch == nil ||
				!ifBlock.Dominates(block) || !nilBranch.Dominates(block) ||
				protocolSSABlockReaches(nonNilBranch, block) {
				return false
			}
			errRes := constructorSSAErrorResultAtReturn(fn, ret, errVal)
			if errRes != protocolErrorResultNil {
				return false
			}
			sawSuccessReturn = true
		}
	}
	return foundReturn && sawSuccessReturn
}

func protocolSSAFunctionHasDefer(fn *ssa.Function) bool {
	for _, block := range fn.Blocks {
		for _, instr := range block.Instrs {
			if _, ok := instr.(*ssa.Defer); ok {
				return true
			}
		}
	}
	return false
}

func protocolValidationGuardBlocks(fn *ssa.Function, errVal ssa.Value) (ifBlock, nilBranch, nonNilBranch *ssa.BasicBlock) {
	if fn == nil || errVal == nil {
		return nil, nil, nil
	}
	for _, block := range fn.Blocks {
		if block == nil || len(block.Instrs) == 0 || len(block.Succs) != 2 {
			continue
		}
		branch, ok := block.Instrs[len(block.Instrs)-1].(*ssa.If)
		if !ok {
			continue
		}
		trueRes, falseRes, matches := protocolNilCondition(branch.Cond, errVal)
		if !matches {
			continue
		}
		if trueRes == protocolErrorResultNil && falseRes == protocolErrorResultNonNil {
			return block, block.Succs[0], block.Succs[1]
		}
		if falseRes == protocolErrorResultNil && trueRes == protocolErrorResultNonNil {
			return block, block.Succs[1], block.Succs[0]
		}
	}
	return nil, nil, nil
}

func protocolSSABlockReaches(start, target *ssa.BasicBlock) bool {
	if start == nil || target == nil {
		return false
	}
	seen := make(map[*ssa.BasicBlock]bool)
	queue := []*ssa.BasicBlock{start}
	for len(queue) > 0 {
		block := queue[0]
		queue = queue[1:]
		if block == nil || seen[block] {
			continue
		}
		if block == target {
			return true
		}
		seen[block] = true
		queue = append(queue, block.Succs...)
	}
	return false
}

func protocolSSAReceiverMutatedAfterCall(fn *ssa.Function, call ssa.CallInstruction, recv ssa.Value) bool {
	if call == nil || call.Block() == nil || recv == nil {
		return false
	}
	capturedByClosure := protocolSSAReceiverCapturedByClosure(fn, recv)
	startBlock := call.Block()
	seen := map[*ssa.BasicBlock]bool{startBlock: true}
	queue := []*ssa.BasicBlock{}
	pastCall := false
	for _, instr := range startBlock.Instrs {
		if instr == call {
			pastCall = true
			continue
		}
		if pastCall && protocolSSAInstrMayMutateReceiver(instr, call, recv, capturedByClosure) {
			return true
		}
	}
	queue = append(queue, startBlock.Succs...)
	for len(queue) > 0 {
		block := queue[0]
		queue = queue[1:]
		if block == nil || seen[block] {
			continue
		}
		seen[block] = true
		for _, instr := range block.Instrs {
			if protocolSSAInstrMayMutateReceiver(instr, call, recv, capturedByClosure) {
				return true
			}
		}
		queue = append(queue, block.Succs...)
	}
	return false
}

func protocolSSAReceiverCapturedByClosure(fn *ssa.Function, recv ssa.Value) bool {
	if fn == nil || recv == nil {
		return false
	}
	for _, block := range fn.Blocks {
		if block == nil {
			continue
		}
		for _, instr := range block.Instrs {
			mc, ok := instr.(*ssa.MakeClosure)
			if !ok {
				continue
			}
			for _, binding := range mc.Bindings {
				if protocolSSAAddrSharesReceiver(binding, recv) {
					return true
				}
			}
		}
	}
	return false
}

func protocolSSAInstrMayMutateReceiver(
	instr ssa.Instruction,
	validateCall ssa.CallInstruction,
	recv ssa.Value,
	capturedByClosure bool,
) bool {
	switch typed := instr.(type) {
	case *ssa.Store:
		return protocolSSAAddrSharesReceiver(typed.Addr, recv) ||
			(protocolValueMayCarryMutableIdentity(typed.Val) &&
				protocolSSAAddrSharesReceiver(typed.Val, recv) &&
				protocolSSAGlobalOrHeapAddr(typed.Addr))
	case *ssa.MapUpdate:
		return protocolSSAAddrSharesReceiver(typed.Map, recv)
	case ssa.CallInstruction:
		if typed == validateCall || typed.Common() == nil {
			return false
		}
		if _, ok := protocolValidateReceiver(typed.Common()); ok {
			return false
		}
		if builtin, isBuiltin := typed.Common().Value.(*ssa.Builtin); isBuiltin {
			if builtin.Name() == "len" || builtin.Name() == "cap" {
				return false
			}
			for _, arg := range typed.Common().Args {
				if protocolSSAAddrSharesReceiver(arg, recv) || protocolSSASliceArgMayContainReceiver(arg, recv) {
					return true
				}
			}
			return false
		}
		if capturedByClosure {
			return true
		}
		for _, arg := range typed.Common().Args {
			if (protocolValueMayCarryMutableIdentity(arg) &&
				protocolSSAAddrSharesReceiver(arg, recv)) ||
				protocolSSASliceArgMayContainReceiver(arg, recv) {
				return true
			}
		}
	}
	return false
}

func protocolSSASliceArgMayContainReceiver(arg, recv ssa.Value) bool {
	slice, ok := arg.(*ssa.Slice)
	if !ok || slice.X == nil || slice.X.Referrers() == nil {
		return false
	}
	for _, ref := range *slice.X.Referrers() {
		idx, isIdx := ref.(*ssa.IndexAddr)
		if !isIdx || idx.Referrers() == nil {
			continue
		}
		for _, idxRef := range *idx.Referrers() {
			store, isStore := idxRef.(*ssa.Store)
			if isStore && store.Addr == idx && protocolSSAAddrSharesReceiver(store.Val, recv) {
				return true
			}
		}
	}
	return false
}

func protocolSSAGlobalOrHeapAddr(addr ssa.Value) bool {
	if addr == nil {
		return false
	}
	switch a := addr.(type) {
	case *ssa.Global:
		return true
	case *ssa.FieldAddr:
		return protocolSSAGlobalOrHeapAddr(a.X)
	case *ssa.IndexAddr:
		return protocolSSAGlobalOrHeapAddr(a.X)
	case *ssa.Alloc:
		return a.Heap
	default:
		return false
	}
}

func protocolSSAAddrSharesReceiver(candidate, recv ssa.Value) bool {
	if protocolSSAAddrDerivedFrom(candidate, recv, make(map[ssa.Value]bool)) {
		return true
	}
	if load, ok := recv.(*ssa.UnOp); ok && load.Op == token.MUL {
		if protocolSSAAddrDerivedFrom(candidate, load.X, make(map[ssa.Value]bool)) {
			return true
		}
	}
	return false
}

func protocolSSAAddrDerivedFrom(candidate, root ssa.Value, seen map[ssa.Value]bool) bool {
	if candidate == nil || root == nil || seen[candidate] {
		return false
	}
	if candidate == root {
		return true
	}
	seen[candidate] = true
	switch typed := candidate.(type) {
	case *ssa.Phi:
		for _, edge := range typed.Edges {
			if protocolSSAAddrDerivedFrom(edge, root, maps.Clone(seen)) {
				return true
			}
		}
	case *ssa.FieldAddr:
		return protocolSSAAddrDerivedFrom(typed.X, root, seen)
	case *ssa.Field:
		return protocolSSAAddrDerivedFrom(typed.X, root, seen)
	case *ssa.IndexAddr:
		return protocolSSAAddrDerivedFrom(typed.X, root, seen)
	case *ssa.Slice:
		return protocolSSAAddrDerivedFrom(typed.X, root, seen)
	case *ssa.ChangeType:
		return protocolSSAAddrDerivedFrom(typed.X, root, seen)
	case *ssa.ChangeInterface:
		return protocolSSAAddrDerivedFrom(typed.X, root, seen)
	case *ssa.MakeInterface:
		return protocolSSAAddrDerivedFrom(typed.X, root, seen)
	case *ssa.UnOp:
		if typed.Op == token.MUL {
			if protocolSSAAddrDerivedFrom(typed.X, root, seen) {
				return true
			}
			if typed.X != nil && typed.X.Referrers() != nil {
				for _, ref := range *typed.X.Referrers() {
					store, isStore := ref.(*ssa.Store)
					if isStore && store.Addr == typed.X &&
						protocolSSAAddrDerivedFrom(store.Val, root, maps.Clone(seen)) {
						return true
					}
				}
			}
		}
	}
	return false
}

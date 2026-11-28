// SPDX-License-Identifier: MPL-2.0

package goplint

import (
	"go/token"
	"go/types"

	"golang.org/x/tools/go/ssa"
)

func ssaAllocElemMatchesParam(alloc *ssa.Alloc, param *ssa.Parameter) bool {
	if alloc == nil || param == nil || alloc.Type() == nil || param.Type() == nil {
		return false
	}
	ptr, ok := types.Unalias(alloc.Type()).Underlying().(*types.Pointer)
	if !ok {
		return false
	}
	return types.Identical(ptr.Elem(), param.Type())
}

func ssaContainerBase(addr ssa.Value) ssa.Value {
	cur := addr
	for range 8 {
		switch typed := cur.(type) {
		case *ssa.FieldAddr:
			cur = typed.X
		case *ssa.IndexAddr:
			cur = typed.X
		case *ssa.Slice:
			cur = typed.X
		default:
			return cur
		}
	}
	return cur
}

func ssaEscapeRoot(addr ssa.Value) ssa.Value {
	cur := addr
	for range 8 {
		switch typed := cur.(type) {
		case *ssa.FieldAddr:
			cur = typed.X
		case *ssa.IndexAddr:
			cur = typed.X
		case *ssa.Slice:
			cur = typed.X
		case *ssa.ChangeType:
			cur = typed.X
		case *ssa.ChangeInterface:
			cur = typed.X
		case *ssa.MakeInterface:
			cur = typed.X
		case *ssa.UnOp:
			if typed.Op != token.MUL {
				return cur
			}
			cur = typed.X
		default:
			return cur
		}
	}
	return cur
}

func isReadOnlyVarargsTmpStore(addr ssa.Value) bool {
	idxAddr, ok := addr.(*ssa.IndexAddr)
	if !ok || idxAddr.X == nil || idxAddr.X.Referrers() == nil {
		return false
	}
	sawSlice := false
	for _, ref := range *idxAddr.X.Referrers() {
		switch typed := ref.(type) {
		case *ssa.DebugRef:
			continue
		case *ssa.IndexAddr:
			if typed.Referrers() == nil {
				return false
			}
			for _, iRef := range *typed.Referrers() {
				store, isStore := iRef.(*ssa.Store)
				if !isStore || store.Addr != typed {
					return false
				}
			}
		case *ssa.Slice:
			if typed.Referrers() == nil {
				return false
			}
			for _, sRef := range *typed.Referrers() {
				call, isCall := sRef.(ssa.CallInstruction)
				if !isCall || !isKnownSSANonEscapingReadOnlyStdlibCall(call.Common()) {
					return false
				}
				sawSlice = true
			}
		default:
			return false
		}
	}
	return sawSlice
}

func isKnownSSANonEscapingReadOnlyStdlibCall(common *ssa.CallCommon) bool {
	if common == nil || common.IsInvoke() {
		return false
	}
	callee := common.StaticCallee()
	if callee == nil || callee.Pkg == nil || callee.Pkg.Pkg == nil || callee.Signature == nil || callee.Signature.Recv() != nil {
		return false
	}
	pkgPath := callee.Pkg.Pkg.Path()
	name := callee.Name()
	if (pkgPath == "fmt" && name == "Errorf") || (pkgPath == "errors" && name == "Join") {
		return false
	}
	return isKnownReadOnlyStdlibFunc(pkgPath, name)
}

func isSSASafeValueDisplayMethod(common *ssa.CallCommon) bool {
	if common == nil || common.IsInvoke() {
		return false
	}
	callee := common.StaticCallee()
	if callee == nil || callee.Signature == nil || callee.Signature.Recv() == nil {
		return false
	}
	if protocolTypeMayShareMutableIdentity(callee.Signature.Recv().Type(), make(map[types.Type]bool)) {
		return false
	}
	switch callee.Name() {
	case "String", "Error", "GoString":
		return matchesInterfaceContractSignature(callee.Name(), callee.Signature)
	default:
		return false
	}
}

func ssaReturnProvenValidatedByInvocation(
	fn *ssa.Function,
	inv protocolValidationInvocation,
	errorSlot int,
	ifBlock, nilBranch, nonNilBranch *ssa.BasicBlock,
) bool {
	callBlock := inv.Call.Block()
	if callBlock == nil {
		return false
	}
	foundReturn := false
	sawSuccessReturn := false
	for _, block := range reachableSSABlocks(fn) {
		for _, instr := range block.Instrs {
			ret, ok := instr.(*ssa.Return)
			if !ok {
				continue
			}
			foundReturn = true
			if errorSlot >= len(ret.Results) {
				return false
			}
			errVal := ret.Results[errorSlot]
			if protocolValueDerivedFrom(errVal, inv.Result, make(map[ssa.Value]bool)) {
				if !callBlock.Dominates(block) {
					return false
				}
				sawSuccessReturn = true
				continue
			}
			if constructorSSAErrorResultAtReturn(fn, ret, errVal) == protocolErrorResultNonNil {
				continue
			}
			if !callBlock.Dominates(block) || ifBlock == nil || nilBranch == nil ||
				!ifBlock.Dominates(block) || !nilBranch.Dominates(block) ||
				protocolSSABlockReaches(nonNilBranch, block) {
				return false
			}
			if constructorSSAErrorResultAtReturn(fn, ret, errVal) != protocolErrorResultNil {
				return false
			}
			sawSuccessReturn = true
		}
	}
	return foundReturn && sawSuccessReturn
}

func ssaInstrIndexInBlock(block *ssa.BasicBlock, target ssa.Instruction) int {
	if block == nil || target == nil {
		return -1
	}
	for i, instr := range block.Instrs {
		if instr == target {
			return i
		}
	}
	return -1
}

func ssaMutationStrictlyBeforeCall(mutBlock *ssa.BasicBlock, mutIdx int, call ssa.CallInstruction) bool {
	if mutBlock == nil || call == nil || call.Block() == nil {
		return false
	}
	callBlock := call.Block()
	if mutBlock == callBlock {
		return mutIdx >= 0 && mutIdx < ssaInstrIndexInBlock(callBlock, call)
	}
	return mutBlock.Dominates(callBlock) && !protocolSSABlockReaches(callBlock, mutBlock)
}

func pointStrictlyAfterValidation(proof *branchingSSAValidationProof, pt branchingSSAEffectPoint) (afterVal, ambig bool) {
	if proof == nil || pt.block == nil {
		return false, false
	}
	if proof.nilBranch != nil && proof.ifBlock != nil {
		if proof.ifBlock.Dominates(pt.block) && proof.nilBranch.Dominates(pt.block) &&
			!protocolSSABlockReaches(proof.nonNilBranch, pt.block) {
			return true, false
		}
		if !protocolSSABlockReaches(proof.callBlock, pt.block) && !protocolSSABlockReaches(pt.block, proof.callBlock) {
			return false, true
		}
	}
	if pt.block == proof.callBlock {
		if proof.callIdx < 0 || pt.idx == proof.callIdx {
			return false, true
		}
		// Any effect in callBlock runs before a nil-error branch guard finishes.
		return false, false
	}
	if protocolSSABlockReaches(proof.callBlock, pt.block) && !protocolSSABlockReaches(pt.block, proof.callBlock) {
		return false, true
	}
	if protocolSSABlockReaches(pt.block, proof.callBlock) {
		return false, false
	}
	return false, true
}

func ssaFunctionNoSideEffects(fn *ssa.Function) bool {
	if fn == nil {
		return false
	}
	for _, block := range reachableSSABlocks(fn) {
		for _, instr := range block.Instrs {
			switch typed := instr.(type) {
			case *ssa.Panic:
				return false
			case ssa.CallInstruction, *ssa.Store, *ssa.MapUpdate, *ssa.Send:
				if call, ok := typed.(ssa.CallInstruction); ok {
					common := call.Common()
					if common != nil {
						if builtin, isB := common.Value.(*ssa.Builtin); isB && (builtin.Name() == "len" || builtin.Name() == "cap") {
							continue
						}
					}
				}
				return false
			}
		}
	}
	return true
}

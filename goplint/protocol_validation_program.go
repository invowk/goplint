// SPDX-License-Identifier: MPL-2.0

package goplint

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"slices"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/ssa"
)

const protocolValidationDirectProvenance = "direct-ssa"

const protocolValidationSummaryProvenance = "summary-fact"

type protocolValidationProgram struct {
	invocationsByResult map[string][]protocolValidationInvocation
	invocationsByCall   map[token.Pos][]protocolValidationInvocation
	directCallPositions map[token.Pos]bool
	ssaValues           cfgSSAValueIndex
	ssaRes              *ssaResult
}

func buildProtocolValidationProgram(
	pass *analysis.Pass,
	ssaRes *ssaResult,
	methodCalls methodValueValidateCallSet,
) protocolValidationProgram {
	if pass == nil || ssaRes == nil || !ssaRes.availability().ready() || ssaRes.Pkg == nil || ssaRes.Pkg.Prog == nil {
		return newProtocolValidationProgram()
	}
	var base protocolValidationProgram
	if ssaRes.pass == pass {
		ssaRes.validationOnce.Do(func() {
			ssaRes.validationBase = buildProtocolValidationBase(pass, ssaRes)
		})
		base = ssaRes.validationBase
	} else {
		base = buildProtocolValidationBase(pass, ssaRes)
	}
	program := cloneProtocolValidationProgram(base)
	program.ssaRes = ssaRes
	if len(methodCalls) == 0 {
		return program
	}

	callEvents := buildProtocolCallEventIndex(pass, ssaRes)
	interners := make(map[*ssa.Function]*protocolIdentityInterner)
	for call, validation := range methodCalls {
		receiverExpr := validation.receiver
		if call == nil || receiverExpr == nil || program.directCallPositions[call.Pos()] {
			continue
		}
		callEvent, mapped := callEvents.eventForCall(call)
		ssaCall := callEvent.Instruction
		if !mapped || ssaCall == nil || ssaCall.Parent() == nil {
			continue
		}
		receiverValue, receiverOK := cfgSSAValueForExpr(pass, program.ssaValues, receiverExpr)
		if !receiverOK || receiverValue == nil {
			continue
		}
		errorResult := protocolSSAErrorResult(ssaCall)
		if errorResult == nil && !validation.onSuccessfulReturn {
			continue
		}
		interner := interners[ssaCall.Parent()]
		if interner == nil {
			interner = newProtocolIdentityInterner()
			interners[ssaCall.Parent()] = interner
		}
		provenance := protocolValidationSummaryProvenance
		if fn := calledFunctionObject(pass, call); fn != nil {
			provenance += ":" + objectKey(fn)
		}
		invocation := protocolValidationInvocation{
			Call:               ssaCall,
			Receiver:           receiverValue,
			Result:             errorResult,
			OnSuccessfulReturn: validation.onSuccessfulReturn,
			Relation: protocolValidationRelation{
				ReceiverIdentity: interner.internValue(receiverValue),
				ErrorIdentity:    interner.internValue(errorResult),
			},
			CallSite:          fmt.Sprintf("%s@%d", protocolProcedureKey(ssaCall.Parent()), protocolCallInstructionPosition(ssaCall)),
			SummaryProvenance: provenance,
			ReceiverExpr:      receiverExpr,
		}
		if resultKey := cfgSSAValueKeyOrEmpty(errorResult); resultKey != "" {
			program.invocationsByResult[resultKey] = append(program.invocationsByResult[resultKey], invocation)
		}
		position := protocolCallInstructionPosition(ssaCall)
		program.invocationsByCall[position] = append(program.invocationsByCall[position], invocation)
	}
	return program
}

func newProtocolValidationProgram() protocolValidationProgram {
	return protocolValidationProgram{
		invocationsByResult: make(map[string][]protocolValidationInvocation),
		invocationsByCall:   make(map[token.Pos][]protocolValidationInvocation),
		directCallPositions: make(map[token.Pos]bool),
		ssaValues:           newCFGSSAValueIndex(),
	}
}

func buildProtocolValidationBase(pass *analysis.Pass, ssaRes *ssaResult) protocolValidationProgram {
	program := newProtocolValidationProgram()
	for _, fn := range protocolPackageFunctions(ssaRes) {
		interner := newProtocolIdentityInterner()
		for _, invocation := range collectProtocolValidationInvocations(fn, interner) {
			position := protocolCallInstructionPosition(invocation.Call)
			program.directCallPositions[position] = true
			invocation.CallSite = fmt.Sprintf("%s@%d", protocolProcedureKey(fn), position)
			invocation.SummaryProvenance = protocolValidationDirectProvenance
			invocation.ReceiverExpr = protocolValidationReceiverExprWithSSA(pass, ssaRes, position, nil)
			resultKey := cfgSSAValueKey(invocation.Result)
			if resultKey != "" {
				program.invocationsByResult[resultKey] = append(program.invocationsByResult[resultKey], invocation)
			}
			program.invocationsByCall[position] = append(program.invocationsByCall[position], invocation)
		}
		for _, block := range fn.Blocks {
			for _, instruction := range block.Instrs {
				call, ok := instruction.(ssa.CallInstruction)
				if !ok {
					continue
				}
				for _, invocation := range protocolResultSummaryInvocations(pass, call, interner) {
					program.invocationsByResult[cfgSSAValueKey(invocation.Result)] = append(
						program.invocationsByResult[cfgSSAValueKey(invocation.Result)],
						invocation,
					)
					position := protocolCallInstructionPosition(call)
					program.invocationsByCall[position] = append(program.invocationsByCall[position], invocation)
				}
			}
		}
	}
	program.ssaValues = buildCFGSSAValueIndexFromResult(ssaRes)
	return program
}

func cloneProtocolValidationProgram(base protocolValidationProgram) protocolValidationProgram {
	clone := protocolValidationProgram{
		invocationsByResult: make(map[string][]protocolValidationInvocation, len(base.invocationsByResult)),
		invocationsByCall:   make(map[token.Pos][]protocolValidationInvocation, len(base.invocationsByCall)),
		directCallPositions: base.directCallPositions,
		ssaValues:           base.ssaValues,
	}
	for key, invocations := range base.invocationsByResult {
		clone.invocationsByResult[key] = append([]protocolValidationInvocation(nil), invocations...)
	}
	for position, invocations := range base.invocationsByCall {
		clone.invocationsByCall[position] = append([]protocolValidationInvocation(nil), invocations...)
	}
	return clone
}

func cfgSSAValueKeyOrEmpty(value ssa.Value) string {
	if value == nil {
		return ""
	}
	return cfgSSAValueKey(value)
}

func protocolResultSummaryInvocations(
	pass *analysis.Pass,
	call ssa.CallInstruction,
	interner *protocolIdentityInterner,
) []protocolValidationInvocation {
	if pass == nil || call == nil || call.Common() == nil || interner == nil {
		return nil
	}
	callee := call.Common().StaticCallee()
	if callee == nil || callee.Object() == nil {
		return nil
	}
	function, ok := callee.Object().(*types.Func)
	if !ok {
		return nil
	}
	var fact ProtocolSummaryFact
	if function.Pkg() != pass.Pkg {
		if pass.ImportObjectFact == nil || !pass.ImportObjectFact(function, &fact) {
			return nil
		}
	} else {
		fact = buildProtocolSummaryFact("", function.Name(), callee)
		if function.Pkg() != nil {
			fact.PackagePath = function.Pkg().Path()
		}
	}
	if function.Pkg() == nil || validateProtocolSummaryFact(&fact, function) != 0 {
		return nil
	}
	invocations := make([]protocolValidationInvocation, 0)
	for _, effect := range fact.Effects {
		if effect.Kind != protocolSummaryEffectValidate ||
			effect.TargetKind != protocolSummaryTargetResult ||
			effect.Condition != protocolSummaryConditionResultNil {
			continue
		}
		receiver := protocolSSAResultAtSlot(call, effect.TargetSlot)
		errorResult := protocolSSAResultAtSlot(call, effect.ConditionResultSlot)
		if receiver == nil || errorResult == nil {
			continue
		}
		invocations = append(invocations, protocolValidationInvocation{
			Call:     call,
			Receiver: receiver,
			Result:   errorResult,
			Relation: protocolValidationRelation{
				ReceiverIdentity: interner.internValue(receiver),
				ErrorIdentity:    interner.internValue(errorResult),
			},
			CallSite:          fmt.Sprintf("%s@%d", protocolProcedureKey(call.Parent()), protocolCallInstructionPosition(call)),
			SummaryProvenance: protocolValidationSummaryProvenance + ":result:" + objectKey(function),
		})
	}
	return invocations
}

func protocolSSAResultAtSlot(call ssa.CallInstruction, slot int) ssa.Value {
	if call == nil || call.Common() == nil || call.Parent() == nil || slot < 0 {
		return nil
	}
	signature := call.Common().Signature()
	if signature == nil || signature.Results() == nil || slot >= signature.Results().Len() {
		return nil
	}
	callValue, ok := call.(ssa.Value)
	if !ok {
		return nil
	}
	if signature.Results().Len() == 1 {
		return callValue
	}
	for _, block := range call.Parent().Blocks {
		for _, instruction := range block.Instrs {
			extract, extractOK := instruction.(*ssa.Extract)
			if extractOK && extract.Tuple == callValue && extract.Index == slot {
				return extract
			}
		}
	}
	return nil
}

func (program protocolValidationProgram) returnPropagatesTargetValidationError(
	pass *analysis.Pass,
	ret *ast.ReturnStmt,
	target castTarget,
) bool {
	if ret == nil || program.ssaValues.empty() {
		return false
	}
	if len(ret.Results) == 0 {
		return program.nakedReturnPropagatesTargetValidationError(pass, ret, target)
	}
	for _, resultExpression := range ret.Results {
		if pass == nil || pass.TypesInfo == nil || !isErrorType(pass.TypesInfo.TypeOf(resultExpression)) {
			continue
		}
		returnedValue, ok := cfgSSAValueForExpr(pass, program.ssaValues, resultExpression)
		if !ok || returnedValue == nil {
			continue
		}
		for _, invocations := range program.invocationsByCall {
			for _, invocation := range invocations {
				if protocolInvocationTargetResolution(pass, target, invocation) != protocolAliasMust {
					continue
				}
				if protocolValueDerivedFrom(returnedValue, invocation.Result, make(map[ssa.Value]bool)) {
					return true
				}
			}
		}
	}
	return false
}

func (program protocolValidationProgram) nakedReturnPropagatesTargetValidationError(
	pass *analysis.Pass,
	ret *ast.ReturnStmt,
	target castTarget,
) bool {
	if pass == nil || ret == nil || !ret.Pos().IsValid() {
		return false
	}
	for _, invocations := range program.invocationsByCall {
		for _, invocation := range invocations {
			if protocolInvocationTargetResolution(pass, target, invocation) != protocolAliasMust {
				continue
			}
			if invocation.Call == nil || invocation.Call.Parent() == nil {
				continue
			}
			fn := invocation.Call.Parent()
			if fn.Signature == nil || fn.Signature.Results() == nil {
				continue
			}
			for _, block := range fn.Blocks {
				for _, instr := range block.Instrs {
					ssaRet, ok := instr.(*ssa.Return)
					if !ok || ssaRet.Pos() != ret.Pos() {
						continue
					}
					leaksTarget := false
					propagatesErr := false
					for slot, resVal := range ssaRet.Results {
						if slot >= fn.Signature.Results().Len() {
							continue
						}
						resType := fn.Signature.Results().At(slot).Type()
						if isErrorType(resType) {
							if protocolSSANamedReturnDerivedFrom(resVal, invocation.Result, ssaRet) {
								propagatesErr = true
							}
							continue
						}
						if protocolSSANamedReturnMayLeak(resVal, invocation.Receiver) {
							leaksTarget = true
						}
					}
					if propagatesErr && !leaksTarget {
						return true
					}
				}
			}
		}
	}
	return false
}

func (program protocolValidationProgram) nodeHasTargetInvocation(
	pass *analysis.Pass,
	node ast.Node,
	target castTarget,
) bool {
	return program.nodeTargetInvocationResolution(pass, node, target) != protocolAliasUnknown
}

func (program protocolValidationProgram) nodeTargetInvocationResolution(
	pass *analysis.Pass,
	node ast.Node,
	target castTarget,
) protocolAliasResolution {
	if node == nil || len(program.invocationsByCall) == 0 {
		return protocolAliasUnknown
	}
	resolution := protocolAliasUnknown
	calls := protocolOrderedCallsInNode(node)
	if call, exact := node.(*ast.CallExpr); exact {
		calls = []*ast.CallExpr{call}
	}
	for _, call := range calls {
		for _, invocation := range program.invocationsByCall[call.Lparen] {
			switch protocolInvocationTargetResolution(pass, target, invocation) {
			case protocolAliasAmbiguous:
				return protocolAliasAmbiguous
			case protocolAliasMust:
				resolution = protocolAliasMust
			case protocolAliasUnknown:
			}
		}
	}
	return resolution
}

func (program protocolValidationProgram) callHasCheckedSuccess(call *ast.CallExpr) bool {
	if call == nil {
		return false
	}
	edgeEffects := make(map[*ssa.Function][]protocolValidationEdgeEffect)
	for _, invocation := range program.invocationsByCall[call.Lparen] {
		if invocation.Call == nil || invocation.Call.Parent() == nil {
			continue
		}
		function := invocation.Call.Parent()
		effects, ok := edgeEffects[function]
		if !ok {
			functionInvocations := program.functionInvocations(function)
			effects = collectProtocolValidationEdgeEffects(function, functionInvocations)
			edgeEffects[function] = effects
		}
		if invocation.OnSuccessfulReturn || protocolInvocationHasCheckedSuccess(function, invocation, effects) {
			return true
		}
	}
	return false
}

func (program protocolValidationProgram) nodeTargetSuccessfulReturnResolution(
	pass *analysis.Pass,
	node ast.Node,
	target castTarget,
) protocolAliasResolution {
	if node == nil || len(program.invocationsByCall) == 0 {
		return protocolAliasUnknown
	}
	resolution := protocolAliasUnknown
	calls := protocolOrderedCallsInNode(node)
	if call, exact := node.(*ast.CallExpr); exact {
		calls = []*ast.CallExpr{call}
	}
	for _, call := range calls {
		for _, invocation := range program.invocationsByCall[call.Lparen] {
			if !invocation.OnSuccessfulReturn {
				continue
			}
			switch protocolInvocationTargetResolution(pass, target, invocation) {
			case protocolAliasAmbiguous:
				return protocolAliasAmbiguous
			case protocolAliasMust:
				resolution = protocolAliasMust
			case protocolAliasUnknown:
			}
		}
	}
	return resolution
}

func (program protocolValidationProgram) functionInvocations(function *ssa.Function) []protocolValidationInvocation {
	if function == nil {
		return nil
	}
	var invocations []protocolValidationInvocation
	for _, candidates := range program.invocationsByCall {
		for _, candidate := range candidates {
			if candidate.Call != nil && candidate.Call.Parent() == function {
				invocations = append(invocations, candidate)
			}
		}
	}
	return invocations
}

func (program protocolValidationProgram) firstTargetValidationPosition(
	pass *analysis.Pass,
	target castTarget,
) token.Pos {
	positions := make([]token.Pos, 0, len(program.invocationsByCall))
	for position := range program.invocationsByCall {
		positions = append(positions, position)
	}
	slices.Sort(positions)
	for _, position := range positions {
		for _, invocation := range program.invocationsByCall[position] {
			if protocolInvocationTargetResolution(pass, target, invocation) == protocolAliasMust {
				return position
			}
		}
	}
	return token.NoPos
}

func protocolInvocationTargetResolution(
	pass *analysis.Pass,
	target castTarget,
	invocation protocolValidationInvocation,
) protocolAliasResolution {
	if target.typeKey != "" && invocation.Receiver != nil &&
		typeIdentityKey(invocation.Receiver.Type()) != target.typeKey {
		return protocolAliasUnknown
	}
	if target.flowAliases != nil && invocation.Call != nil && invocation.Receiver != nil {
		resolution := target.flowAliases.resolutionAt(invocation.Call, invocation.Receiver)
		if resolution == protocolAliasUnknown && invocation.ReceiverExpr != nil {
			resolution = target.flowAliases.capturedResolutionAt(pass, invocation.Call, invocation.ReceiverExpr)
		}
		if resolution == protocolAliasUnknown && target.dynamicIndexBase != "" &&
			invocation.ReceiverExpr != nil &&
			dynamicIndexCandidateMayAlias(pass, invocation.ReceiverExpr, target.dynamicIndexBase) {
			return protocolAliasAmbiguous
		}
		return resolution
	}
	if invocation.ReceiverExpr == nil {
		return protocolAliasUnknown
	}
	return target.aliasResolution(pass, invocation.ReceiverExpr)
}

func protocolCallInstructionPosition(call ssa.CallInstruction) token.Pos {
	if call == nil || call.Common() == nil {
		return token.NoPos
	}
	return call.Common().Pos()
}

func protocolSSAErrorResult(call ssa.CallInstruction) ssa.Value {
	if call == nil || call.Common() == nil || call.Parent() == nil {
		return nil
	}
	signature := call.Common().Signature()
	if signature == nil || signature.Results() == nil {
		return nil
	}
	errorType := types.Universe.Lookup("error").Type()
	errorSlot := -1
	for index := range signature.Results().Len() {
		if types.Identical(signature.Results().At(index).Type(), errorType) {
			errorSlot = index
			break
		}
	}
	if errorSlot < 0 {
		return nil
	}
	callValue, ok := call.(ssa.Value)
	if !ok {
		return nil
	}
	if signature.Results().Len() == 1 {
		return callValue
	}
	for _, block := range call.Parent().Blocks {
		for _, instruction := range block.Instrs {
			extract, ok := instruction.(*ssa.Extract)
			if ok && extract.Tuple == callValue && extract.Index == errorSlot {
				return extract
			}
		}
	}
	return nil
}

func protocolValidationReceiverExprWithSSA(
	pass *analysis.Pass,
	ssaRes *ssaResult,
	position token.Pos,
	methodCalls methodValueValidateCallSet,
) ast.Expr {
	call := protocolASTCallAtPositionWithSSA(pass, ssaRes, position)
	if call == nil {
		return nil
	}
	if receiver := methodCalls[call].receiver; receiver != nil {
		return receiver
	}
	selector, ok := stripParens(call.Fun).(*ast.SelectorExpr)
	if !ok || selector.Sel.Name != validateMethodName {
		return nil
	}
	return selector.X
}

func protocolASTCallAtPositionWithSSA(pass *analysis.Pass, ssaRes *ssaResult, position token.Pos) *ast.CallExpr {
	if pass == nil || !position.IsValid() {
		return nil
	}
	if ssaRes != nil && ssaRes.pass == pass {
		ssaRes.astCallOnce.Do(func() {
			byLparen := make(map[token.Pos]*ast.CallExpr)
			for _, file := range pass.Files {
				ast.Inspect(file, func(node ast.Node) bool {
					if call, ok := node.(*ast.CallExpr); ok && call.Lparen.IsValid() {
						byLparen[call.Lparen] = call
					}
					return true
				})
			}
			ssaRes.astCallByLparen = byLparen
		})
		return ssaRes.astCallByLparen[position]
	}
	for _, file := range pass.Files {
		var exact *ast.CallExpr
		ast.Inspect(file, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok || call.Lparen != position {
				return true
			}
			exact = call
			return false
		})
		if exact != nil {
			return exact
		}
	}
	return nil
}

func (program protocolValidationProgram) edgeResultFacts(edge interprocEdge) []protocolValidationEdgeEffect {
	if len(program.invocationsByResult) == 0 || len(edge.PredicateProvenance) == 0 {
		return nil
	}
	var effects []protocolValidationEdgeEffect
	for _, provenance := range edge.PredicateProvenance {
		formula := cfgSSAFormulaFromPredicateProvenance(provenance)
		if len(formula.alternatives) == 0 {
			continue
		}
		resultKeys := make([]string, 0, len(program.invocationsByResult))
		for resultKey := range program.invocationsByResult {
			resultKeys = append(resultKeys, resultKey)
		}
		slices.Sort(resultKeys)
		for _, resultKey := range resultKeys {
			invocations := program.invocationsByResult[resultKey]
			result, proven := protocolResultProvenByFormula(formula, resultKey)
			if !proven {
				continue
			}
			for _, invocation := range invocations {
				effects = append(effects, protocolValidationEdgeEffect{
					Effect:     protocolConditionalEffect{Kind: protocolEffectValidate, Relation: invocation.Relation},
					Result:     result,
					Invocation: invocation,
				})
			}
		}
	}
	return effects
}

func protocolResultProvenByFormula(
	formula cfgSSAConstraintFormula,
	resultKey string,
) (protocolErrorResult, bool) {
	if len(formula.alternatives) == 0 || resultKey == "" {
		return protocolErrorResultUnknown, false
	}
	result := protocolErrorResultUnknown
	for _, alternative := range formula.alternatives {
		alternativeResult := protocolErrorResultUnknown
		for _, constraint := range alternative {
			if constraint.subject != resultKey || constraint.value != "<nil>" {
				continue
			}
			switch constraint.op {
			case "eq":
				alternativeResult = protocolErrorResultNil
			case "neq":
				alternativeResult = protocolErrorResultNonNil
			}
		}
		if alternativeResult == protocolErrorResultUnknown {
			return protocolErrorResultUnknown, false
		}
		if result != protocolErrorResultUnknown && result != alternativeResult {
			return protocolErrorResultUnknown, false
		}
		result = alternativeResult
	}
	return result, result != protocolErrorResultUnknown
}

func (program protocolValidationProgram) targetEdgeTransfer(
	pass *analysis.Pass,
	target castTarget,
) interprocEdgeTransferFn {
	return func(edge interprocEdge, state protocolAbstractState) (ideEdgeFuncTag, pathOutcomeReason) {
		if !state.validationRequired() {
			return ideEdgeFuncIdentity, pathOutcomeReasonNone
		}
		for _, fact := range program.edgeResultFacts(edge) {
			switch protocolInvocationTargetResolution(pass, target, fact.Invocation) {
			case protocolAliasMust:
				switch fact.Result {
				case protocolErrorResultNil:
					return ideEdgeFuncValidate, pathOutcomeReasonNone
				case protocolErrorResultNonNil:
					return ideEdgeFuncValidationFailed, pathOutcomeReasonNone
				case protocolErrorResultUnknown:
					continue
				}
			case protocolAliasAmbiguous:
				return ideEdgeFuncIdentity, pathOutcomeReasonAmbiguousIdentity
			case protocolAliasUnknown:
				continue
			}
		}
		return ideEdgeFuncIdentity, pathOutcomeReasonNone
	}
}

func (program protocolValidationProgram) targetFailureDischargesObligationOnEdge(
	pass *analysis.Pass,
	decl *ast.FuncDecl,
	parentMap map[ast.Node]ast.Node,
	target castTarget,
	edge interprocEdge,
	successor ast.Node,
) bool {
	for _, fact := range program.edgeResultFacts(edge) {
		if fact.Result != protocolErrorResultNonNil ||
			protocolInvocationTargetResolution(pass, target, fact.Invocation) != protocolAliasMust {
			continue
		}
		if statement, ok := successor.(ast.Stmt); ok &&
			protocolStatementTerminatesProcedure(statement) &&
			!protocolStatementReferencesTarget(pass, decl, statement, target) {
			return true
		}
		if protocolValidationFailureDischargesObligation(pass, decl, program.ssaRes, parentMap, target, fact.Invocation) {
			return true
		}
	}
	return false
}

func protocolSSANamedReturnDerivedFrom(resVal, source ssa.Value, retInstr *ssa.Return) bool {
	if protocolValueDerivedFrom(resVal, source, make(map[ssa.Value]bool)) {
		return true
	}
	load, ok := resVal.(*ssa.UnOp)
	if !ok || load.Op != token.MUL || retInstr == nil || retInstr.Block() == nil {
		return false
	}
	alloc, ok := load.X.(*ssa.Alloc)
	if !ok || alloc.Referrers() == nil {
		return false
	}
	var stores []*ssa.Store
	for _, ref := range *alloc.Referrers() {
		switch r := ref.(type) {
		case *ssa.DebugRef, *ssa.UnOp:
			if unOp, isUnOp := r.(*ssa.UnOp); isUnOp && (unOp.Op != token.MUL || unOp.X != alloc) {
				return false
			}
		case *ssa.Store:
			if r.Addr != alloc {
				return false
			}
			stores = append(stores, r)
		default:
			return false
		}
	}
	retBlock := retInstr.Block()
	for _, candidate := range stores {
		if candidate.Block() == nil || !candidate.Block().Dominates(retBlock) {
			continue
		}
		if candidate.Block() == retBlock && !ssaInstructionPrecedes(retBlock, candidate, retInstr) {
			continue
		}
		if !protocolValueDerivedFrom(candidate.Val, source, make(map[ssa.Value]bool)) {
			continue
		}
		overwritten := false
		for _, other := range stores {
			if other == candidate || other.Block() == nil {
				continue
			}
			if ssaStoreMayIntervene(candidate, other, retInstr) {
				overwritten = true
				break
			}
		}
		if !overwritten {
			return true
		}
	}
	return false
}

func protocolSSANamedReturnMayLeak(resVal, receiver ssa.Value) bool {
	if protocolValueDerivedFrom(resVal, receiver, make(map[ssa.Value]bool)) {
		return true
	}
	load, ok := resVal.(*ssa.UnOp)
	if !ok || load.Op != token.MUL {
		return false
	}
	alloc, ok := load.X.(*ssa.Alloc)
	if !ok || alloc.Referrers() == nil {
		return false
	}
	for _, ref := range *alloc.Referrers() {
		switch r := ref.(type) {
		case *ssa.DebugRef, *ssa.UnOp:
			if unOp, isUnOp := r.(*ssa.UnOp); isUnOp && (unOp.Op != token.MUL || unOp.X != alloc) {
				return true
			}
		case *ssa.Store:
			if r.Addr != alloc || protocolValueDerivedFrom(r.Val, receiver, make(map[ssa.Value]bool)) {
				return true
			}
		default:
			return true
		}
	}
	return false
}

func ssaInstructionPrecedes(block *ssa.BasicBlock, first, second ssa.Instruction) bool {
	if block == nil || first == nil || second == nil || first == second {
		return false
	}
	for _, instr := range block.Instrs {
		if instr == first {
			return true
		}
		if instr == second {
			return false
		}
	}
	return false
}

func ssaStoreMayIntervene(candidate, other *ssa.Store, retInstr *ssa.Return) bool {
	candBlock := candidate.Block()
	otherBlock := other.Block()
	retBlock := retInstr.Block()
	if candBlock == nil || otherBlock == nil || retBlock == nil {
		return true
	}
	if otherBlock == retBlock && !ssaInstructionPrecedes(retBlock, other, retInstr) {
		return false
	}
	if otherBlock == candBlock {
		return ssaInstructionPrecedes(candBlock, candidate, other)
	}
	return protocolSSABlockReaches(candBlock, otherBlock) && protocolSSABlockReaches(otherBlock, retBlock)
}

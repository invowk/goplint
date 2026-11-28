// SPDX-License-Identifier: MPL-2.0

package goplint

import (
	"go/ast"
	"maps"
	"strings"
	"sync"

	"golang.org/x/tools/go/analysis"
	gocfg "golang.org/x/tools/go/cfg"
)

type interprocSolver struct {
	pass               *analysis.Pass
	ssa                *ssaResult
	calleeSummaryCache *sync.Map
	control            protocolAnalysisControl
}

func newInterprocSolver(pass *analysis.Pass, caches ...*sync.Map) interprocSolver {
	var cache *sync.Map
	if len(caches) > 0 {
		cache = caches[0]
	}
	return interprocSolver{
		pass:               pass,
		calleeSummaryCache: ensureCalleeSummaryCache(cache),
	}
}

func newInterprocSolverWithSSA(pass *analysis.Pass, ssaResult *ssaResult, caches ...*sync.Map) interprocSolver {
	solver := newInterprocSolver(pass, caches...)
	solver.ssa = ssaResult
	return solver
}

type interprocCastPathInput struct {
	Decl                *ast.FuncDecl
	CFG                 *gocfg.CFG
	ParentMap           map[ast.Node]ast.Node
	DefBlock            *gocfg.Block
	DefIdx              int
	Target              castTarget
	TypeName            string
	OriginKey           string
	SyncLits            map[*ast.FuncLit]bool
	SyncCalls           closureVarCallSet
	MethodCalls         methodValueValidateCallSet
	MaxStates           int
	CallChain           []string
	DischargedWitnesses map[string]bool
	AllowSafe           bool
	ResolveCFGCalls     bool
	SummaryStack        map[string]bool
	SSAAvailability     ssaAvailability
}

type interprocUBVCrossBlockInput struct {
	Target                         castTarget
	DefBlock                       *gocfg.Block
	DefIdx                         int
	OriginKey                      string
	TypeName                       string
	SyncLits                       map[*ast.FuncLit]bool
	SyncCalls                      closureVarCallSet
	MethodCalls                    methodValueValidateCallSet
	MaxStates                      int
	CallChain                      []string
	DischargedWitnesses            map[string]bool
	ResolveCFGCalls                bool
	SummaryStack                   map[string]bool
	SSAAvailability                ssaAvailability
	OriginAtEntry                  bool
	IgnoredNodes                   map[ast.Node]bool
	TerminalUncertaintyIsBlocking  bool
	ValidationDischargesObligation bool
}

type interprocConstructorPathInput struct {
	Decl                *ast.FuncDecl
	ReturnTypeKey       string
	ResultSlot          int
	Constructor         string
	MaxStates           int
	CallChain           []string
	DischargedWitnesses map[string]bool
	SummaryStack        map[string]bool
	SSAAvailability     ssaAvailability
}

func (s interprocSolver) EvaluateCastPath(input interprocCastPathInput) interprocPathResult {
	return s.evaluateCastPathIFDS(input)
}

func (s interprocSolver) EvaluateUBVCrossBlock(input interprocUBVCrossBlockInput) interprocPathResult {
	return s.evaluateUBVCrossBlockIFDS(input)
}

func (s interprocSolver) EvaluateConstructorPath(input interprocConstructorPathInput) interprocPathResult {
	return s.evaluateConstructorPathIFDS(input)
}

func (s interprocSolver) String() string {
	return "interproc-solver(canonical-ifds-ssa)"
}

func (s interprocSolver) withControl(control protocolAnalysisControl) interprocSolver {
	s.control = control
	return s
}

func cloneSummaryStack(stack map[string]bool) map[string]bool {
	clone := make(map[string]bool, len(stack)+1)
	maps.Copy(clone, stack)
	return clone
}

func unavailableSSAPathResult(
	availability ssaAvailability,
	factFamily ifdsFactFamily,
	factKey string,
	callChain []string,
) interprocPathResult {
	result := interprocPathResultFromOutcome(pathOutcomeInconclusive, availability.pathOutcomeReason(), nil)
	result.FactFamily = factFamily
	result.FactKey = factKey
	result.EdgeFunctionTag = edgeTagFromPathResult(result)
	result.SSAAvailability = availability
	setInterprocWitnessHash(&result, callChain, nil)
	return result
}

func (s interprocSolver) evaluateCastPathIFDS(input interprocCastPathInput) interprocPathResult {
	fact := ifdsCastNeedsValidateFact{
		OriginKey: input.OriginKey,
		TargetKey: input.Target.key(),
		TypeKey:   input.TypeName,
	}
	if !input.SSAAvailability.ready() {
		return unavailableSSAPathResult(input.SSAAvailability, fact.Family(), fact.Key(), input.CallChain)
	}
	result := interprocPathResultFromOutcome(pathOutcomeInconclusive, pathOutcomeReasonUnresolvedTarget, nil)
	if input.DefBlock != nil {
		var graph interprocSupergraph
		start := interprocNodeID{}
		ok := false

		if input.Decl != nil {
			graph = buildInterprocSupergraphForFunc(s.pass, input.Decl, s.ssa)
			start = interprocNodeID{
				FuncKey:    interprocFunctionKey(s.pass, input.Decl),
				BlockIndex: input.DefBlock.Index,
				NodeIndex:  input.DefIdx,
				Kind:       interprocNodeKindCFG,
			}
			_, ok = graph.Nodes[start.Key()]
		}
		if !ok && input.CFG != nil {
			funcKey := "cfg.cast." + input.OriginKey
			if funcKey == "cfg.cast." {
				funcKey = "cfg.cast"
			}
			if s.pass != nil {
				graph = buildInterprocSupergraphFromCFGWithSSA(s.pass, s.ssa, input.CFG, funcKey)
			} else {
				graph = buildInterprocSupergraphFromCFG(input.CFG, funcKey)
			}
			start = interprocNodeID{
				FuncKey:    funcKey,
				BlockIndex: input.DefBlock.Index,
				NodeIndex:  input.DefIdx,
				Kind:       interprocNodeKindCFG,
			}
			_, ok = graph.Nodes[start.Key()]
		}
		if ok {
			validationProgram := buildProtocolValidationProgram(s.pass, s.ssa, input.MethodCalls)
			parentMap := input.ParentMap
			if parentMap == nil && input.Decl != nil {
				parentMap = buildParentMap(input.Decl.Body)
			}
			var definitionNode ast.Node
			if input.DefBlock != nil && input.DefIdx >= 0 && input.DefIdx < len(input.DefBlock.Nodes) {
				definitionNode = input.DefBlock.Nodes[input.DefIdx]
			}
			result = runIFDSPropagationWithSinkControlled(
				graph,
				start,
				input.MaxStates,
				input.CallChain,
				input.DischargedWitnesses,
				newInterprocWitnessHashFunc(input.CallChain, fact.Family(), fact.Key()),
				func(nodeID interprocNodeID, node ast.Node, state protocolAbstractState) (ideEdgeFuncTag, pathOutcomeReason) {
					if definitionNode != nil && (nodeID.Key() == start.Key() || node == definitionNode) {
						return ideEdgeFuncIdentity, pathOutcomeReasonNone
					}
					if node == nil {
						return ideEdgeFuncIdentity, pathOutcomeReasonNone
					}
					if nodeID.Kind == interprocNodeKindCall {
						if event, eventOK := graph.callEvent(nodeID); eventOK && event.Phase == protocolCallEventGo &&
							graphCallReferencesTarget(graph, nodeID, s.pass, input.Target) {
							return ideEdgeFuncIdentity, pathOutcomeReasonConcurrentMutation
						}
					}
					if state.validationProven() {
						if nodeID.Kind == interprocNodeKindReturn {
							return ideEdgeFuncIdentity, pathOutcomeReasonNone
						}
						if nodeID.Kind == interprocNodeKindCFG {
							return postValidationNonCallTargetEffect(s.pass, node, input.Target)
						}
						return postValidationTargetEffectWithSummaryStack(
							s.pass,
							node,
							input.Target,
							input.SummaryStack,
							s.calleeSummaryCache,
							s.ssa,
						)
					}
					if nodeID.Kind == interprocNodeKindReturn {
						validationNode := node
						if event, exists := graph.callEvent(nodeID); exists {
							validationNode = event.Call
						}
						switch validationProgram.nodeTargetSuccessfulReturnResolution(s.pass, validationNode, input.Target) {
						case protocolAliasMust:
							return ideEdgeFuncValidate, pathOutcomeReasonNone
						case protocolAliasAmbiguous:
							return ideEdgeFuncIdentity, pathOutcomeReasonAmbiguousIdentity
						case protocolAliasUnknown:
						}
						return ideEdgeFuncIdentity, pathOutcomeReasonNone
					}
					if nodeID.Kind == interprocNodeKindCall {
						switch validationProgram.nodeTargetInvocationResolution(s.pass, node, input.Target) {
						case protocolAliasMust:
							return ideEdgeFuncIdentity, pathOutcomeReasonNone
						case protocolAliasAmbiguous:
							return ideEdgeFuncIdentity, pathOutcomeReasonAmbiguousIdentity
						case protocolAliasUnknown:
						}
					}
					if nodeID.Kind == interprocNodeKindCFG && state.Result == protocolErrorResultNonNil &&
						isVarUseTargetWithoutCalls(
							s.pass, node, input.Target, input.SyncLits, input.SyncCalls, input.MethodCalls,
						) {
						return ideEdgeFuncConsume, pathOutcomeReasonNone
					}
					if nodeID.Kind == interprocNodeKindCall && state.Result == protocolErrorResultNonNil {
						call, callOK := node.(*ast.CallExpr)
						if !callOK {
							return ideEdgeFuncIdentity, pathOutcomeReasonCallMapping
						}
						if isAutoSkipCall(s.pass, call) {
							return ideEdgeFuncIdentity, pathOutcomeReasonNone
						}
						if exactCallUsesTarget(s.pass, call, input.Target, input.MethodCalls) {
							return ideEdgeFuncConsume, pathOutcomeReasonNone
						}
					}
					var escapeOutcome pathOutcome
					var escapeReason pathOutcomeReason
					switch nodeID.Kind {
					case interprocNodeKindCFG:
						escapeOutcome, escapeReason = isVarEscapeTargetOutcomeWithoutCalls(
							s.pass, node, input.Target, input.SyncLits, input.SyncCalls,
							input.MethodCalls, input.SummaryStack, s.calleeSummaryCache,
						)
					case interprocNodeKindCall:
						call, callOK := node.(*ast.CallExpr)
						if !callOK {
							return ideEdgeFuncIdentity, pathOutcomeReasonCallMapping
						}
						escapeOutcome, escapeReason = callUsesTargetOutcomeWithSummaryStack(
							s.pass, call, input.Target, input.SyncLits, input.SyncCalls,
							input.MethodCalls, input.SummaryStack, s.calleeSummaryCache,
						)
					default:
						return ideEdgeFuncIdentity, pathOutcomeReasonNone
					}
					if escapeOutcome == pathOutcomeInconclusive {
						return ideEdgeFuncIdentity, escapeReason
					}
					if escapeOutcome == pathOutcomeUnsafe {
						return ideEdgeFuncEscape, pathOutcomeReasonNone
					}
					return ideEdgeFuncIdentity, pathOutcomeReasonNone
				},
				func(nodeID interprocNodeID, node ast.Node, state protocolAbstractState) bool {
					if state.validationProven() {
						return false
					}
					if nodeID.FuncKey != start.FuncKey {
						return false
					}
					if ret, isReturn := node.(*ast.ReturnStmt); isReturn &&
						validationProgram.returnPropagatesTargetValidationError(s.pass, ret, input.Target) {
						return false
					}
					if graph.isTerminalCFGNode(nodeID) {
						return true
					}
					if nodeID.Kind == interprocNodeKindReturn && len(graph.outgoing(nodeID)) == 0 {
						return true
					}
					return false
				},
				func(nodeID interprocNodeID, node ast.Node, state protocolAbstractState) bool {
					if nodeID.FuncKey != start.FuncKey || nodeID.Kind != interprocNodeKindCall {
						return false
					}
					if state.validationProven() {
						if call, ok := node.(*ast.CallExpr); ok && isKnownReadOnlyStdlibCall(s.pass, call) {
							return false
						}
					}
					if state.Result == protocolErrorResultNonNil {
						if call, ok := node.(*ast.CallExpr); ok && isAutoSkipCall(s.pass, call) {
							return false
						}
					}
					if validationProgram.nodeHasTargetInvocation(s.pass, node, input.Target) {
						return false
					}
					return nodeHasTargetRelevantUnresolvedCall(s.pass, node, input.Target)
				},
				func(nodeID interprocNodeID, node ast.Node) bool {
					if nodeID.FuncKey != start.FuncKey {
						return false
					}
					_, isReturn := node.(*ast.ReturnStmt)
					if !isReturn {
						return false
					}
					validationNode := node
					if event, exists := graph.callEvent(nodeID); exists {
						validationNode = event.Call
					}
					return validationProgram.nodeHasTargetInvocation(s.pass, validationNode, input.Target)
				},
				interprocSinkPolicy{TerminalCanObserve: true},
				s.control,
				validationProgram.targetEdgeTransfer(s.pass, input.Target),
				interprocTabulationOptions{
					PruneEdge: func(edge interprocEdge, state protocolAbstractState) bool {
						return state.validationRequired() && validationProgram.targetFailureDischargesObligationOnEdge(
							s.pass,
							input.Decl,
							parentMap,
							input.Target,
							edge,
							graph.astNode(edge.To),
						)
					},
				},
			)
		}
	}

	result.FactFamily = fact.Family()
	result.FactKey = fact.Key()
	result.EdgeFunctionTag = edgeTagFromPathResult(result)
	setInterprocWitnessHash(&result, input.CallChain, blockIndexPath(input.DefBlock))
	return result
}

func nodeHasConcurrentTargetUse(
	pass *analysis.Pass,
	declaration *ast.FuncDecl,
	node ast.Node,
	parentMap map[ast.Node]ast.Node,
	target castTarget,
) bool {
	var goStatement *ast.GoStmt
	for current := node; current != nil; current = parentMap[current] {
		if statement, ok := current.(*ast.GoStmt); ok {
			goStatement = statement
			break
		}
	}
	if goStatement == nil && declaration != nil && declaration.Body != nil && node != nil {
		ast.Inspect(declaration.Body, func(candidate ast.Node) bool {
			if goStatement != nil {
				return false
			}
			statement, ok := candidate.(*ast.GoStmt)
			if ok && node.Pos() >= statement.Pos() && node.End() <= statement.End() {
				goStatement = statement
				return false
			}
			return true
		})
	}
	if goStatement == nil || goStatement.Call == nil {
		return false
	}
	found := false
	ast.Inspect(goStatement.Call, func(candidate ast.Node) bool {
		if found {
			return false
		}
		expression, isExpression := candidate.(ast.Expr)
		if isExpression && (targetKeyForExpr(pass, expression) == target.key() ||
			target.aliasResolution(pass, expression) != protocolAliasUnknown) {
			found = true
			return false
		}
		return true
	})
	return found
}

func runIFDSPropagationControlled(
	graph interprocSupergraph,
	start interprocNodeID,
	maxStates int,
	callChain []string,
	dischargedWitnesses map[string]bool,
	witnessHash interprocWitnessHashFunc,
	transfer interprocNodeTransferFn,
	terminalUnsafe interprocTerminalUnsafeFn,
	unresolvedCallRelevant interprocUnresolvedCallFn,
	control protocolAnalysisControl,
	edgeTransfer interprocEdgeTransferFn,
) interprocPathResult {
	return runIFDSPropagationWithSinkControlled(
		graph,
		start,
		maxStates,
		callChain,
		dischargedWitnesses,
		witnessHash,
		transfer,
		terminalUnsafe,
		unresolvedCallRelevant,
		nil,
		interprocSinkPolicy{TerminalCanObserve: true},
		control,
		edgeTransfer,
	)
}

func runIFDSPropagationWithSinkControlled(
	graph interprocSupergraph,
	start interprocNodeID,
	maxStates int,
	_ []string,
	dischargedWitnesses map[string]bool,
	witnessHash interprocWitnessHashFunc,
	transfer interprocNodeTransferFn,
	terminalUnsafe interprocTerminalUnsafeFn,
	unresolvedCallRelevant interprocUnresolvedCallFn,
	obligationSink interprocObligationSinkFn,
	sinkPolicy interprocSinkPolicy,
	control protocolAnalysisControl,
	edgeTransfer interprocEdgeTransferFn,
	options ...interprocTabulationOptions,
) interprocPathResult {
	var result interprocPathResult
	var stats interprocTabulationStats
	if len(options) == 0 {
		result, stats = runIFDSPropagationWithStats(
			graph,
			start,
			maxStates,
			dischargedWitnesses,
			witnessHash,
			transfer,
			terminalUnsafe,
			unresolvedCallRelevant,
			obligationSink,
			sinkPolicy,
			edgeTransfer,
			control,
		)
	} else {
		result, stats = runIFDSPropagationWithStatsOptions(
			graph,
			start,
			maxStates,
			dischargedWitnesses,
			witnessHash,
			transfer,
			terminalUnsafe,
			unresolvedCallRelevant,
			obligationSink,
			sinkPolicy,
			edgeTransfer,
			control,
			options[0],
		)
	}
	result.Tabulation = stats
	return result
}

func preferInterprocResult(current *interprocPathResult, candidate interprocPathResult) *interprocPathResult {
	if current == nil {
		return &candidate
	}
	if len(candidate.Witness) < len(current.Witness) {
		*current = candidate
		return current
	}
	if len(candidate.Witness) == len(current.Witness) &&
		compareInterprocWitnessEdges(candidate.WitnessEdges, current.WitnessEdges) < 0 {
		*current = candidate
		return current
	}
	return current
}

func newInterprocWitnessHashFunc(
	callChain []string,
	factFamily ifdsFactFamily,
	factKey string,
) interprocWitnessHashFunc {
	return func(path []int32, witness []interprocWitnessEdge, terminal interprocNodeID, trigger string) string {
		result := interprocPathResultForDischargeTrigger(factFamily, factKey, trigger)
		result.WitnessEdges = qualifyInterprocWitnessFact(witness, factFamily, factKey)
		result.WitnessTerminal = terminal
		return computeInterprocWitnessHash(result, callChain, path)
	}
}

func witnessIsDischarged(
	witnessHash interprocWitnessHashFunc,
	path []int32,
	witness []interprocWitnessEdge,
	terminal interprocNodeID,
	trigger string,
	dischargedWitnesses map[string]bool,
) bool {
	if len(dischargedWitnesses) == 0 || len(path) == 0 || witnessHash == nil {
		return false
	}
	hash := witnessHash(path, witness, terminal, trigger)
	if hash == "" {
		return false
	}
	prefix := hash + "|cfgd1_"
	for dischargeToken := range dischargedWitnesses {
		if strings.HasPrefix(dischargeToken, prefix) {
			return true
		}
	}
	return false
}

func blockIndexPath(block *gocfg.Block) []int32 {
	if block == nil {
		return nil
	}
	return []int32{block.Index}
}

func ubvNodeEdgeTag(
	pass *analysis.Pass,
	node ast.Node,
	target castTarget,
	syncLits map[*ast.FuncLit]bool,
	syncCalls closureVarCallSet,
	methodCalls methodValueValidateCallSet,
	state protocolAbstractState,
	summaryStack map[string]bool,
	calleeSummaryCache *sync.Map,
) (ideEdgeFuncTag, pathOutcomeReason) {
	if node == nil {
		return ideEdgeFuncIdentity, pathOutcomeReasonNone
	}
	if state.validationProven() {
		for _, call := range protocolOrderedCallsInNode(node) {
			if tag, reason := postValidationTargetEffectWithSummaryStack(
				pass,
				call,
				target,
				summaryStack,
				calleeSummaryCache,
			); reason != pathOutcomeReasonNone || tag != ideEdgeFuncIdentity {
				return tag, reason
			}
			if nodeHasUnresolvedCall(pass, call) && nodeHasTargetRelevantUnresolvedCall(pass, call, target) {
				return ideEdgeFuncIdentity, pathOutcomeReasonUnresolvedTarget
			}
		}
		return ideEdgeFuncIdentity, pathOutcomeReasonNone
	}
	if !state.validationRequired() {
		return ideEdgeFuncIdentity, pathOutcomeReasonNone
	}
	escapeOutcome, escapeReason := isVarEscapeTargetOutcomeWithSummaryStack(
		pass, node, target, syncLits, syncCalls, methodCalls, summaryStack, calleeSummaryCache,
	)
	if escapeOutcome == pathOutcomeInconclusive {
		return ideEdgeFuncIdentity, escapeReason
	}
	if escapeOutcome == pathOutcomeUnsafe {
		return ideEdgeFuncEscape, pathOutcomeReasonNone
	}
	if firstUseBeforeValidationInNode(pass, node, target, syncLits, syncCalls, methodCalls) {
		return ideEdgeFuncConsume, pathOutcomeReasonNone
	}
	return ideEdgeFuncIdentity, pathOutcomeReasonNone
}

func ubvGraphNodeEdgeTag(
	graph interprocSupergraph,
	nodeID interprocNodeID,
	pass *analysis.Pass,
	node ast.Node,
	target castTarget,
	syncLits map[*ast.FuncLit]bool,
	syncCalls closureVarCallSet,
	methodCalls methodValueValidateCallSet,
	state protocolAbstractState,
	summaryStack map[string]bool,
	calleeSummaryCache *sync.Map,
	ssaResults ...*ssaResult,
) (ideEdgeFuncTag, pathOutcomeReason) {
	if node == nil || nodeID.Kind == interprocNodeKindReturn {
		return ideEdgeFuncIdentity, pathOutcomeReasonNone
	}
	if nodeID.Kind == interprocNodeKindCFG {
		if state.validationProven() {
			return postValidationNonCallTargetEffect(pass, node, target)
		}
		if !state.validationRequired() {
			return ideEdgeFuncIdentity, pathOutcomeReasonNone
		}
		escapeOutcome, escapeReason := isVarEscapeTargetOutcomeWithoutCalls(
			pass, node, target, syncLits, syncCalls, methodCalls, summaryStack, calleeSummaryCache,
		)
		if escapeOutcome == pathOutcomeInconclusive {
			return ideEdgeFuncIdentity, escapeReason
		}
		if escapeOutcome == pathOutcomeUnsafe {
			return ideEdgeFuncEscape, pathOutcomeReasonNone
		}
		if isVarUseTargetWithoutCalls(pass, node, target, syncLits, syncCalls, methodCalls) {
			return ideEdgeFuncConsume, pathOutcomeReasonNone
		}
		return ideEdgeFuncIdentity, pathOutcomeReasonNone
	}
	if nodeID.Kind != interprocNodeKindCall {
		return ideEdgeFuncIdentity, pathOutcomeReasonNone
	}
	call, ok := node.(*ast.CallExpr)
	if !ok {
		return ideEdgeFuncIdentity, pathOutcomeReasonCallMapping
	}
	if event, eventOK := graph.callEvent(nodeID); eventOK && event.Phase == protocolCallEventGo &&
		graphCallReferencesTarget(graph, nodeID, pass, target) {
		return ideEdgeFuncIdentity, pathOutcomeReasonConcurrentMutation
	}
	if state.Result == protocolErrorResultNonNil && isAutoSkipCall(pass, call) {
		return ideEdgeFuncIdentity, pathOutcomeReasonNone
	}
	if state.validationProven() {
		return postValidationTargetEffectWithSummaryStack(
			pass,
			call,
			target,
			summaryStack,
			calleeSummaryCache,
			ssaResults...,
		)
	}
	if !state.validationRequired() {
		return ideEdgeFuncIdentity, pathOutcomeReasonNone
	}
	escapeOutcome, escapeReason := callUsesTargetOutcomeWithSummaryStack(
		pass, call, target, syncLits, syncCalls, methodCalls, summaryStack, calleeSummaryCache, ssaResults...,
	)
	if escapeOutcome == pathOutcomeInconclusive {
		return ideEdgeFuncIdentity, escapeReason
	}
	if escapeOutcome == pathOutcomeUnsafe {
		return ideEdgeFuncEscape, pathOutcomeReasonNone
	}
	if exactCallUsesTarget(pass, call, target, methodCalls) {
		return ideEdgeFuncConsume, pathOutcomeReasonNone
	}
	return ideEdgeFuncIdentity, pathOutcomeReasonNone
}

func firstUseBeforeValidationInNode(
	pass *analysis.Pass,
	node ast.Node,
	target castTarget,
	syncLits map[*ast.FuncLit]bool,
	syncCalls closureVarCallSet,
	methodCalls methodValueValidateCallSet,
) bool {
	return isVarUseTarget(pass, node, target, syncLits, syncCalls, methodCalls)
}

func appendWitnessBlock(path []int32, blockIndex int32) []int32 {
	if len(path) == 0 {
		return []int32{blockIndex}
	}
	out := cloneCFGPath(path)
	if out[len(out)-1] == blockIndex {
		return out
	}
	return append(out, blockIndex)
}

func edgeTagFromPathResult(result interprocPathResult) ideEdgeFuncTag {
	switch result.Class {
	case interprocOutcomeSafe:
		return ideEdgeFuncValidate
	case interprocOutcomeUnsafe:
		if result.FactFamily == ifdsFactFamilyUBVNeedsValidateBefore {
			return ideEdgeFuncEscape
		}
		return ideEdgeFuncIdentity
	default:
		return ideEdgeFuncIdentity
	}
}

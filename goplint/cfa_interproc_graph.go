// SPDX-License-Identifier: MPL-2.0

package goplint

import (
	"fmt"
	"go/ast"
	"go/types"
	"sort"
	"strings"

	"golang.org/x/tools/go/analysis"
	gocfg "golang.org/x/tools/go/cfg"
	"golang.org/x/tools/go/ssa"
)

type interprocNodeKind string

const (
	interprocNodeKindCFG    interprocNodeKind = "cfg-node"
	interprocNodeKindCall   interprocNodeKind = "call-site"
	interprocNodeKindReturn interprocNodeKind = "return-site"
	interprocNodeKindExit   interprocNodeKind = "function-exit"
)

type interprocNodeID struct {
	FuncKey     string
	BlockIndex  int32
	NodeIndex   int
	CallOrdinal int
	Kind        interprocNodeKind
}

func (id interprocNodeID) Key() string {
	return fmt.Sprintf("%s|%s|%d|%d|%d", id.FuncKey, id.Kind, id.BlockIndex, id.NodeIndex, id.CallOrdinal)
}

type interprocEdgeKind string

const (
	interprocEdgeIntra        interprocEdgeKind = "intra"
	interprocEdgeCall         interprocEdgeKind = "call"
	interprocEdgeReturn       interprocEdgeKind = "return"
	interprocEdgeCallToReturn interprocEdgeKind = "call-to-return"
)

type interprocEdge struct {
	From                interprocNodeID
	To                  interprocNodeID
	Kind                interprocEdgeKind
	CallSite            string
	Reason              pathOutcomeReason
	PredicateProvenance []string
}

type interprocReturnIndexKey struct {
	callSite   string
	calleeFunc string
}

type interprocSupergraph struct {
	Nodes                 map[string]interprocNodeID
	NodeAST               map[string]ast.Node
	CallEvents            map[string]protocolCallEvent
	Edges                 []interprocEdge
	outgoingByNode        map[string][]interprocEdge                  //plint:ignore -- internal adjacency index
	returnsByCallSite     map[interprocReturnIndexKey][]interprocEdge //plint:ignore -- internal adjacency index
	indexedEdgeCount      int
	terminalCFGNodes      map[string]bool
	functionExitNodes     map[string]bool
	nonReturningNodes     map[string]bool
	nonReturningFunctions map[string]bool
	callEventIndex        protocolCallEventIndex
	procedureIndex        protocolProcedureIndex
}

func newInterprocSupergraph() interprocSupergraph {
	return interprocSupergraph{
		Nodes:                 make(map[string]interprocNodeID),
		NodeAST:               make(map[string]ast.Node),
		CallEvents:            make(map[string]protocolCallEvent),
		terminalCFGNodes:      make(map[string]bool),
		functionExitNodes:     make(map[string]bool),
		nonReturningNodes:     make(map[string]bool),
		nonReturningFunctions: make(map[string]bool),
	}
}

func (graph *interprocSupergraph) addCallNode(id interprocNodeID, event protocolCallEvent) {
	if graph == nil {
		return
	}
	graph.addNode(id, event.Call)
	if graph.CallEvents == nil {
		graph.CallEvents = make(map[string]protocolCallEvent)
	}
	graph.CallEvents[id.Key()] = event
}

func (graph *interprocSupergraph) addNode(id interprocNodeID, node ast.Node) {
	if graph == nil {
		return
	}
	if graph.Nodes == nil {
		graph.Nodes = make(map[string]interprocNodeID)
	}
	key := id.Key()
	graph.Nodes[key] = id
	if node != nil {
		if graph.NodeAST == nil {
			graph.NodeAST = make(map[string]ast.Node)
		}
		graph.NodeAST[key] = node
	}
}

func (graph *interprocSupergraph) addEdge(edge interprocEdge) {
	if graph == nil {
		return
	}
	graph.addNode(edge.From, nil)
	graph.addNode(edge.To, nil)
	graph.Edges = append(graph.Edges, edge)
	// Invalidate prebuilt indices so callers appending ad-hoc edges fall back
	// to scanning Edges rather than reading stale maps.
	graph.outgoingByNode = nil
	graph.returnsByCallSite = nil
	graph.indexedEdgeCount = 0
}

func (graph *interprocSupergraph) buildEdgeIndex() {
	if graph == nil || len(graph.Edges) == 0 {
		if graph != nil {
			graph.outgoingByNode = nil
			graph.returnsByCallSite = nil
			graph.indexedEdgeCount = 0
		}
		return
	}
	outgoing := make(map[string][]interprocEdge, len(graph.Edges))
	returns := make(map[interprocReturnIndexKey][]interprocEdge)
	for _, edge := range graph.Edges {
		fromKey := edge.From.Key()
		outgoing[fromKey] = append(outgoing[fromKey], edge)
		if edge.Kind == interprocEdgeReturn {
			retKey := interprocReturnIndexKey{callSite: edge.CallSite, calleeFunc: edge.From.FuncKey}
			returns[retKey] = append(returns[retKey], edge)
		}
	}
	graph.outgoingByNode = outgoing
	graph.returnsByCallSite = returns
	graph.indexedEdgeCount = len(graph.Edges)
}

func (graph interprocSupergraph) outgoing(from interprocNodeID) []interprocEdge {
	out, _ := graph.outgoingWithControl(from, nil)
	return out
}

func (graph interprocSupergraph) outgoingWithControl(
	from interprocNodeID,
	control protocolAnalysisControl,
) ([]interprocEdge, bool) {
	if feasibilityDeadlineReached(control) {
		return nil, true
	}
	if len(graph.Edges) == 0 {
		return nil, false
	}
	key := from.Key()
	var out []interprocEdge
	if graph.outgoingByNode != nil && graph.indexedEdgeCount == len(graph.Edges) {
		candidates := graph.outgoingByNode[key]
		if len(candidates) == 0 {
			return nil, false
		}
		out = append([]interprocEdge(nil), candidates...)
	} else {
		out = make([]interprocEdge, 0)
		for _, edge := range graph.Edges {
			if feasibilityDeadlineReached(control) {
				return nil, true
			}
			if edge.From.Key() == key {
				out = append(out, edge)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		left := string(out[i].Kind) + "|" + out[i].CallSite + "|" + out[i].To.Key() + "|" + string(out[i].Reason)
		right := string(out[j].Kind) + "|" + out[j].CallSite + "|" + out[j].To.Key() + "|" + string(out[j].Reason)
		left += "|" + strings.Join(out[i].PredicateProvenance, ",")
		right += "|" + strings.Join(out[j].PredicateProvenance, ",")
		return left < right
	})
	return out, feasibilityDeadlineReached(control)
}

func (graph interprocSupergraph) astNode(id interprocNodeID) ast.Node {
	return graph.NodeAST[id.Key()]
}

func (graph interprocSupergraph) callEvent(id interprocNodeID) (protocolCallEvent, bool) {
	event, ok := graph.CallEvents[id.Key()]
	return event, ok
}

func (graph interprocSupergraph) isTerminalCFGNode(id interprocNodeID) bool {
	return graph.terminalCFGNodes[id.Key()]
}

func (graph interprocSupergraph) isFunctionExitNode(id interprocNodeID) bool {
	return graph.functionExitNodes[id.Key()]
}

func (graph interprocSupergraph) isNonReturningNode(id interprocNodeID) bool {
	return graph.nonReturningNodes[id.Key()]
}

func (graph interprocSupergraph) firstCFGNode() (interprocNodeID, bool) {
	var first interprocNodeID
	found := false
	for _, node := range graph.Nodes {
		if node.Kind != interprocNodeKindCFG || (found && node.Key() >= first.Key()) {
			continue
		}
		first = node
		found = true
	}
	return first, found
}

type interprocFunctionSummary struct {
	entry    interprocNodeID
	exits    []interprocNodeID
	building bool
	built    bool
}

func buildInterprocSupergraphForFunc(
	pass *analysis.Pass,
	fnDecl *ast.FuncDecl,
	ssaResult *ssaResult,
) interprocSupergraph {
	if pass == nil || fnDecl == nil || fnDecl.Body == nil {
		return newInterprocSupergraph()
	}
	canCache := ssaResult != nil && ssaResult.availability().ready() && ssaResult.matchesPass(pass)
	if canCache {
		ssaResult.supergraphMu.RLock()
		cached, ok := ssaResult.supergraphByDecl[fnDecl]
		ssaResult.supergraphMu.RUnlock()
		if ok {
			return cached
		}
	}
	procedureIndex := buildProtocolProcedureIndex(pass, ssaResult)
	procedure, ok := procedureIndex.byDecl[fnDecl]
	if !ok {
		procedure = protocolProcedure{
			Key:         interprocFunctionKey(pass, fnDecl),
			Declaration: fnDecl,
			Body:        fnDecl.Body,
		}
	}
	graph, _, _ := buildInterprocSupergraphForProcedure(pass, procedure, ssaResult)
	if canCache {
		ssaResult.supergraphMu.Lock()
		if ssaResult.supergraphByDecl == nil {
			ssaResult.supergraphByDecl = make(map[*ast.FuncDecl]interprocSupergraph)
		}
		if existing, exists := ssaResult.supergraphByDecl[fnDecl]; exists {
			ssaResult.supergraphMu.Unlock()
			return existing
		}
		ssaResult.supergraphByDecl[fnDecl] = graph
		ssaResult.supergraphMu.Unlock()
	}
	return graph
}

func buildInterprocSupergraphForProcedure(
	pass *analysis.Pass,
	procedure protocolProcedure,
	ssaResult *ssaResult,
) (interprocSupergraph, interprocNodeID, bool) {
	graph := newInterprocSupergraph()
	if pass == nil || procedure.Body == nil || procedure.Key == "" {
		return graph, interprocNodeID{}, false
	}
	cache := make(map[string]*interprocFunctionSummary)
	graph.callEventIndex = buildProtocolCallEventIndex(pass, ssaResult)
	graph.procedureIndex = buildProtocolProcedureIndex(pass, ssaResult)
	noReturnCalls := newNoReturnCallResolver(pass, procedure.Body, ssaResult)
	predicateValues := buildCFGSSAValueIndexFromResult(noReturnCalls.ssa)
	mayReturn := computeProtocolMayReturn(pass, noReturnCalls)
	for key, returns := range mayReturn {
		if !returns {
			graph.nonReturningFunctions[key] = true
		}
	}
	summary, ok := appendInterprocProcedureGraph(
		pass, procedure, &graph, cache, mayReturn, noReturnCalls, predicateValues,
	)
	graph.buildEdgeIndex()
	return graph, summary.entry, ok
}

func appendInterprocFunctionGraph(
	pass *analysis.Pass,
	fnDecl *ast.FuncDecl,
	graph *interprocSupergraph,
	cache map[string]*interprocFunctionSummary,
	mayReturn map[string]bool,
	noReturnCalls noReturnCallResolver,
	predicateValues cfgSSAValueIndex,
) (interprocFunctionSummary, bool) {
	if graph == nil || fnDecl == nil || fnDecl.Body == nil {
		return interprocFunctionSummary{}, false
	}
	procedure, ok := graph.procedureIndex.byDecl[fnDecl]
	if !ok {
		procedure = protocolProcedure{
			Key:         interprocFunctionKey(pass, fnDecl),
			Declaration: fnDecl,
			Body:        fnDecl.Body,
		}
	}
	return appendInterprocProcedureGraph(
		pass, procedure, graph, cache, mayReturn, noReturnCalls, predicateValues,
	)
}

func appendInterprocProcedureGraph(
	pass *analysis.Pass,
	procedure protocolProcedure,
	graph *interprocSupergraph,
	cache map[string]*interprocFunctionSummary,
	mayReturn map[string]bool,
	noReturnCalls noReturnCallResolver,
	predicateValues cfgSSAValueIndex,
) (interprocFunctionSummary, bool) {
	if graph == nil || procedure.Body == nil {
		return interprocFunctionSummary{}, false
	}
	funcKey := procedure.Key
	if funcKey == "" {
		return interprocFunctionSummary{}, false
	}
	if cached, ok := cache[funcKey]; ok {
		if cached.building {
			return *cached, cached.entry.FuncKey != ""
		}
		if cached.built {
			return *cached, true
		}
	}
	summary := &interprocFunctionSummary{building: true}
	cache[funcKey] = summary
	defer func() {
		summary.building = false
	}()

	procNoReturnCalls := newNoReturnCallResolver(pass, procedure.Body, noReturnCalls.ssa)
	cfg := buildProtocolCFG(pass, procedure.Body, procNoReturnCalls.ssa)
	if cfg == nil || len(cfg.Blocks) == 0 {
		return interprocFunctionSummary{}, false
	}

	blockEntryNode := map[int32]interprocNodeID{}
	for _, block := range cfg.Blocks {
		if block == nil || len(block.Nodes) == 0 {
			continue
		}
		first := interprocNodeID{
			FuncKey:    funcKey,
			BlockIndex: block.Index,
			NodeIndex:  0,
			Kind:       interprocNodeKindCFG,
		}
		blockEntryNode[block.Index] = first
	}
	if len(blockEntryNode) == 0 {
		return interprocFunctionSummary{}, false
	}
	entry, ok := blockEntryNode[cfg.Blocks[0].Index]
	if !ok {
		for _, block := range cfg.Blocks {
			if block == nil {
				continue
			}
			entry, ok = blockEntryNode[block.Index]
			if ok {
				break
			}
		}
	}
	if !ok {
		return interprocFunctionSummary{}, false
	}
	var exits []interprocNodeID
	if returns, known := mayReturn[funcKey]; !known || returns {
		exits = interprocFunctionCFGExits(
			pass, funcKey, procedure.Function, cfg.Blocks, blockEntryNode, procNoReturnCalls, graph.callEventIndex,
		)
	}
	summary.entry = entry
	summary.exits = exits

	appendInterprocCFGBlocks(
		pass,
		funcKey,
		cfg.Blocks,
		blockEntryNode,
		predicateValues,
		graph,
		func(node ast.Node) []protocolCallEvent {
			return graph.callEventIndex.eventsForProcedureNode(pass, funcKey, procedure.Function, node)
		},
		func(callNode, returnNode interprocNodeID, event protocolCallEvent) bool {
			return appendInterprocCallEvent(
				pass,
				event,
				callNode,
				returnNode,
				graph,
				cache,
				mayReturn,
				procNoReturnCalls,
				predicateValues,
			)
		},
	)
	summary.built = true
	return *summary, true
}

func appendInterprocCFGBlocks(
	pass *analysis.Pass,
	funcKey string,
	blocks []*gocfg.Block,
	blockEntryNode map[int32]interprocNodeID,
	predicateValues cfgSSAValueIndex,
	graph *interprocSupergraph,
	eventsForNode func(ast.Node) []protocolCallEvent,
	resolveCallEvent func(callNode, returnNode interprocNodeID, event protocolCallEvent) bool,
) {
	for _, block := range blocks {
		if block == nil || len(block.Nodes) == 0 {
			continue
		}
		continuationNode := interprocNodeID{}
		canContinue := false
		for nodeIndex, node := range block.Nodes {
			nodeID := interprocNodeID{
				FuncKey:    funcKey,
				BlockIndex: block.Index,
				NodeIndex:  nodeIndex,
				Kind:       interprocNodeKindCFG,
			}
			graph.addNode(nodeID, node)
			if canContinue {
				graph.addEdge(interprocEdge{From: continuationNode, To: nodeID, Kind: interprocEdgeIntra})
			}
			continuationNode = nodeID
			canContinue = true

			for ordinal, event := range eventsForNode(node) {
				callNode := interprocNodeID{
					FuncKey:     funcKey,
					BlockIndex:  block.Index,
					NodeIndex:   nodeIndex,
					CallOrdinal: ordinal,
					Kind:        interprocNodeKindCall,
				}
				returnNode := callNode
				returnNode.Kind = interprocNodeKindReturn
				graph.addCallNode(callNode, event)
				graph.addCallNode(returnNode, event)
				graph.addNode(returnNode, node)
				graph.addEdge(interprocEdge{From: continuationNode, To: callNode, Kind: interprocEdgeIntra})

				returns := resolveCallEvent(callNode, returnNode, event)
				if event.ShortCircuitConditional {
					joinNode := interprocNodeID{
						FuncKey:     funcKey,
						BlockIndex:  block.Index,
						NodeIndex:   nodeIndex,
						CallOrdinal: ordinal + 1,
						Kind:        interprocNodeKindCFG,
					}
					var joinAST ast.Node
					if _, isRet := node.(*ast.ReturnStmt); isRet {
						joinAST = node
					}
					graph.addNode(joinNode, joinAST)
					// Bypass edge represents short-circuit skip of this RHS call.
					graph.addEdge(interprocEdge{From: continuationNode, To: joinNode, Kind: interprocEdgeIntra})
					if returns {
						graph.addEdge(interprocEdge{From: returnNode, To: joinNode, Kind: interprocEdgeIntra})
					}
					continuationNode = joinNode
					canContinue = true
					continue
				}
				if !returns {
					canContinue = false
					break
				}
				continuationNode = returnNode
			}
			if !canContinue {
				break
			}
		}

		hasMappedSucc := false
		for _, succ := range block.Succs {
			if !canContinue {
				break
			}
			for _, entry := range nonEmptySuccessorEntries(succ, blockEntryNode) {
				hasMappedSucc = true
				graph.addEdge(interprocEdge{
					From:                continuationNode,
					To:                  entry,
					Kind:                interprocEdgeIntra,
					PredicateProvenance: cfgSSAPredicateProvenance(pass, predicateValues, block, succ),
				})
			}
		}
		if canContinue && !hasMappedSucc {
			if graph.terminalCFGNodes == nil {
				graph.terminalCFGNodes = make(map[string]bool)
			}
			graph.terminalCFGNodes[continuationNode.Key()] = true
			graph.functionExitNodes[continuationNode.Key()] = true
		}
	}
}

func appendInterprocCallEvent(
	pass *analysis.Pass,
	event protocolCallEvent,
	callNode interprocNodeID,
	returnNode interprocNodeID,
	graph *interprocSupergraph,
	cache map[string]*interprocFunctionSummary,
	mayReturn map[string]bool,
	noReturnCalls noReturnCallResolver,
	predicateValues cfgSSAValueIndex,
) bool {
	if graph == nil || event.Call == nil {
		return false
	}
	callSite := callNode.Key()
	if event.Phase == protocolCallEventDeferRegistration || event.Phase == protocolCallEventGo {
		graph.addEdge(interprocEdge{
			From: callNode, To: returnNode, Kind: interprocEdgeCallToReturn, CallSite: callSite,
		})
		return true
	}
	if protocolCallIsBuiltin(event) {
		if event.Builtin == "panic" {
			if noReturnCalls.hasDeferredRecover {
				if graph.terminalCFGNodes == nil {
					graph.terminalCFGNodes = make(map[string]bool)
				}
				graph.terminalCFGNodes[callNode.Key()] = true
				graph.functionExitNodes[callNode.Key()] = true
				return false
			}
			graph.nonReturningNodes[callNode.Key()] = true
			return false
		}
		builtinReturns := callMayReturn(pass, event.Call, noReturnCalls)
		if !builtinReturns {
			graph.nonReturningNodes[callNode.Key()] = true
			return false
		}
		graph.addEdge(interprocEdge{
			From: callNode, To: returnNode, Kind: interprocEdgeCallToReturn, CallSite: callSite,
		})
		return true
	}
	if !event.Mapped {
		graph.addEdge(interprocEdge{
			From: callNode, To: returnNode, Kind: interprocEdgeCallToReturn, CallSite: callSite,
			Reason: pathOutcomeReasonCallMapping,
		})
		return true
	}
	if !callMayReturn(pass, event.Call, noReturnCalls) {
		graph.nonReturningNodes[callNode.Key()] = true
		return false
	}
	// Checked Validate() calls are protocol effects, not ordinary callees.
	// buildProtocolValidationProgram models their nil-error edge transfer
	// directly. Expanding the validator body here as well would import its
	// implementation details into the caller's obligation and could turn a
	// canonical checked validation into alias, escape, or budget uncertainty.
	if event.Instruction != nil {
		if _, ok := protocolValidateReceiver(event.Instruction.Common()); ok {
			graph.addEdge(interprocEdge{
				From: callNode, To: returnNode, Kind: interprocEdgeCallToReturn, CallSite: callSite,
			})
			return true
		}
	}
	if event.Instruction != nil {
		if procedure, ok := graph.procedureIndex.resolveCall(event.Instruction); ok && procedure.Literal != nil {
			if !procedure.CaptureExact {
				graph.addEdge(interprocEdge{
					From: callNode, To: returnNode, Kind: interprocEdgeCallToReturn, CallSite: callSite,
					Reason: pathOutcomeReasonAmbiguousIdentity,
				})
				return true
			}
			calleeSummary, appended := appendInterprocProcedureGraph(
				pass, procedure, graph, cache, mayReturn, noReturnCalls, predicateValues,
			)
			if appended {
				graph.addEdge(interprocEdge{
					From: callNode, To: calleeSummary.entry, Kind: interprocEdgeCall, CallSite: callSite,
				})
				for _, exitNode := range calleeSummary.exits {
					graph.addEdge(interprocEdge{
						From: exitNode, To: returnNode, Kind: interprocEdgeReturn, CallSite: callSite,
					})
				}
				if len(calleeSummary.exits) == 0 {
					graph.nonReturningNodes[callNode.Key()] = true
					return false
				}
				return true
			}
		}
	}
	if function := calledFunctionObject(pass, event.Call); function != nil {
		if declaration := findFuncDeclForObjectWithSSA(pass, noReturnCalls.ssa, function); declaration != nil && declaration.Body != nil {
			calleeSummary, ok := appendInterprocFunctionGraph(
				pass, declaration, graph, cache, mayReturn, noReturnCalls, predicateValues,
			)
			if ok {
				graph.addEdge(interprocEdge{From: callNode, To: calleeSummary.entry, Kind: interprocEdgeCall, CallSite: callSite})
				for _, exitNode := range calleeSummary.exits {
					graph.addEdge(interprocEdge{From: exitNode, To: returnNode, Kind: interprocEdgeReturn, CallSite: callSite})
				}
				if len(calleeSummary.exits) == 0 {
					graph.nonReturningNodes[callNode.Key()] = true
					return false
				}
				return true
			}
		}
	}
	graph.addEdge(interprocEdge{
		From: callNode, To: returnNode, Kind: interprocEdgeCallToReturn, CallSite: callSite,
		Reason: unresolvedCallOutcomeReason(pass, event.Call),
	})
	return true
}

func unresolvedCallOutcomeReason(pass *analysis.Pass, call *ast.CallExpr) pathOutcomeReason {
	packagePath := ""
	if function := calledFunctionObject(pass, call); function != nil && function.Pkg() != nil {
		packagePath = function.Pkg().Path()
		if pass != nil && pass.ImportObjectFact != nil && pass.Pkg != nil && function.Pkg() != pass.Pkg {
			fact := &ProtocolSummaryFact{}
			if pass.ImportObjectFact(function, fact) && validateProtocolSummaryFact(fact, function) == 0 {
				return pathOutcomeReasonNone
			}
		}
	}
	if packagePath == "" && pass != nil && pass.TypesInfo != nil && call != nil {
		selector, ok := stripParens(call.Fun).(*ast.SelectorExpr)
		if ok {
			identifier, identOK := stripParens(selector.X).(*ast.Ident)
			if identOK {
				if packageName, pkgOK := pass.TypesInfo.Uses[identifier].(*types.PkgName); pkgOK && packageName.Imported() != nil {
					packagePath = packageName.Imported().Path()
				}
			}
		}
	}
	switch packagePath {
	case "reflect":
		return pathOutcomeReasonReflection
	case "unsafe":
		return pathOutcomeReasonUnsafe
	default:
		return pathOutcomeReasonUnresolvedTarget
	}
}

func computeProtocolMayReturn(pass *analysis.Pass, noReturnCalls noReturnCallResolver) map[string]bool {
	if pass == nil {
		return map[string]bool{}
	}
	if noReturnCalls.ssa != nil && noReturnCalls.ssa.pass == pass {
		noReturnCalls.ssa.mayReturnOnce.Do(func() {
			noReturnCalls.ssa.mayReturn = computeProtocolMayReturnUncached(pass, noReturnCalls)
		})
		return noReturnCalls.ssa.mayReturn
	}
	return computeProtocolMayReturnUncached(pass, noReturnCalls)
}

//plint:ignore -- internal may-return cache
func computeProtocolMayReturnUncached(pass *analysis.Pass, noReturnCalls noReturnCallResolver) map[string]bool {
	functions := make(map[string]*ast.FuncDecl)
	for _, file := range pass.Files {
		for _, declaration := range file.Decls {
			fn, ok := declaration.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			key := interprocFunctionKey(pass, fn)
			if key != "" {
				functions[key] = fn
			}
		}
	}
	mayReturn := make(map[string]bool, len(functions))
	for changed := true; changed; {
		changed = false
		for key, fn := range functions {
			if mayReturn[key] || !protocolFunctionHasReturningPath(pass, fn, mayReturn, noReturnCalls) {
				continue
			}
			mayReturn[key] = true
			changed = true
		}
	}
	for key := range functions {
		if _, ok := mayReturn[key]; !ok {
			mayReturn[key] = false
		}
	}
	return mayReturn
}

func protocolFunctionHasReturningPath(
	pass *analysis.Pass,
	fn *ast.FuncDecl,
	mayReturn map[string]bool,
	noReturnCalls noReturnCallResolver,
) bool {
	if pass == nil || fn == nil || fn.Body == nil {
		return false
	}
	fnNoReturnCalls := newNoReturnCallResolver(pass, fn.Body, noReturnCalls.ssa)
	callReturns := func(call *ast.CallExpr) bool {
		if !callMayReturn(pass, call, fnNoReturnCalls) {
			return false
		}
		if object := calledFunctionObject(pass, call); object != nil {
			if callee := findFuncDeclForObjectWithSSA(pass, fnNoReturnCalls.ssa, object); callee != nil {
				return mayReturn[interprocFunctionKey(pass, callee)]
			}
		}
		return true
	}
	cfg := gocfg.New(fn.Body, callReturns)
	for _, block := range cfg.Blocks {
		if block == nil || len(block.Nodes) == 0 || len(block.Succs) != 0 {
			continue
		}
		returns := true
		for _, call := range protocolOrderedCallsInNode(block.Nodes[len(block.Nodes)-1]) {
			if !callReturns(call) {
				if isRecoveredPanicCall(pass, call, fnNoReturnCalls) {
					returns = true
					break
				}
				returns = false
				break
			}
		}
		if !returns {
			continue
		}
		return true
	}
	return false
}

func interprocFunctionCFGExits(
	pass *analysis.Pass,
	funcKey string,
	caller *ssa.Function,
	blocks []*gocfg.Block,
	blockEntryNode map[int32]interprocNodeID,
	noReturnCalls noReturnCallResolver,
	callEvents protocolCallEventIndex,
) []interprocNodeID {
	exits := make([]interprocNodeID, 0)
	for _, block := range blocks {
		if block == nil || len(block.Nodes) == 0 {
			continue
		}
		hasMappedSuccessor := false
		for _, successor := range block.Succs {
			if successor == nil {
				continue
			}
			if _, ok := blockEntryNode[successor.Index]; ok {
				hasMappedSuccessor = true
				break
			}
		}
		if !hasMappedSuccessor {
			lastIndex := len(block.Nodes) - 1
			kind := interprocNodeKindCFG
			callOrdinal := 0
			nonReturning := false
			events := callEvents.eventsForProcedureNode(pass, funcKey, caller, block.Nodes[lastIndex])
			for ordinal, event := range events {
				if event.ShortCircuitConditional {
					// Short-circuit bypass path can still exit this leaf block even if
					// a conditional RHS call does not return.
					kind = interprocNodeKindCFG
					callOrdinal = ordinal + 1
					continue
				}
				if event.Phase == protocolCallEventSync && !callMayReturn(pass, event.Call, noReturnCalls) {
					if event.Builtin == "panic" && noReturnCalls.hasDeferredRecover {
						kind = interprocNodeKindCall
						callOrdinal = ordinal
						break
					}
					nonReturning = true
					break
				}
				kind = interprocNodeKindReturn
				callOrdinal = ordinal
			}
			if nonReturning {
				continue
			}
			exits = append(exits, interprocNodeID{
				FuncKey: funcKey, BlockIndex: block.Index, NodeIndex: lastIndex, CallOrdinal: callOrdinal, Kind: kind,
			})
		}
	}
	return exits
}

func interprocFunctionKey(pass *analysis.Pass, fnDecl *ast.FuncDecl) string {
	if fnDecl == nil || fnDecl.Name == nil {
		return ""
	}
	if pass != nil && pass.TypesInfo != nil {
		if obj := pass.TypesInfo.Defs[fnDecl.Name]; obj != nil {
			if key := objectKey(obj); key != "" {
				return key
			}
		}
	}
	if pass != nil && pass.Pkg != nil {
		return protocolSourceProcedureKey(pass, fnDecl.Pos(), "func-decl")
	}
	return "func-decl@" + semanticASTNodeKey(fnDecl, fnDecl)
}

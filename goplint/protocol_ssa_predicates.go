// SPDX-License-Identifier: MPL-2.0

package goplint

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"strings"

	"golang.org/x/tools/go/analysis"
	gocfg "golang.org/x/tools/go/cfg"
	"golang.org/x/tools/go/ssa"
)

type cfgSSAValueIndex struct {
	expressions map[ast.Expr]ssa.Value
	objects     map[types.Object]ssa.Value
	loopBlocks  map[*ssa.BasicBlock]bool
}

func newCFGSSAValueIndex() cfgSSAValueIndex {
	return cfgSSAValueIndex{
		expressions: make(map[ast.Expr]ssa.Value),
		objects:     make(map[types.Object]ssa.Value),
		loopBlocks:  make(map[*ssa.BasicBlock]bool),
	}
}

func (index cfgSSAValueIndex) valueInLoop(value ssa.Value) bool {
	block := ssaValueBlock(value)
	return block != nil && index.loopBlocks[block]
}

func (index cfgSSAValueIndex) loopInvariantUnsafe(value ssa.Value) bool {
	if !index.valueInLoop(value) {
		return false
	}
	switch typed := value.(type) {
	case *ssa.Phi:
		return true
	case *ssa.UnOp:
		return typed.Op == token.MUL
	default:
		return false
	}
}

func (index cfgSSAValueIndex) empty() bool {
	return len(index.expressions) == 0 && len(index.objects) == 0
}

func buildCFGSSAValueIndexWithSSAControl(
	pass *analysis.Pass,
	ssaRes *ssaResult,
	control protocolAnalysisControl,
) (cfgSSAValueIndex, bool) {
	if feasibilityDeadlineReached(control) {
		return newCFGSSAValueIndex(), true
	}
	if !ssaRes.matchesPass(pass) {
		ssaRes = buildSSAForPass(pass)
	}
	if feasibilityDeadlineReached(control) {
		return newCFGSSAValueIndex(), true
	}
	return buildCFGSSAValueIndexFromResultWithControl(ssaRes, control)
}

func buildCFGSSAValueIndexFromResult(ssaResult *ssaResult) cfgSSAValueIndex {
	if result, ok := cachedCFGSSAValueIndex(ssaResult); ok {
		return result
	}
	result, expired := buildCFGSSAValueIndexFromResultWithControl(ssaResult, nil)
	if !expired {
		storeCFGSSAValueIndex(ssaResult, result)
	}
	return result
}

func buildCFGSSAValueIndexFromResultWithControl(
	ssaResult *ssaResult,
	control protocolAnalysisControl,
) (cfgSSAValueIndex, bool) {
	if cached, ok := cachedCFGSSAValueIndex(ssaResult); ok {
		return cached, false
	}
	result := newCFGSSAValueIndex()
	if feasibilityDeadlineReached(control) {
		return result, true
	}
	if !ssaResult.availability().ready() {
		return result, false
	}
	for _, function := range protocolPackageFunctions(ssaResult) {
		if feasibilityDeadlineReached(control) {
			return newCFGSSAValueIndex(), true
		}
		if function.Synthetic == "" {
			if indexCFGSSAFunctionValuesWithControl(function, result, control) {
				return newCFGSSAValueIndex(), true
			}
		}
	}
	expired := feasibilityDeadlineReached(control)
	if !expired {
		storeCFGSSAValueIndex(ssaResult, result)
	}
	return result, expired
}

func cachedCFGSSAValueIndex(ssaResult *ssaResult) (cfgSSAValueIndex, bool) {
	if ssaResult == nil {
		return cfgSSAValueIndex{}, false
	}
	ssaResult.valueIndexMu.RLock()
	defer ssaResult.valueIndexMu.RUnlock()
	return ssaResult.valueIndex, ssaResult.valueIndexReady
}

func storeCFGSSAValueIndex(ssaResult *ssaResult, index cfgSSAValueIndex) {
	if ssaResult == nil {
		return
	}
	ssaResult.valueIndexMu.Lock()
	defer ssaResult.valueIndexMu.Unlock()
	if ssaResult.valueIndexReady {
		return
	}
	ssaResult.valueIndex = index
	ssaResult.valueIndexReady = true
}

func indexCFGSSAFunctionValuesWithControl(
	function *ssa.Function,
	result cfgSSAValueIndex,
	control protocolAnalysisControl,
) bool {
	if feasibilityDeadlineReached(control) {
		return true
	}
	if function == nil {
		return false
	}
	for _, parameter := range function.Params {
		if feasibilityDeadlineReached(control) {
			return true
		}
		if parameter != nil {
			if obj, ok := parameter.Object().(*types.Var); ok && obj != nil {
				result.objects[obj] = parameter
			}
		}
	}
	if function.Signature != nil && function.Signature.Recv() != nil && len(function.Params) > 0 {
		result.objects[function.Signature.Recv()] = function.Params[0]
	}
	loopState := newDirectSSAPredicateState()
	reassigned := make(map[types.Object]bool)
	for _, block := range function.Blocks {
		if feasibilityDeadlineReached(control) {
			return true
		}
		if block != nil && result.loopBlocks != nil && loopState.blockInCycle(block) {
			result.loopBlocks[block] = true
		}
		for _, instruction := range block.Instrs {
			if feasibilityDeadlineReached(control) {
				return true
			}
			debugRef, ok := instruction.(*ssa.DebugRef)
			if !ok || debugRef.Expr == nil || debugRef.X == nil {
				continue
			}
			if debugRef.IsAddr {
				if obj := debugRef.Object(); obj != nil {
					reassigned[obj] = true
				}
				continue
			}
			if obj := debugRef.Object(); obj != nil {
				if paramVal, isParam := result.objects[obj]; isParam && debugRef.X != paramVal {
					reassigned[obj] = true
				}
			}
			result.expressions[stripParens(debugRef.Expr)] = debugRef.X
		}
	}
	for obj := range reassigned {
		delete(result.objects, obj)
	}
	return feasibilityDeadlineReached(control)
}

func cfgSSAValueForExpr(
	pass *analysis.Pass,
	values cfgSSAValueIndex,
	expression ast.Expr,
) (ssa.Value, bool) {
	expression = stripParens(expression)
	if value := values.expressions[expression]; value != nil {
		return value, true
	}
	identifier, ok := expression.(*ast.Ident)
	if !ok || pass == nil || pass.TypesInfo == nil {
		return nil, false
	}
	object := pass.TypesInfo.ObjectOf(identifier)
	value := values.objects[object]
	return value, value != nil
}

func cfgSSAValueKey(value ssa.Value) string {
	parent := "package"
	if value.Parent() != nil {
		parent = value.Parent().String()
	}
	// SSA value names are unique within their parent function. Raw token.Pos
	// values depend on package-loading/file-set order and made otherwise
	// identical refinement evidence vary between analyzer runs.
	return fmt.Sprintf("%s|%T|%s", parent, value, value.Name())
}

func cfgSSAPredicateProvenance(
	pass *analysis.Pass,
	values cfgSSAValueIndex,
	from *gocfg.Block,
	to *gocfg.Block,
) []string {
	if from == nil || to == nil || len(from.Succs) != 2 || len(from.Nodes) == 0 {
		return nil
	}
	truthy, ok := cfgPathSuccessorPolarity(from, to)
	if !ok {
		return []string{fmt.Sprintf("ssa-invalid-successor|from=%d|to=%d", from.Index, to.Index)}
	}
	condition, ok := from.Nodes[len(from.Nodes)-1].(ast.Expr)
	if !ok || condition == nil {
		encodedFormula := encodeCFGSSAPredicateFormula(
			cfgSSAConstraintFormula{alternatives: [][]cfgPredicateConstraint{{}}},
		)
		return []string{encodedFormula}
	}
	if pass == nil || values.empty() {
		return []string{fmt.Sprintf(
			"ssa-unavailable|from=%d|to=%d|truthy=%t",
			from.Index,
			to.Index,
			truthy,
		)}
	}
	formula := extractSSAPredicateFormula(pass, values, condition, truthy)
	if formula.unsupported && !formulaHasConcreteConstraints(formula) {
		formula = extractSSASwitchCasePredicate(pass, values, from, truthy)
	}
	if formula.unsupported && cfgSSAPredicateIsNondeterministicBranch(condition) {
		formula = cfgSSAConstraintFormula{alternatives: [][]cfgPredicateConstraint{{}}}
	}
	if formula.unsupported {
		if encodedPartial := encodeCFGSSAPartialPredicateFormula(formula); encodedPartial != "" {
			return []string{encodedPartial}
		}
		return []string{fmt.Sprintf(
			"ssa-unsupported|from=%d|to=%d|condition=%s|truthy=%t",
			from.Index,
			to.Index,
			semanticNodeKey(pass, condition.Pos()),
			truthy,
		)}
	}
	formula.normalize()
	encodedFormula := encodeCFGSSAPredicateFormula(formula)
	if encodedFormula == "" {
		return []string{fmt.Sprintf(
			"ssa-unsupported|from=%d|to=%d|condition=%s|truthy=%t",
			from.Index,
			to.Index,
			semanticNodeKey(pass, condition.Pos()),
			truthy,
		)}
	}
	return []string{encodedFormula}
}

func cfgSSAPredicateIsNondeterministicBranch(expression ast.Expr) bool {
	switch node := stripParens(expression).(type) {
	case *ast.TypeAssertExpr:
		return true
	case *ast.UnaryExpr:
		return node.Op == token.ARROW
	default:
		return false
	}
}

func extractSSAPredicateFormula(
	pass *analysis.Pass,
	values cfgSSAValueIndex,
	expression ast.Expr,
	truthy bool,
) cfgSSAConstraintFormula {
	formula, _ := extractSSAPredicateFormulaWithControl(pass, values, expression, truthy, nil)
	return formula
}

func extractSSAPredicateFormulaWithControl(
	pass *analysis.Pass,
	values cfgSSAValueIndex,
	expression ast.Expr,
	truthy bool,
	control protocolAnalysisControl,
) (cfgSSAConstraintFormula, bool) {
	if feasibilityDeadlineReached(control) {
		return cfgSSAConstraintFormula{}, true
	}
	switch node := stripParens(expression).(type) {
	case *ast.Ident:
		if node.Name == "true" {
			return cfgSSAConstantFormula(truthy), false
		}
		if node.Name == "false" {
			return cfgSSAConstantFormula(!truthy), false
		}
		value, ok := cfgSSAValueForExpr(pass, values, node)
		if !ok || value == nil {
			return cfgSSAUnsupportedFormula(), false
		}
		return extractDirectSSAPredicateFormulaWithControl(
			value,
			truthy,
			control,
			newDirectSSAPredicateState(),
		)
	case *ast.UnaryExpr:
		if node.Op != token.NOT {
			return cfgSSAUnsupportedFormula(), false
		}
		return extractSSAPredicateFormulaWithControl(pass, values, node.X, !truthy, control)
	case *ast.BinaryExpr:
		switch node.Op {
		case token.LAND:
			left, expired := extractSSAPredicateFormulaWithControl(pass, values, node.X, truthy, control)
			if expired {
				return cfgSSAConstraintFormula{}, true
			}
			right, expired := extractSSAPredicateFormulaWithControl(pass, values, node.Y, truthy, control)
			if expired {
				return cfgSSAConstraintFormula{}, true
			}
			if truthy {
				return cfgSSAFormulaAndWithControl(left, right, control)
			}
			return cfgSSAFormulaOrWithControl(left, right, control)
		case token.LOR:
			left, expired := extractSSAPredicateFormulaWithControl(pass, values, node.X, truthy, control)
			if expired {
				return cfgSSAConstraintFormula{}, true
			}
			right, expired := extractSSAPredicateFormulaWithControl(pass, values, node.Y, truthy, control)
			if expired {
				return cfgSSAConstraintFormula{}, true
			}
			if truthy {
				return cfgSSAFormulaOrWithControl(left, right, control)
			}
			return cfgSSAFormulaAndWithControl(left, right, control)
		case token.EQL, token.NEQ, token.LSS, token.LEQ, token.GTR, token.GEQ:
			atom, ok := extractSSAComparisonAtom(pass, values, node.X, node.Y, node.Op)
			if !ok {
				atom, ok = extractSSAComparisonAtom(pass, values, node.Y, node.X, reverseComparisonToken(node.Op))
			}
			if !ok {
				return cfgSSAUnsupportedFormula(), false
			}
			if !truthy {
				atom.op = negateCFGComparisonOp(atom.op)
			}
			return cfgSSAConstraintFormula{alternatives: [][]cfgPredicateConstraint{{atom}}}, false
		default:
			return cfgSSAUnsupportedFormula(), false
		}
	default:
		return cfgSSAUnsupportedFormula(), false
	}
}

const maxDirectSSAPredicateVisits = 256

type directSSAPredicateKey struct {
	cond   ssa.Value
	truthy bool
}

type directSSAPredicateState struct {
	seen   map[ssa.Value]bool
	memo   map[directSSAPredicateKey]cfgSSAConstraintFormula
	cycles map[*ssa.BasicBlock]bool
	visits int
}

func newDirectSSAPredicateState() *directSSAPredicateState {
	return &directSSAPredicateState{
		seen:   make(map[ssa.Value]bool),
		memo:   make(map[directSSAPredicateKey]cfgSSAConstraintFormula),
		cycles: make(map[*ssa.BasicBlock]bool),
	}
}

func (s *directSSAPredicateState) blockInCycle(block *ssa.BasicBlock) bool {
	if block == nil {
		return false
	}
	if inCycle, cached := s.cycles[block]; cached {
		return inCycle
	}
	visited := make(map[*ssa.BasicBlock]bool)
	queue := append([]*ssa.BasicBlock(nil), block.Succs...)
	inCycle := false
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		if cur == nil || visited[cur] {
			continue
		}
		if cur == block {
			inCycle = true
			break
		}
		visited[cur] = true
		queue = append(queue, cur.Succs...)
	}
	s.cycles[block] = inCycle
	return inCycle
}

// extractDirectSSAPredicateFormula extracts branch predicate constraints directly
// from SSA IR values (*ssa.BinOp, *ssa.UnOp, *ssa.Const, *ssa.Phi, and boolean
// SSA values) without relying on AST-to-DebugRef decomposition.
func extractDirectSSAPredicateFormula(cond ssa.Value, truthy bool) cfgSSAConstraintFormula {
	formula, _ := extractDirectSSAPredicateFormulaWithControl(cond, truthy, nil, newDirectSSAPredicateState())
	return formula
}

func extractDirectSSAPredicateFormulaWithControl(
	cond ssa.Value,
	truthy bool,
	control protocolAnalysisControl,
	state *directSSAPredicateState,
) (cfgSSAConstraintFormula, bool) {
	if feasibilityDeadlineReached(control) {
		return cfgSSAConstraintFormula{}, true
	}
	if state == nil {
		state = newDirectSSAPredicateState()
	}
	if cond == nil || state.seen[cond] {
		return cfgSSAUnsupportedFormula(), false
	}
	key := directSSAPredicateKey{cond: cond, truthy: truthy}
	if cached, ok := state.memo[key]; ok {
		return cached, false
	}
	if state.visits >= maxDirectSSAPredicateVisits {
		return cfgSSAUnsupportedFormula(), false
	}
	state.visits++
	state.seen[cond] = true
	defer delete(state.seen, cond)

	var result cfgSSAConstraintFormula
	switch node := cond.(type) {
	case *ssa.Const:
		if node.Value != nil && node.Value.Kind() == constant.Bool {
			b := constant.BoolVal(node.Value)
			if !truthy {
				b = !b
			}
			result = cfgSSAConstantFormula(b)
		} else {
			result = cfgSSAUnsupportedFormula()
		}
		state.memo[key] = result
		return result, false
	case *ssa.UnOp:
		if node.Op == token.NOT {
			res, expired := extractDirectSSAPredicateFormulaWithControl(node.X, !truthy, control, state)
			if expired {
				return cfgSSAConstraintFormula{}, true
			}
			state.memo[key] = res
			return res, false
		}
	case *ssa.Phi:
		if state.blockInCycle(node.Block()) || len(node.Edges) == 0 {
			result = cfgSSAUnsupportedFormula()
			state.memo[key] = result
			return result, false
		}
		if len(node.Edges) == 1 {
			res, expired := extractDirectSSAPredicateFormulaWithControl(node.Edges[0], truthy, control, state)
			if expired {
				return cfgSSAConstraintFormula{}, true
			}
			state.memo[key] = res
			return res, false
		}
		combined := cfgSSAConstraintFormula{}
		first := true
		for _, edge := range node.Edges {
			branchFormula, expired := extractDirectSSAPredicateFormulaWithControl(edge, truthy, control, state)
			if expired {
				return cfgSSAConstraintFormula{}, true
			}
			if first {
				combined = branchFormula
				first = false
				continue
			}
			combined, expired = cfgSSAFormulaOrWithControl(combined, branchFormula, control)
			if expired {
				return cfgSSAConstraintFormula{}, true
			}
		}
		state.memo[key] = combined
		return combined, false
	case *ssa.BinOp:
		switch node.Op {
		case token.EQL, token.NEQ, token.LSS, token.LEQ, token.GTR, token.GEQ:
			if state.blockInCycle(node.Block()) {
				result = cfgSSAUnsupportedFormula()
				state.memo[key] = result
				return result, false
			}
			atom, ok := extractDirectSSAComparisonAtom(state, node.X, node.Y, node.Op)
			if !ok {
				atom, ok = extractDirectSSAComparisonAtom(state, node.Y, node.X, reverseComparisonToken(node.Op))
			}
			if !ok {
				result = cfgSSAUnsupportedFormula()
				state.memo[key] = result
				return result, false
			}
			if !truthy {
				atom.op = negateCFGComparisonOp(atom.op)
			}
			result = cfgSSAConstraintFormula{alternatives: [][]cfgPredicateConstraint{{atom}}}
			state.memo[key] = result
			return result, false
		default:
			result = cfgSSAUnsupportedFormula()
			state.memo[key] = result
			return result, false
		}
	}

	if b := ssaValueBlock(cond); b != nil && state.blockInCycle(b) {
		result = cfgSSAUnsupportedFormula()
		state.memo[key] = result
		return result, false
	}
	if !cfgSSAComparisonSupportedForToken(cond.Type(), "true", token.EQL) {
		result = cfgSSAUnsupportedFormula()
		state.memo[key] = result
		return result, false
	}
	wantConst := "false"
	if truthy {
		wantConst = "true"
	}
	result = cfgSSAConstraintFormula{alternatives: [][]cfgPredicateConstraint{{{
		subject: cfgSSAValueKey(cond),
		op:      "eq",
		value:   wantConst,
	}}}}
	state.memo[key] = result
	return result, false
}

func ssaValueBlock(v ssa.Value) *ssa.BasicBlock {
	if instr, ok := v.(ssa.Instruction); ok {
		return instr.Block()
	}
	return nil
}

func extractDirectSSAComparisonAtom(
	state *directSSAPredicateState,
	subject ssa.Value,
	value ssa.Value,
	operator token.Token,
) (cfgPredicateConstraint, bool) {
	if subject == nil || value == nil {
		return cfgPredicateConstraint{}, false
	}
	subjBlock := ssaValueBlock(subject)
	if _, isPhi := subject.(*ssa.Phi); isPhi {
		if (operator != token.EQL && operator != token.NEQ) || (state != nil && state.blockInCycle(subjBlock)) {
			return cfgPredicateConstraint{}, false
		}
	}
	if subjBlock != nil && state != nil && state.blockInCycle(subjBlock) {
		return cfgPredicateConstraint{}, false
	}
	constantStr, ok := ssaConstantConstraintValue(value)
	if !ok || !cfgSSAComparisonSupportedForToken(subject.Type(), constantStr, operator) {
		return cfgPredicateConstraint{}, false
	}
	comparisonOp := cfgComparisonOp(operator)
	return cfgPredicateConstraint{
		subject: cfgSSAValueKey(subject),
		op:      comparisonOp,
		value:   constantStr,
	}, comparisonOp != ""
}

func ssaConstantConstraintValue(val ssa.Value) (string, bool) {
	c, ok := val.(*ssa.Const)
	if !ok || c == nil {
		return "", false
	}
	if c.Value == nil {
		return "<nil>", true
	}
	switch c.Value.Kind() {
	case constant.String, constant.Bool, constant.Int:
		return c.Value.ExactString(), true
	default:
		return "", false
	}
}

func extractSSASwitchCasePredicate(
	pass *analysis.Pass,
	values cfgSSAValueIndex,
	block *gocfg.Block,
	truthy bool,
) cfgSSAConstraintFormula {
	if block == nil || len(block.Nodes) < 2 {
		return cfgSSAUnsupportedFormula()
	}
	subject, subjectOK := block.Nodes[len(block.Nodes)-2].(ast.Expr)
	constantExpr, constantOK := block.Nodes[len(block.Nodes)-1].(ast.Expr)
	if !subjectOK || !constantOK {
		return cfgSSAUnsupportedFormula()
	}
	atom, ok := extractSSAComparisonAtom(pass, values, subject, constantExpr, token.EQL)
	if !ok {
		return cfgSSAUnsupportedFormula()
	}
	atom.op = "neq"
	if truthy {
		atom.op = "eq"
	}
	return cfgSSAConstraintFormula{alternatives: [][]cfgPredicateConstraint{{atom}}}
}

func extractSSAComparisonAtom(
	pass *analysis.Pass,
	values cfgSSAValueIndex,
	subjectExpression ast.Expr,
	valueExpression ast.Expr,
	operator token.Token,
) (cfgPredicateConstraint, bool) {
	value, ok := cfgSSAValueForExpr(pass, values, subjectExpression)
	if !ok || value == nil || values.loopInvariantUnsafe(value) {
		return cfgPredicateConstraint{}, false
	}
	if operator != token.EQL && operator != token.NEQ {
		if _, loopPhi := value.(*ssa.Phi); loopPhi {
			// Ordered Phi reasoning needs induction/initial-value constraints.
			// Treating the current bound alone as SAT would make an infeasible
			// zero-iteration loop path look realizable.
			return cfgPredicateConstraint{}, false
		}
	}
	constantVal, ok := exprConstraintValue(pass, valueExpression)
	if !ok || !cfgSSAComparisonSupportedForToken(value.Type(), constantVal, operator) {
		return cfgPredicateConstraint{}, false
	}
	comparisonOp := cfgComparisonOp(operator)
	return cfgPredicateConstraint{
		subject: cfgSSAValueKey(value),
		op:      comparisonOp,
		value:   constantVal,
	}, comparisonOp != ""
}

func cfgComparisonOp(operator token.Token) string {
	switch operator {
	case token.EQL:
		return "eq"
	case token.NEQ:
		return "neq"
	case token.LSS:
		return "lt"
	case token.LEQ:
		return "le"
	case token.GTR:
		return "gt"
	case token.GEQ:
		return "ge"
	default:
		return ""
	}
}

func reverseComparisonToken(operator token.Token) token.Token {
	switch operator {
	case token.LSS:
		return token.GTR
	case token.LEQ:
		return token.GEQ
	case token.GTR:
		return token.LSS
	case token.GEQ:
		return token.LEQ
	default:
		return operator
	}
}

func negateCFGComparisonOp(operator string) string {
	switch operator {
	case "eq":
		return "neq"
	case "neq":
		return "eq"
	case "lt":
		return "ge"
	case "le":
		return "gt"
	case "gt":
		return "le"
	case "ge":
		return "lt"
	default:
		return ""
	}
}

func isCFGComparisonOp(operator string) bool {
	switch operator {
	case "eq", "neq", "lt", "le", "gt", "ge":
		return true
	default:
		return false
	}
}

func cfgSSAComparisonSupported(subjectType types.Type, constantStr string) bool {
	return cfgSSAComparisonSupportedForToken(subjectType, constantStr, token.EQL)
}

func cfgSSAComparisonSupportedForToken(subjectType types.Type, constantStr string, operator token.Token) bool {
	if subjectType == nil {
		return false
	}
	underlying := types.Unalias(subjectType).Underlying()
	ordered := operator == token.LSS || operator == token.LEQ || operator == token.GTR || operator == token.GEQ
	if constantStr == "<nil>" {
		if ordered {
			return false
		}
		switch underlying.(type) {
		case *types.Chan, *types.Interface, *types.Map, *types.Pointer, *types.Signature, *types.Slice:
			return true
		default:
			basic, ok := underlying.(*types.Basic)
			return ok && basic.Kind() == types.UnsafePointer
		}
	}
	basic, ok := underlying.(*types.Basic)
	if !ok {
		return false
	}
	switch basic.Kind() {
	case types.Bool, types.String:
		if ordered {
			return false
		}
		return !strings.Contains(constantStr, "\n")
	case types.Int, types.Int8, types.Int16, types.Int32, types.Int64,
		types.Uint, types.Uint8, types.Uint16, types.Uint32, types.Uint64, types.Uintptr:
		return !strings.Contains(constantStr, "\n")
	default:
		return false
	}
}

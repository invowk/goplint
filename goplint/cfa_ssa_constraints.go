// SPDX-License-Identifier: MPL-2.0

package goplint

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"go/ast"
	"slices"
	"sort"
	"strings"

	"golang.org/x/tools/go/analysis"
	gocfg "golang.org/x/tools/go/cfg"
)

const cfgSSAConstraintAlternativeLimit = 256

const cfgSSAPredicateFormulaPrefix = "ssa-formula-v1:"

const cfgSSAPartialPredicateFormulaPrefix = "ssa-partial-formula-v1:"

type cfgSSAConstraintFormula struct {
	alternatives [][]cfgPredicateConstraint
	// unsupported marks alternatives as a conservative over-approximation of
	// the original predicate. An unsupported atom contributes true, so a
	// contradiction in every retained alternative is still a sound UNSAT proof;
	// any satisfiable retained alternative must remain UNKNOWN.
	unsupported bool
}

func cfgSSAUnsupportedFormula() cfgSSAConstraintFormula {
	return cfgSSAConstraintFormula{
		alternatives: [][]cfgPredicateConstraint{{}},
		unsupported:  true,
	}
}

func extractSSAWitnessConstraintsWithControl(
	pass *analysis.Pass,
	cfg *gocfg.CFG,
	path []int32,
	control protocolAnalysisControl,
) (cfgSSAConstraintFormula, bool) {
	return extractSSAWitnessConstraintsWithSSAControl(pass, nil, cfg, path, control)
}

//plint:ignore -- internal SSA helper
func extractSSAWitnessConstraintsWithSSAControl(
	pass *analysis.Pass,
	ssaRes *ssaResult,
	cfg *gocfg.CFG,
	path []int32,
	control protocolAnalysisControl,
) (cfgSSAConstraintFormula, bool) {
	if feasibilityDeadlineReached(control) {
		return cfgSSAConstraintFormula{}, true
	}
	if pass == nil {
		return cfgSSAUnsupportedFormula(), false
	}
	if cfg == nil || len(path) < 2 {
		return cfgSSAConstraintFormula{alternatives: [][]cfgPredicateConstraint{{}}}, false
	}
	valueIndex, expired := buildCFGSSAValueIndexWithSSAControl(pass, ssaRes, control)
	if expired {
		return cfgSSAConstraintFormula{}, true
	}
	if valueIndex.empty() {
		return cfgSSAUnsupportedFormula(), false
	}
	blocksByIndex := make(map[int32]*gocfg.Block, len(cfg.Blocks))
	for _, block := range cfg.Blocks {
		if feasibilityDeadlineReached(control) {
			return cfgSSAConstraintFormula{}, true
		}
		if block != nil {
			blocksByIndex[block.Index] = block
		}
	}
	formula := cfgSSAConstraintFormula{alternatives: [][]cfgPredicateConstraint{{}}}
	for index := 0; index+1 < len(path); index++ {
		if feasibilityDeadlineReached(control) {
			return cfgSSAConstraintFormula{}, true
		}
		from := blocksByIndex[path[index]]
		to := blocksByIndex[path[index+1]]
		if from == nil || to == nil || len(from.Succs) != 2 || len(from.Nodes) == 0 {
			continue
		}
		condition, ok := from.Nodes[len(from.Nodes)-1].(ast.Expr)
		if !ok || condition == nil {
			continue
		}
		truthy, ok := cfgPathSuccessorPolarity(from, to)
		if !ok {
			continue
		}
		predicate, expired := extractSSAPredicateFormulaWithControl(pass, valueIndex, condition, truthy, control)
		if expired {
			return cfgSSAConstraintFormula{}, true
		}
		if predicate.unsupported {
			switchPredicate := extractSSASwitchCasePredicate(pass, valueIndex, from, truthy)
			if !switchPredicate.unsupported {
				predicate = switchPredicate
			}
		}
		formula, expired = cfgSSAFormulaAndWithControl(formula, predicate, control)
		if expired {
			return cfgSSAConstraintFormula{}, true
		}
	}
	if feasibilityDeadlineReached(control) {
		return cfgSSAConstraintFormula{}, true
	}
	if formula.normalizeWithControl(control) {
		return cfgSSAConstraintFormula{}, true
	}
	return formula, false
}

func extractSSAConstraintsForWitnessRecordWithControl(
	pass *analysis.Pass,
	cfg *gocfg.CFG,
	witness cfgWitnessRecord,
	control protocolAnalysisControl,
) (cfgSSAConstraintFormula, bool) {
	return extractSSAConstraintsForWitnessRecordWithSSAControl(pass, nil, cfg, witness, control)
}

func extractSSAConstraintsForWitnessRecordWithSSAControl(
	pass *analysis.Pass,
	ssaRes *ssaResult,
	cfg *gocfg.CFG,
	witness cfgWitnessRecord,
	control protocolAnalysisControl,
) (cfgSSAConstraintFormula, bool) {
	if feasibilityDeadlineReached(control) {
		return cfgSSAConstraintFormula{}, true
	}
	originPath := witness.FactOriginPath
	if len(originPath) == 0 {
		originPath = witness.CFGPath
	}
	prefix, expired := extractSSADominatingConstraintsForWitnessStartWithSSAControl(
		pass,
		ssaRes,
		cfg,
		originPath,
		control,
	)
	if expired {
		return prefix, expired
	}
	if len(witness.WitnessEdges) == 0 {
		suffix, suffixExpired := extractSSAWitnessConstraintsWithSSAControl(pass, ssaRes, cfg, witness.CFGPath, control)
		if suffixExpired {
			return cfgSSAConstraintFormula{}, true
		}
		return cfgSSAFormulaAndWithControl(prefix, suffix, control)
	}
	formula := cfgSSAConstraintFormula{alternatives: [][]cfgPredicateConstraint{{}}}
	frameStack := []int{0}
	nextFrame := 0
	for edgeIdx, edge := range witness.WitnessEdges {
		if feasibilityDeadlineReached(control) {
			return cfgSSAConstraintFormula{}, true
		}
		if edge.Kind == interprocEdgeCall {
			nextFrame++
			frameStack = append(frameStack, nextFrame)
		} else if edgeIdx > 0 {
			prev := witness.WitnessEdges[edgeIdx-1]
			if prev.To.Kind == interprocNodeKindCall && prev.To.Key() != edge.From.Key() {
				nextFrame++
				frameStack = append(frameStack, nextFrame)
			}
		}
		curFrame := frameStack[len(frameStack)-1]
		for _, provenance := range edge.PredicateProvenance {
			if feasibilityDeadlineReached(control) {
				return cfgSSAConstraintFormula{}, true
			}
			predicate, expired := cfgSSAFormulaFromPredicateProvenanceWithControl(provenance, control)
			if expired {
				return cfgSSAConstraintFormula{}, true
			}
			if curFrame > 0 {
				predicate = qualifyCFGSSAFormulaFrame(predicate, curFrame)
			}
			formula, expired = cfgSSAFormulaAndWithControl(formula, predicate, control)
			if expired {
				return cfgSSAConstraintFormula{}, true
			}
		}
		if edge.Kind == interprocEdgeReturn && len(frameStack) > 1 {
			frameStack = frameStack[:len(frameStack)-1]
		}
	}
	if feasibilityDeadlineReached(control) {
		return cfgSSAConstraintFormula{}, true
	}
	if formula.normalizeWithControl(control) {
		return cfgSSAConstraintFormula{}, true
	}
	return cfgSSAFormulaAndWithControl(prefix, formula, control)
}

// extractSSADominatingConstraintsForWitnessStartWithSSAControl recovers the
// mandatory control prefix that precedes a fact created inside a branch. IFDS
// starts a cast obligation at its definition block, so those entry-to-origin
// predicates are not part of the forward witness edges. A branch polarity is
// admitted only when its successor dominates the origin block; this makes the
// predicate necessary on every path that can create the tracked fact.
//
//plint:ignore -- internal SSA helper
func extractSSADominatingConstraintsForWitnessStartWithSSAControl(
	pass *analysis.Pass,
	ssaRes *ssaResult,
	cfg *gocfg.CFG,
	path []int32,
	control protocolAnalysisControl,
) (cfgSSAConstraintFormula, bool) {
	formula := cfgSSAConstraintFormula{alternatives: [][]cfgPredicateConstraint{{}}}
	if feasibilityDeadlineReached(control) {
		return cfgSSAConstraintFormula{}, true
	}
	if pass == nil || cfg == nil || len(cfg.Blocks) == 0 || len(path) == 0 {
		return formula, false
	}
	targetIndex := path[0]
	dominators := protocolCFGBlockDominators(cfg)
	targetDominators, ok := dominators[targetIndex]
	if !ok {
		return cfgSSAUnsupportedFormula(), false
	}
	valueIndex, expired := buildCFGSSAValueIndexWithSSAControl(pass, ssaRes, control)
	if expired {
		return cfgSSAConstraintFormula{}, true
	}
	if valueIndex.empty() {
		return cfgSSAUnsupportedFormula(), false
	}
	for _, block := range cfg.Blocks {
		if feasibilityDeadlineReached(control) {
			return cfgSSAConstraintFormula{}, true
		}
		if block == nil || block.Index == targetIndex || !targetDominators[block.Index] ||
			len(block.Succs) != 2 || len(block.Nodes) == 0 {
			continue
		}
		trueDominates := block.Succs[0] != nil && targetDominators[block.Succs[0].Index]
		falseDominates := block.Succs[1] != nil && targetDominators[block.Succs[1].Index]
		if trueDominates == falseDominates {
			continue
		}
		condition, conditionOK := block.Nodes[len(block.Nodes)-1].(ast.Expr)
		if !conditionOK || condition == nil {
			predicate := cfgSSAUnsupportedFormula()
			formula, expired = cfgSSAFormulaAndWithControl(formula, predicate, control)
			if expired {
				return cfgSSAConstraintFormula{}, true
			}
			continue
		}
		predicate, predicateExpired := extractSSAPredicateFormulaWithControl(
			pass,
			valueIndex,
			condition,
			trueDominates,
			control,
		)
		if predicateExpired {
			return cfgSSAConstraintFormula{}, true
		}
		if predicate.unsupported {
			switchPredicate := extractSSASwitchCasePredicate(pass, valueIndex, block, trueDominates)
			if !switchPredicate.unsupported {
				predicate = switchPredicate
			}
		}
		formula, expired = cfgSSAFormulaAndWithControl(formula, predicate, control)
		if expired {
			return formula, expired
		}
	}
	if formula.normalizeWithControl(control) {
		return cfgSSAConstraintFormula{}, true
	}
	return formula, false
}

func qualifyCFGSSAFormulaFrame(formula cfgSSAConstraintFormula, frame int) cfgSSAConstraintFormula {
	if frame <= 0 || len(formula.alternatives) == 0 {
		return formula
	}
	prefix := fmt.Sprintf("f%d|", frame)
	qualified := cfgSSAConstraintFormula{
		alternatives: make([][]cfgPredicateConstraint, len(formula.alternatives)),
		unsupported:  formula.unsupported,
	}
	for i, alt := range formula.alternatives {
		qAlt := make([]cfgPredicateConstraint, len(alt))
		for j, atom := range alt {
			atom.subject = prefix + atom.subject
			qAlt[j] = atom
		}
		qualified.alternatives[i] = qAlt
	}
	return qualified
}

func cfgSSAFormulaFromPredicateProvenance(provenance string) cfgSSAConstraintFormula {
	formula, _ := cfgSSAFormulaFromPredicateProvenanceWithControl(provenance, nil)
	return formula
}

func cfgSSAFormulaFromPredicateProvenanceWithControl(
	provenance string,
	control protocolAnalysisControl,
) (cfgSSAConstraintFormula, bool) {
	if feasibilityDeadlineReached(control) {
		return cfgSSAConstraintFormula{}, true
	}
	unsupportedPrefix := false
	var encodedStr string
	switch {
	case strings.HasPrefix(provenance, cfgSSAPredicateFormulaPrefix):
		encodedStr = strings.TrimPrefix(provenance, cfgSSAPredicateFormulaPrefix)
	case strings.HasPrefix(provenance, cfgSSAPartialPredicateFormulaPrefix):
		encodedStr = strings.TrimPrefix(provenance, cfgSSAPartialPredicateFormulaPrefix)
		unsupportedPrefix = true
	default:
		return cfgSSAUnsupportedFormula(), false
	}
	encoded, err := base64.RawURLEncoding.DecodeString(encodedStr)
	if err != nil {
		return cfgSSAUnsupportedFormula(), false
	}
	type decodedConstraintShape struct {
		Subject string `json:"subject"`
		Op      string `json:"op"`
		Value   string `json:"value"`
	}
	var decoded [][]decodedConstraintShape
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		return cfgSSAUnsupportedFormula(), false
	}
	formula := cfgSSAConstraintFormula{
		alternatives: make([][]cfgPredicateConstraint, 0, len(decoded)),
		unsupported:  unsupportedPrefix,
	}
	for _, encodedAlternative := range decoded {
		if feasibilityDeadlineReached(control) {
			return cfgSSAConstraintFormula{}, true
		}
		alternative := make([]cfgPredicateConstraint, 0, len(encodedAlternative))
		for _, encodedAtom := range encodedAlternative {
			if feasibilityDeadlineReached(control) {
				return cfgSSAConstraintFormula{}, true
			}
			if encodedAtom.Subject == "" || !isCFGComparisonOp(encodedAtom.Op) || encodedAtom.Value == "" {
				return cfgSSAUnsupportedFormula(), false
			}
			alternative = append(alternative, cfgPredicateConstraint{
				subject: encodedAtom.Subject,
				op:      encodedAtom.Op,
				value:   encodedAtom.Value,
			})
		}
		formula.alternatives = append(formula.alternatives, alternative)
	}
	if feasibilityDeadlineReached(control) {
		return cfgSSAConstraintFormula{}, true
	}
	if formula.normalizeWithControl(control) {
		return cfgSSAConstraintFormula{}, true
	}
	return formula, false
}

func encodeCFGSSAPredicateFormula(formula cfgSSAConstraintFormula) string {
	if formula.unsupported {
		return ""
	}
	return encodeCFGSSAPredicateFormulaWithPrefix(formula, cfgSSAPredicateFormulaPrefix)
}

func encodeCFGSSAPartialPredicateFormula(formula cfgSSAConstraintFormula) string {
	if !formulaHasConcreteConstraints(formula) {
		return ""
	}
	return encodeCFGSSAPredicateFormulaWithPrefix(formula, cfgSSAPartialPredicateFormulaPrefix)
}

func encodeCFGSSAPredicateFormulaWithPrefix(formula cfgSSAConstraintFormula, prefix string) string {
	formula.normalize()
	type encodedConstraint struct {
		Subject string `json:"subject"`
		Op      string `json:"op"`
		Value   string `json:"value"`
	}
	encodedFormula := make([][]encodedConstraint, 0, len(formula.alternatives))
	for _, alternative := range formula.alternatives {
		encodedAlternative := make([]encodedConstraint, 0, len(alternative))
		for _, constraint := range alternative {
			encodedAlternative = append(encodedAlternative, encodedConstraint{
				Subject: constraint.subject,
				Op:      constraint.op,
				Value:   constraint.value,
			})
		}
		encodedFormula = append(encodedFormula, encodedAlternative)
	}
	encoded, err := json.Marshal(encodedFormula)
	if err != nil {
		return ""
	}
	return prefix + base64.RawURLEncoding.EncodeToString(encoded)
}

func formulaHasConcreteConstraints(formula cfgSSAConstraintFormula) bool {
	for _, alt := range formula.alternatives {
		if len(alt) > 0 {
			return true
		}
	}
	return false
}

func cfgPathSuccessorPolarity(from, to *gocfg.Block) (bool, bool) {
	if from.Succs[0] != nil && from.Succs[0].Index == to.Index {
		return true, true
	}
	if from.Succs[1] != nil && from.Succs[1].Index == to.Index {
		return false, true
	}
	return false, false
}

func cfgSSAConstantFormula(value bool) cfgSSAConstraintFormula {
	if value {
		return cfgSSAConstraintFormula{alternatives: [][]cfgPredicateConstraint{{}}}
	}
	return cfgSSAConstraintFormula{}
}

func cfgSSAFormulaAndWithControl(
	left, right cfgSSAConstraintFormula,
	control protocolAnalysisControl,
) (cfgSSAConstraintFormula, bool) {
	if feasibilityDeadlineReached(control) {
		return cfgSSAConstraintFormula{}, true
	}
	if len(left.alternatives) == 0 || len(right.alternatives) == 0 {
		return cfgSSAConstraintFormula{unsupported: left.unsupported || right.unsupported}, false
	}
	if len(left.alternatives)*len(right.alternatives) > cfgSSAConstraintAlternativeLimit {
		return cfgSSAUnsupportedFormula(), false
	}
	result := cfgSSAConstraintFormula{
		alternatives: make([][]cfgPredicateConstraint, 0, len(left.alternatives)*len(right.alternatives)),
		unsupported:  left.unsupported || right.unsupported,
	}
	for _, leftAlternative := range left.alternatives {
		if feasibilityDeadlineReached(control) {
			return cfgSSAConstraintFormula{}, true
		}
		for _, rightAlternative := range right.alternatives {
			if feasibilityDeadlineReached(control) {
				return cfgSSAConstraintFormula{}, true
			}
			combined := append([]cfgPredicateConstraint(nil), leftAlternative...)
			combined = append(combined, rightAlternative...)
			result.alternatives = append(result.alternatives, combined)
		}
	}
	return result, feasibilityDeadlineReached(control)
}

func cfgSSAFormulaOrWithControl(
	left, right cfgSSAConstraintFormula,
	control protocolAnalysisControl,
) (cfgSSAConstraintFormula, bool) {
	if feasibilityDeadlineReached(control) {
		return cfgSSAConstraintFormula{}, true
	}
	if len(left.alternatives)+len(right.alternatives) > cfgSSAConstraintAlternativeLimit {
		return cfgSSAUnsupportedFormula(), false
	}
	result := cfgSSAConstraintFormula{
		alternatives: make([][]cfgPredicateConstraint, 0, len(left.alternatives)+len(right.alternatives)),
		unsupported:  left.unsupported || right.unsupported,
	}
	result.alternatives = append(result.alternatives, left.alternatives...)
	result.alternatives = append(result.alternatives, right.alternatives...)
	return result, feasibilityDeadlineReached(control)
}

func (formula *cfgSSAConstraintFormula) normalize() {
	_ = formula.normalizeWithControl(nil)
}

func (formula *cfgSSAConstraintFormula) normalizeWithControl(control protocolAnalysisControl) bool {
	if feasibilityDeadlineReached(control) {
		return true
	}
	if formula == nil {
		return false
	}
	for _, alternative := range formula.alternatives {
		if feasibilityDeadlineReached(control) {
			return true
		}
		sort.Slice(alternative, func(left, right int) bool {
			return cfgConstraintKey(alternative[left]) < cfgConstraintKey(alternative[right])
		})
		if feasibilityDeadlineReached(control) {
			return true
		}
	}
	slices.SortFunc(formula.alternatives, func(left, right []cfgPredicateConstraint) int {
		return slices.CompareFunc(left, right, func(a, b cfgPredicateConstraint) int {
			return stringsCompare(cfgConstraintKey(a), cfgConstraintKey(b))
		})
	})
	return feasibilityDeadlineReached(control)
}

func cfgConstraintKey(constraint cfgPredicateConstraint) string {
	return constraint.subject + "|" + constraint.op + "|" + constraint.value
}

func stringsCompare(left, right string) int {
	if left < right {
		return -1
	}
	if left > right {
		return 1
	}
	return 0
}

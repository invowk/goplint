// SPDX-License-Identifier: MPL-2.0

// Package cfa_castvalidation provides fixtures for canonical path-sensitive
// cast validation.
package cfa_castvalidation

import (
	"bytes"
	"fmt"
	"log"
	. "log/slog"
	"strconv"
	"strings"
)

// --- DDD Value Types for testing ---

// CommandName is a DDD Value Type with Validate.
type CommandName string

func (c CommandName) Validate() error {
	if c == "" {
		return fmt.Errorf("invalid command name")
	}
	return nil
}

func (c CommandName) String() string { return string(c) }

type PortNumber int

func (p PortNumber) Validate() error {
	if p <= 0 || p >= 65536 {
		return fmt.Errorf("invalid port number: %d", int(p))
	}
	return nil
}

// --- Helpers that provide runtime values ---

func runtimeString() string { return "test" } // want `return value of cfa_castvalidation\.runtimeString uses primitive type string`
func runtimeInt() int       { return 42 }     // want `return value of cfa_castvalidation\.runtimeInt uses primitive type int`

func useCmd(_ CommandName) {}

func mustValidate(value CommandName) {
	if err := value.Validate(); err != nil {
		panic(err)
	}
}

// --- Path-sensitive test cases ---

// ValidateInDeadBranch is flagged because the Validate() call is in
// unreachable code (if false). The AST heuristic would miss this because
// it sees "x.Validate()" anywhere in the function body.
func ValidateInDeadBranch(raw string) { // want `parameter "raw" of cfa_castvalidation\.ValidateInDeadBranch uses primitive type string`
	x := CommandName(raw) // want `type conversion to CommandName from non-constant without Validate\(\) check`
	useCmd(x)
	if false {
		_ = x.Validate()
	}
}

// ValidateAfterUse is not a cast-validation finding because x.Validate() is
// called on the return path. Use-before-validation is checked separately,
// not "use-before-validate." The fact that useCmd(x) precedes Validate()
// doesn't matter — all paths to return pass through Validate().
func ValidateAfterUse(raw string) error { // want `parameter "raw" of cfa_castvalidation\.ValidateAfterUse uses primitive type string`
	x := CommandName(raw)
	useCmd(x)
	return x.Validate()
}

// ValidateOnOneBranch is flagged because when !strict, the cast
// reaches the useCmd call (and then return) without Validate().
func ValidateOnOneBranch(raw string, strict bool) { // want `parameter "raw" of cfa_castvalidation\.ValidateOnOneBranch uses primitive type string`
	x := CommandName(raw) // want `type conversion to CommandName from non-constant without Validate\(\) check`
	if strict {
		if err := x.Validate(); err != nil {
			return
		}
	}
	useCmd(x)
}

// ValidateOnAllBranches — NOT flagged because both branches validate.
func ValidateOnAllBranches(raw string, mode bool) { // want `parameter "raw" of cfa_castvalidation\.ValidateOnAllBranches uses primitive type string`
	x := CommandName(raw)
	if mode {
		if err := x.Validate(); err != nil {
			return
		}
	} else {
		if err := x.Validate(); err != nil {
			return
		}
	}
	useCmd(x)
}

// ValidateBeforeUse — NOT flagged because Validate() is called on all
// paths before the variable is used.
func ValidateBeforeUse(raw string) { // want `parameter "raw" of cfa_castvalidation\.ValidateBeforeUse uses primitive type string`
	x := CommandName(raw)
	if err := x.Validate(); err != nil {
		return
	}
	useCmd(x)
}

// ValidateBeforeTypedReturn is safe because the value reaches the successful
// return only after validation and the failure return propagates the error.
func ValidateBeforeTypedReturn(raw string) (CommandName, error) { // want ValidateBeforeTypedReturn:"protocol-summary:v5:cfa_castvalidation:cfa_castvalidation.ValidateBeforeTypedReturn:1" `parameter "raw" of cfa_castvalidation\.ValidateBeforeTypedReturn uses primitive type string`
	x := CommandName(raw)
	if err := x.Validate(); err != nil {
		return "", err
	}
	return x, nil
}

// VarDeclValidated — var declaration assignment should be tracked as assigned.
func VarDeclValidated(raw string) { // want `parameter "raw" of cfa_castvalidation\.VarDeclValidated uses primitive type string`
	var x CommandName = CommandName(raw)
	if err := x.Validate(); err != nil {
		return
	}
	useCmd(x)
}

// SelectorLHSValidated — selector assignment should be tracked as assigned.
func SelectorLHSValidated(raw string) { // want `parameter "raw" of cfa_castvalidation\.SelectorLHSValidated uses primitive type string`
	holder := struct {
		Name CommandName
	}{}
	holder.Name = CommandName(raw)
	if err := holder.Name.Validate(); err != nil {
		return
	}
	useCmd(holder.Name)
}

// AddressOfValidateReceiver — should NOT be flagged. Address-of receiver forms
// like (&x).Validate() must canonicalize to the assigned cast target.
func AddressOfValidateReceiver(raw string) { // want `parameter "raw" of cfa_castvalidation\.AddressOfValidateReceiver uses primitive type string`
	x := CommandName(raw)
	if err := (&x).Validate(); err != nil {
		return
	}
	useCmd(x)
}

// ParenAssignedValidated — parenthesized RHS should still be tracked as an
// assigned cast by the canonical protocol analysis.
func ParenAssignedValidated(raw string) { // want `parameter "raw" of cfa_castvalidation\.ParenAssignedValidated uses primitive type string`
	x := (CommandName(raw))
	if err := x.Validate(); err != nil {
		return
	}
	useCmd(x)
}

// IndexedLHSParenCanonicalization — should NOT be flagged. Parentheses on an
// indexed Validate receiver must canonicalize to the same cast target.
func IndexedLHSParenCanonicalization() {
	ports := []PortNumber{0}
	ports[0] = PortNumber(runtimeInt())
	if err := ports[(0)].Validate(); err != nil {
		return
	}
	_ = ports
}

// ValidateInsideIIFE executes synchronously, but ignoring its validation error
// does not establish successful validation.
func ValidateInsideIIFE(raw string) { // want `parameter "raw" of cfa_castvalidation\.ValidateInsideIIFE uses primitive type string`
	x := CommandName(raw) // want `type conversion to CommandName from non-constant without Validate\(\) check`
	func() {
		_ = x.Validate()
	}()
	useCmd(x)
}

// IIFEWithoutValidate — FLAGGED. The immediate closure executes synchronously
// but does not call Validate(), so the cast remains unvalidated.
func IIFEWithoutValidate(raw string) { // want `parameter "raw" of cfa_castvalidation\.IIFEWithoutValidate uses primitive type string`
	x := CommandName(raw) // want `type conversion to CommandName from non-constant without Validate\(\) check`
	func() {
		useCmd(x)
	}()
}

// SimpleNoValidation is the basic unvalidated-path case.
func SimpleNoValidation(raw string) { // want `parameter "raw" of cfa_castvalidation\.SimpleNoValidation uses primitive type string`
	x := CommandName(raw) // want `type conversion to CommandName from non-constant without Validate\(\) check`
	useCmd(x)
}

// SimpleWithValidation — basic case NOT flagged by either.
func SimpleWithValidation(raw string) { // want `parameter "raw" of cfa_castvalidation\.SimpleWithValidation uses primitive type string`
	x := CommandName(raw)
	if err := x.Validate(); err != nil {
		return
	}
	useCmd(x)
}

// ValidateThroughNoErrorHelper is safe because mustValidate can return only
// after the exact value has validated successfully.
func ValidateThroughNoErrorHelper(raw string) { // want `parameter "raw" of cfa_castvalidation\.ValidateThroughNoErrorHelper uses primitive type string`
	x := CommandName(raw)
	mustValidate(x)
	useCmd(x)
}

// UnassignedReturn — unassigned casts flagged by both modes.
func UnassignedReturn(raw string) CommandName { // want `parameter "raw" of cfa_castvalidation\.UnassignedReturn uses primitive type string`
	return CommandName(raw) // want `type conversion to CommandName from non-constant without Validate\(\) check`
}

// ConstantCast — NOT flagged (constant source).
func ConstantCast() {
	x := CommandName("literal")
	useCmd(x)
}

// UnassignedMapKey — NOT flagged (auto-skip: map index).
func UnassignedMapKey(raw string) { // want `parameter "raw" of cfa_castvalidation\.UnassignedMapKey uses primitive type string`
	m := map[CommandName]bool{}
	_ = m[CommandName(raw)]
}

// UnassignedMapKeyWrite — SHOULD be flagged (map assignment LHS key is a use).
func UnassignedMapKeyWrite(raw string) { // want `parameter "raw" of cfa_castvalidation\.UnassignedMapKeyWrite uses primitive type string`
	m := map[CommandName]bool{}
	m[CommandName(raw)] = true // want `type conversion to CommandName from non-constant without Validate\(\) check`
}

// UnassignedMapKeyParenLookup — NOT flagged (auto-skip with parens).
func UnassignedMapKeyParenLookup(raw string) { // want `parameter "raw" of cfa_castvalidation\.UnassignedMapKeyParenLookup uses primitive type string`
	m := map[CommandName]bool{}
	_ = m[(CommandName(raw))]
}

// UnassignedSliceIndexNotAutoSkip — SHOULD be flagged. Auto-skip for index
// expressions only applies to map-key lookups.
func UnassignedSliceIndexNotAutoSkip() {
	items := []string{"run", "build"}
	_ = items[PortNumber(runtimeInt())] // want `type conversion to PortNumber from non-constant without Validate\(\) check`
}

// SwitchTagAutoSkip — NOT flagged (auto-skip: switch tag).
func SwitchTagAutoSkip(raw string) { // want `parameter "raw" of cfa_castvalidation\.SwitchTagAutoSkip uses primitive type string`
	switch CommandName(raw) {
	case CommandName("test"):
	default:
	}
}

// SwitchTagParenAutoSkip — NOT flagged (parenthesized switch tag).
func SwitchTagParenAutoSkip(raw string) { // want `parameter "raw" of cfa_castvalidation\.SwitchTagParenAutoSkip uses primitive type string`
	switch CommandName(raw) {
	case CommandName("test"):
	default:
	}
}

// ComparisonParenAutoSkip — NOT flagged (parenthesized comparison operand).
func ComparisonParenAutoSkip(raw string, expected CommandName) bool { // want `parameter "raw" of cfa_castvalidation\.ComparisonParenAutoSkip uses primitive type string`
	return (CommandName(raw)) == expected
}

// FuncReturnCast — flagged for cast from function return.
func FuncReturnCast() {
	x := CommandName(runtimeString()) // want `type conversion to CommandName from non-constant without Validate\(\) check`
	useCmd(x)
}

// StrconvItoaAutoSkipCFA — should NOT be flagged (source is strconv formatting).
func StrconvItoaAutoSkipCFA(v int) { // want `parameter "v" of cfa_castvalidation\.StrconvItoaAutoSkipCFA uses primitive type int`
	x := CommandName(strconv.Itoa(v))
	useCmd(x)
}

// StrconvFormatIntAutoSkipCFA — should NOT be flagged (source is strconv formatting).
func StrconvFormatIntAutoSkipCFA(v int64) { // want `parameter "v" of cfa_castvalidation\.StrconvFormatIntAutoSkipCFA uses primitive type int64`
	x := CommandName(strconv.FormatInt(v, 10))
	useCmd(x)
}

// --- Path-analysis edge case: switch case validation ---

// ValidateInSwitchCase is flagged because the default branch
// reaches useCmd/return without Validate().
func ValidateInSwitchCase(raw string, mode int) { // want `parameter "raw" of cfa_castvalidation\.ValidateInSwitchCase uses primitive type string` `parameter "mode" of cfa_castvalidation\.ValidateInSwitchCase uses primitive type int`
	x := CommandName(raw) // want `type conversion to CommandName from non-constant without Validate\(\) check`
	switch mode {
	case 1:
		if err := x.Validate(); err != nil {
			return
		}
	default:
		// no validation
	}
	useCmd(x)
}

// --- Path-analysis edge case: for loop validation ---

// ValidateInForLoop is inconclusive because proving the zero-iteration path
// infeasible requires an ordering predicate outside the finite equality
// refinement fragment.
func ValidateInForLoop(raw string) { // want `parameter "raw" of cfa_castvalidation\.ValidateInForLoop uses primitive type string`
	x := CommandName(raw) // want `type conversion to CommandName from non-constant has inconclusive Validate\(\) path analysis`
	for i := 0; i < 3; i++ {
		if err := x.Validate(); err != nil {
			return
		}
	}
	useCmd(x)
}

// ValidateFreshInsideRangeLoop is safe because every candidate is created and
// validated within the same loop iteration before it can reach useCmd.
func ValidateFreshInsideRangeLoop(raws []string) { // want `parameter "raws" of cfa_castvalidation\.ValidateFreshInsideRangeLoop uses primitive type \[\]string`
	for _, raw := range raws {
		x := CommandName(raw)
		if err := x.Validate(); err != nil {
			continue
		}
		useCmd(x)
	}
}

// --- Path-analysis edge case: variable reassignment ---

// ReassignedVariable is flagged because after the second assignment,
// the new cast to x is never validated (only the first had Validate).
func ReassignedVariable(a, b string) { // want `parameter "a" of cfa_castvalidation\.ReassignedVariable uses primitive type string` `parameter "b" of cfa_castvalidation\.ReassignedVariable uses primitive type string`
	x := CommandName(a)
	if err := x.Validate(); err != nil {
		return
	}
	x = CommandName(b) // want `type conversion to CommandName from non-constant without Validate\(\) check`
	useCmd(x)
}

// AliasReboundAfterValidation remains safe because the alias still denotes x
// at the checked validation call. Its later rebind must not erase that proof.
func AliasReboundAfterValidation(raw string, replacement CommandName) error { // want AliasReboundAfterValidation:"protocol-summary:v5:cfa_castvalidation:cfa_castvalidation.AliasReboundAfterValidation:1" `parameter "raw" of cfa_castvalidation\.AliasReboundAfterValidation uses primitive type string`
	x := CommandName(raw)
	alias := x
	if err := alias.Validate(); err != nil {
		return err
	}
	alias = replacement
	useCmd(alias)
	return nil
}

// AliasReboundBeforeValidation does not validate x because alias denotes the
// replacement by the time Validate is called.
func AliasReboundBeforeValidation(raw string, replacement CommandName) error { // want AliasReboundBeforeValidation:"protocol-summary:v5:cfa_castvalidation:cfa_castvalidation.AliasReboundBeforeValidation:1" `parameter "raw" of cfa_castvalidation\.AliasReboundBeforeValidation uses primitive type string`
	x := CommandName(raw) // want `type conversion to CommandName from non-constant without Validate\(\) check`
	alias := x
	alias = replacement
	if err := alias.Validate(); err != nil {
		return err
	}
	useCmd(x)
	return nil
}

// --- Inline ignore directive on cast lines ---

// InlineIgnoredCast — the cast has an inline ignore directive on the same line,
// so analysis should not flag it despite having an unvalidated path to return.
func InlineIgnoredCast(s string) CommandName { // want `parameter "s" of cfa_castvalidation\.InlineIgnoredCast uses primitive type string`
	cmd := CommandName(s) //goplint:ignore -- trusted source; protocol analysis should skip
	return cmd
}

// InlineIgnoredCastDocComment — the cast has an ignore directive on the line above
// (doc comment pattern). Protocol analysis should not flag it.
func InlineIgnoredCastDocComment(s string) CommandName { // want `parameter "s" of cfa_castvalidation\.InlineIgnoredCastDocComment uses primitive type string`
	//goplint:ignore -- trusted source
	cmd := CommandName(s)
	return cmd
}

// NonIgnoredCast — no inline ignore, should be flagged normally.
func NonIgnoredCast(s string) CommandName { // want `parameter "s" of cfa_castvalidation\.NonIgnoredCast uses primitive type string`
	cmd := CommandName(s) // want `type conversion to CommandName from non-constant without Validate\(\) check`
	return cmd
}

// --- Path-analysis edge case: goroutine Validate() does not cover outer path ---

// GoroutineValidateDoesNotCoverOuter — FLAGGED because the goroutine's
// Validate() call does not guarantee execution before the outer function
// returns. containsValidateCall must not descend into FuncLit bodies.
func GoroutineValidateDoesNotCoverOuter(raw string) { // want `parameter "raw" of cfa_castvalidation\.GoroutineValidateDoesNotCoverOuter uses primitive type string`
	x := CommandName(raw) // want `type conversion to CommandName from non-constant without Validate\(\) check`
	go func() {
		_ = x.Validate()
	}()
	useCmd(x)
}

// DeferredClosureValidate remains unvalidated because the deferred closure
// ignores the validation result.
func DeferredClosureValidate(raw string) { // want `parameter "raw" of cfa_castvalidation\.DeferredClosureValidate uses primitive type string`
	x := CommandName(raw)               // want `type conversion to CommandName from non-constant without Validate\(\) check`
	defer func() { _ = x.Validate() }() //nolint:errcheck
	useCmd(x)
}

// DeferredButNotValidating — FLAGGED. The deferred closure exists but does
// NOT call Validate(). The presence of a defer does not automatically
// suppress the finding — only a Validate() call inside the deferred closure
// counts.
func DeferredButNotValidating(raw string) { // want `parameter "raw" of cfa_castvalidation\.DeferredButNotValidating uses primitive type string`
	x := CommandName(raw) // want `type conversion to CommandName from non-constant without Validate\(\) check`
	defer func() { useCmd(x) }()
}

// GoAndDeferMixed — FLAGGED. The function has both go func() and
// defer func(). The goroutine's Validate() does not cover the outer path,
// and the defer does not call Validate(). Only the deferred closure is
// recognized; the goroutine closure is still correctly rejected.
func GoAndDeferMixed(raw string) { // want `parameter "raw" of cfa_castvalidation\.GoAndDeferMixed uses primitive type string`
	x := CommandName(raw)            // want `type conversion to CommandName from non-constant without Validate\(\) check`
	go func() { _ = x.Validate() }() //nolint:errcheck
	defer func() { useCmd(x) }()
}

// DeferredValidateWithGoRoutine remains unvalidated because both validation
// results are ignored; scheduling does not change that contract.
func DeferredValidateWithGoRoutine(raw string) { // want `parameter "raw" of cfa_castvalidation\.DeferredValidateWithGoRoutine uses primitive type string`
	x := CommandName(raw)               // want `type conversion to CommandName from non-constant without Validate\(\) check`
	go func() { _ = x.Validate() }()    //nolint:errcheck
	defer func() { _ = x.Validate() }() //nolint:errcheck
	useCmd(x)
}

// --- Path-analysis edge case: select statement validation ---

// SelectOneBranchValidated — FLAGGED because the default branch does not
// call Validate(). Only the channel case validates.
func SelectOneBranchValidated(raw string, ch chan string) { // want `parameter "raw" of cfa_castvalidation\.SelectOneBranchValidated uses primitive type string`
	x := CommandName(raw) // want `type conversion to CommandName from non-constant without Validate\(\) check`
	select {
	case <-ch:
		if err := x.Validate(); err != nil {
			return
		}
	default:
		// no validation
	}
	useCmd(x)
}

// SelectAllBranchesValidated — NOT flagged because all branches validate.
func SelectAllBranchesValidated(raw string, ch chan string) { // want `parameter "raw" of cfa_castvalidation\.SelectAllBranchesValidated uses primitive type string`
	x := CommandName(raw)
	select {
	case <-ch:
		if err := x.Validate(); err != nil {
			return
		}
	default:
		if err := x.Validate(); err != nil {
			return
		}
	}
	useCmd(x)
}

// --- Path-analysis edge case: panic path ---

// ValidateOrPanic — NOT flagged because Validate() is called on the path.
// When Validate() returns nil, the path continues to useCmd. When it returns
// err, panic terminates (conservative mayReturn: the post-panic path is
// still Validate()-covered because the if-body block contains the call).
func ValidateOrPanic(raw string) { // want `parameter "raw" of cfa_castvalidation\.ValidateOrPanic uses primitive type string`
	x := CommandName(raw)
	if err := x.Validate(); err != nil {
		panic(err)
	}
	useCmd(x)
}

// --- Path-analysis edge case: branch-specific reassignment ---

// BranchReassignmentPartialValidation — the if-branch validates its cast,
// but the else-branch's cast is not validated. Analysis flags only the
// else-branch cast because from its defining block, there is a path to
// return without Validate().
func BranchReassignmentPartialValidation(a, b string, cond bool) { // want `parameter "a" of cfa_castvalidation\.BranchReassignmentPartialValidation uses primitive type string` `parameter "b" of cfa_castvalidation\.BranchReassignmentPartialValidation uses primitive type string`
	var x CommandName
	if cond {
		x = CommandName(a)
		if err := x.Validate(); err != nil {
			return
		}
	} else {
		x = CommandName(b) // want `type conversion to CommandName from non-constant without Validate\(\) check`
	}
	useCmd(x)
}

// --- Path analysis: log/slog auto-skip ---

// LogPrintfAutoSkipCFA — should NOT be flagged (log.Printf is display-only).
func LogPrintfAutoSkipCFA(input string) { // want `parameter "input" of cfa_castvalidation\.LogPrintfAutoSkipCFA uses primitive type string`
	log.Printf("cmd: %s", CommandName(input)) // NOT flagged — display only
}

// SlogInfoAutoSkipCFA — should NOT be flagged (slog.Info is display-only).
func SlogInfoAutoSkipCFA(input string) { // want `parameter "input" of cfa_castvalidation\.SlogInfoAutoSkipCFA uses primitive type string`
	Info("cmd", "name", CommandName(input)) // NOT flagged — display only (dot import)
}

// --- Path analysis: ancestor depth limit tests (maxAncestorDepth = 5) ---

// CastAtAncestorDepthWithinLimitCFA — should NOT be flagged because the
// ancestor walk reaches fmt.Sprintf at hop 4 (within maxAncestorDepth=5).
func CastAtAncestorDepthWithinLimitCFA(input string) string { // want `parameter "input" of cfa_castvalidation\.CastAtAncestorDepthWithinLimitCFA uses primitive type string` `return value of cfa_castvalidation\.CastAtAncestorDepthWithinLimitCFA uses primitive type string`
	type inner struct{ V CommandName }
	type outer struct{ V inner }
	return fmt.Sprintf("%v", outer{V: inner{V: CommandName(input)}})
}

// CastBeyondAncestorDepthLimitCFA — SHOULD be flagged because the ancestor
// walk exhausts all 5 iterations before reaching fmt.Sprintf at hop 6.
func CastBeyondAncestorDepthLimitCFA(input string) string { // want `parameter "input" of cfa_castvalidation\.CastBeyondAncestorDepthLimitCFA uses primitive type string` `return value of cfa_castvalidation\.CastBeyondAncestorDepthLimitCFA uses primitive type string`
	type l1 struct{ V CommandName }
	type l2 struct{ V l1 }
	type l3 struct{ V l2 }
	return fmt.Sprintf("%v", l3{V: l2{V: l1{V: CommandName(input)}}}) // want `type conversion to CommandName from non-constant without Validate\(\) check`
}

// --- Path analysis: strings.* comparison auto-skip ---

// StringsContainsAutoSkipCFA — should NOT be flagged (comparison context).
func StringsContainsAutoSkipCFA(input string) bool { // want `parameter "input" of cfa_castvalidation\.StringsContainsAutoSkipCFA uses primitive type string`
	return strings.Contains(string(CommandName(input)), "prefix") // NOT flagged — comparison
}

// StringsReplaceNotSkippedCFA — SHOULD be flagged (not a comparison function).
func StringsReplaceNotSkippedCFA(input string) string { // want `parameter "input" of cfa_castvalidation\.StringsReplaceNotSkippedCFA uses primitive type string` `return value of cfa_castvalidation\.StringsReplaceNotSkippedCFA uses primitive type string`
	return strings.ReplaceAll(string(CommandName(input)), "-", "_") // want `type conversion to CommandName from non-constant without Validate\(\) check`
}

// --- Path analysis: bytes.* comparison auto-skip ---

// BytesContainsAutoSkipCFA — should NOT be flagged (comparison context).
func BytesContainsAutoSkipCFA(input string) bool { // want `parameter "input" of cfa_castvalidation\.BytesContainsAutoSkipCFA uses primitive type string`
	return bytes.Contains([]byte(string(CommandName(input))), []byte("prefix")) // NOT flagged — comparison
}

// SPDX-License-Identifier: MPL-2.0

package goplint

import "testing"

func TestProtocolAdversarialReviewCounterexamples(t *testing.T) {
	t.Parallel()

	t.Run("compound_guard_and_disjunction_flagged", func(t *testing.T) {
		t.Parallel()

		src := `package adv1

import "errors"

type CommandName string

func (c CommandName) Validate() error {
	if c == "" {
		return errors.New("empty")
	}
	return nil
}

//plint:ignore -- test guard
func isReady() bool { return false }

//plint:ignore -- raw test input
func compoundErrNeqNilAndBoolFlagged(raw string, ready bool) error {
	x := CommandName(raw) // want "type conversion to CommandName from non-constant without Validate\\(\\) check"
	if err := x.Validate(); err != nil && ready {
		return err
	}
	return nil
}

//plint:ignore -- raw test input
func compoundErrNeqNilAndReadyFlagged(raw string) error {
	x := CommandName(raw) // want "type conversion to CommandName from non-constant has inconclusive Validate\\(\\) path analysis"
	if err := x.Validate(); err != nil && isReady() {
		return err
	}
	return nil
}

//plint:ignore -- raw test input
func errNilOrReadyFlagged(raw string) (CommandName, error) {
	x := CommandName(raw) // want "type conversion to CommandName from non-constant has inconclusive Validate\\(\\) path analysis"
	if err := x.Validate(); err == nil || isReady() {
		return x, nil
	}
	return "", errors.New("bad")
}
`
		diags := runRegressionAnalyzer(t, map[string]string{"adv1/adv1.go": src}, map[string]string{
			"check-cast-validation": "true",
		}, "adv1")
		assertHasCategory(t, diags, CategoryUnvalidatedCast, 1)
		assertHasCategory(t, diags, CategoryUnvalidatedCastInconclusive, 2)
	})

	t.Run("switch_unlabeled_break_and_outer_holder_flagged", func(t *testing.T) {
		t.Parallel()

		src := `package adv2

import "errors"

type CommandName string

func (c CommandName) Validate() error {
	if c == "" {
		return errors.New("empty")
	}
	return nil
}

type Holder struct {
	Name CommandName
}

//plint:ignore -- raw test input
func switchBreakInsideLoopFlagged(items []string) CommandName {
	for _, raw := range items {
		x := CommandName(raw) // want "type conversion to CommandName from non-constant without Validate\\(\\) check"
		switch {
		default:
			if err := x.Validate(); err != nil {
				break
			}
		}
		return x
	}
	return ""
}

//plint:ignore -- raw test input
func switchLabeledBreakOuterLoopSafe(items []string) CommandName {
outer:
	for _, raw := range items {
		x := CommandName(raw)
		switch {
		default:
			if err := x.Validate(); err != nil {
				break outer
			}
		}
		return x
	}
	return ""
}

//plint:ignore -- raw test input
func outerHolderCompositeBreakFlagged(items []string) Holder {
	var h Holder
	for _, raw := range items {
		h = Holder{Name: CommandName(raw)} // want "type conversion to CommandName from non-constant without Validate\\(\\) check"
		if err := h.Name.Validate(); err != nil {
			break
		}
	}
	return h
}
`
		diags := runRegressionAnalyzer(t, map[string]string{"adv2/adv2.go": src}, map[string]string{
			"check-cast-validation": "true",
		}, "adv2")
		assertHasCategory(t, diags, CategoryUnvalidatedCast, 2)
	})

	t.Run("panic_recover_unwinds_and_closures_do_not_leak", func(t *testing.T) {
		t.Parallel()

		src := `package adv3

import "errors"

type CommandName string

func (c CommandName) Validate() error {
	if c == "" {
		return errors.New("empty")
	}
	return nil
}

func myRecover() {
	_ = recover()
}

//plint:ignore -- raw test input
func panicNoDeadReturnWithRecoverFlagged(raw string, boom bool) error {
	defer func() {
		_ = recover()
	}()
	x := CommandName(raw) // want "type conversion to CommandName from non-constant without Validate\\(\\) check"
	if boom {
		panic("boom")
	}
	return x.Validate()
}

//plint:ignore -- raw test input
func panicWithHelperRecoverFlagged(raw string, boom bool) error {
	defer myRecover()
	x := CommandName(raw) // want "type conversion to CommandName from non-constant without Validate\\(\\) check"
	if boom {
		panic("boom")
	}
	return x.Validate()
}

//plint:ignore -- raw test input
func nestedClosureRecoverDoesNotMakeOuterPanicSafeToFlag(raw string, boom bool) error {
	cb := func() {
		defer func() {
			_ = recover()
		}()
	}
	_ = cb
	x := CommandName(raw)
	if boom {
		panic("outer fatal")
	}
	return x.Validate()
}
`
		diags := runRegressionAnalyzer(t, map[string]string{"adv3/adv3.go": src}, map[string]string{
			"check-cast-validation": "true",
		}, "adv3")
		assertHasCategory(t, diags, CategoryUnvalidatedCast, 2)
	})

	t.Run("uninvoked_closure_bindings_nested_log_call_and_indirect_ptrs", func(t *testing.T) {
		t.Parallel()

		src := `package adv4

import (
	"errors"
	"log"
)

type CommandName string

func (c CommandName) Validate() error {
	if c == "" {
		return errors.New("empty")
	}
	return nil
}

type Holder struct {
	Name CommandName
}

//plint:ignore -- helper
func consumeAndFormat(c CommandName) string { return string(c) }

func overwriteCmd(dst *CommandName, src CommandName) { *dst = src }

func mutateHolder(h *Holder) { h.Name = "" }

//plint:ignore -- raw test input
func uninvokedMethodBindingClosureFlagged(raw string) error {
	x := CommandName(raw) // want "type conversion to CommandName from non-constant without Validate\\(\\) check"
	var fn func() error
	cb := func() { fn = x.Validate }
	_ = cb
	if err := fn(); err != nil {
		return err
	}
	return nil
}

//plint:ignore -- raw test input
func nestedConsumeInsideLogInFailureBranchFlagged(items []string) {
	for _, raw := range items {
		x := CommandName(raw) // want "type conversion to CommandName from non-constant without Validate\\(\\) check"
		if err := x.Validate(); err != nil {
			log.Println(consumeAndFormat(x))
			continue
		}
		_ = x
	}
}

//plint:ignore -- raw test input
func indirectCmdPtrOverwriteInconclusive(raw string) error {
	a := CommandName(raw) // want "type conversion to CommandName from non-constant has inconclusive Validate\\(\\) path analysis"
	b := CommandName("safe")
	_ = b.Validate()
	overwriteCmd(&a, b)
	return a.Validate()
}

//plint:ignore -- raw test input
func indirectHolderFieldMutateInconclusive(raw string) error {
	h := Holder{Name: CommandName(raw)} // want "type conversion to CommandName from non-constant has inconclusive Validate\\(\\) path analysis"
	mutateHolder(&h)
	return h.Name.Validate()
}
`
		diags := runRegressionAnalyzer(t, map[string]string{"adv4/adv4.go": src}, map[string]string{
			"check-cast-validation": "true",
		}, "adv4")
		assertHasCategory(t, diags, CategoryUnvalidatedCast, 2)
		assertHasCategory(t, diags, CategoryUnvalidatedCastInconclusive, 2)
	})

	t.Run("conditional_summary_closure_mutator_sentinel_stdlib_and_safe_forms", func(t *testing.T) {
		t.Parallel()

		src := `package adv5

import (
	"errors"
	"fmt"
	"strings"
)

type Label string

type Thing struct {
	//plint:ignore -- test field
	name string
}

func (t *Thing) Validate() error {
	if t.name == "" {
		return errors.New("empty")
	}
	return nil
}

//plint:ignore -- flag
var condInitFlag bool

var ErrExported = errors.New("exported mutable")
var errConditional error
var errLocalUnconditional = errors.New("local sentinel")

func init() {
	if condInitFlag {
		errConditional = errors.New("maybe nil")
	}
}

// NewThingClosureMutate flags post-validation closure mutation.
func NewThingClosureMutate(raw Label) (*Thing, error) { // want "constructor adv5\\.NewThingClosureMutate returns adv5\\.Thing which has Validate\\(\\) but never calls it"
	t := &Thing{name: "ok"}
	cb := func() { t.name = "" }
	if err := t.Validate(); err != nil {
		return nil, err
	}
	cb()
	return t, nil
}

// NewThingErrorsAsNotReadOnly keeps errors.As after Validate inconclusive.
func NewThingErrorsAsNotReadOnly(raw Label, srcErr error) (*Thing, error) { // want "constructor adv5\\.NewThingErrorsAsNotReadOnly returns adv5\\.Thing with inconclusive Validate\\(\\) path analysis"
	t := &Thing{name: string(raw)}
	if err := t.Validate(); err != nil {
		return nil, err
	}
	_ = errors.As(srcErr, &t)
	_ = fmt.Sprintf("%p", t)
	_ = strings.TrimSpace(t.name)
	return t, nil
}

// NewThingSscanfNotReadOnly keeps fmt.Sscanf after Validate inconclusive.
func NewThingSscanfNotReadOnly(raw Label) (*Thing, error) { // want "constructor adv5\\.NewThingSscanfNotReadOnly returns adv5\\.Thing with inconclusive Validate\\(\\) path analysis"
	t := &Thing{name: string(raw)}
	if err := t.Validate(); err != nil {
		return nil, err
	}
	_, _ = fmt.Sscanf(string(raw), "%s", &t.name)
	return t, nil
}

// NewThingExportedSentinelInconclusive rejects mutable exported globals.
func NewThingExportedSentinelInconclusive(raw Label, fail bool) (*Thing, error) { // want "constructor adv5\\.NewThingExportedSentinelInconclusive returns adv5\\.Thing with inconclusive Validate\\(\\) path analysis"
	t := &Thing{name: string(raw)}
	if fail {
		return t, ErrExported
	}
	if err := t.Validate(); err != nil {
		return nil, err
	}
	return t, nil
}

// NewThingConditionalSentinelInconclusive rejects conditionally initialized globals.
func NewThingConditionalSentinelInconclusive(raw Label, fail bool) (*Thing, error) { // want "constructor adv5\\.NewThingConditionalSentinelInconclusive returns adv5\\.Thing with inconclusive Validate\\(\\) path analysis"
	t := &Thing{name: string(raw)}
	if fail {
		return t, errConditional
	}
	if err := t.Validate(); err != nil {
		return nil, err
	}
	return t, nil
}

// NewThingUnconditionalLocalSentinelSafe accepts non-exported unconditional init sentinels.
func NewThingUnconditionalLocalSentinelSafe(raw Label, fail bool) (*Thing, error) { // want NewThingUnconditionalLocalSentinelSafe:"protocol-summary:v5:adv5:adv5.NewThingUnconditionalLocalSentinelSafe:1"
	if fail {
		return nil, errLocalUnconditional
	}
	t := &Thing{name: string(raw)}
	if err := t.Validate(); err != nil {
		return nil, err
	}
	return t, nil
}
`
		diags := runRegressionAnalyzer(t, map[string]string{"adv5/adv5.go": src}, map[string]string{
			"check-constructor-validates": "true",
		}, "adv5")
		assertHasCategory(t, diags, CategoryMissingConstructorValidate, 1)
		assertHasCategory(t, diags, CategoryMissingConstructorValidateInc, 4)
	})

	t.Run("safe_aliases_copy_join_and_cross_package_summary", func(t *testing.T) {
		t.Parallel()

		factorySrc := `package factory

import "errors"

type CommandName string

func (c CommandName) Validate() error {
	if c == "" {
		return errors.New("empty")
	}
	return nil
}

//plint:ignore -- raw test input
// BuildValidated exports conditional validation summary across packages.
func BuildValidated(raw string) (CommandName, error) { // want BuildValidated:"protocol-summary:v5:factory:factory.BuildValidated:1"
	c := CommandName(raw)
	if err := c.Validate(); err != nil {
		return "", err
	}
	return c, nil
}
`
		consumerSrc := `package consumer

import (
	"errors"

	"factory"
)

type Holder struct {
	Name factory.CommandName
}

//plint:ignore -- raw test input
func errorsJoinAndValueSpecSafe(raw string, other error) error {
	x := factory.CommandName(raw)
	var y = x
	if err := y.Validate(); err != nil {
		return errors.Join(err, other)
	}
	_ = y
	return nil
}

//plint:ignore -- raw test input
func structCopyFieldSafe(raw string) error {
	h := Holder{Name: factory.CommandName(raw)}
	h2 := h
	return h2.Name.Validate()
}

//plint:ignore -- raw test input
func crossPkgValidatedSafe(raw string) (factory.CommandName, error) {
	c, err := factory.BuildValidated(raw)
	if err != nil {
		return "", err
	}
	return c, nil
}

//plint:ignore -- raw test input
func shortCircuitValidateRightOperandNotSilentlySafe(raw string, ready bool) error {
	x := factory.CommandName(raw) // want "type conversion to factory.CommandName from non-constant"
	if ok := ready && (x.Validate() == nil); ok {
		return nil
	}
	return nil
}
`
		diags := runRegressionAnalyzer(t, map[string]string{
			"factory/factory.go":   factorySrc,
			"consumer/consumer.go": consumerSrc,
		}, map[string]string{
			"check-cast-validation":       "true",
			"check-use-before-validate":   "true",
			"check-constructor-validates": "true",
		}, "factory", "consumer")
		assertHasCategory(t, diags, CategoryUnvalidatedCast, 1)
		assertNoRegressionCategory(t, diags, CategoryUnvalidatedCastInconclusive)
		assertNoRegressionCategory(t, diags, CategoryUseBeforeValidateSameBlock)
		assertNoRegressionCategory(t, diags, CategoryUseBeforeValidateCrossBlock)
	})

	t.Run("short-circuit RHS call bypass soundness", func(t *testing.T) {
		t.Parallel()

		const src = `package scpkg

import "os"

type CommandName string

func (c CommandName) Validate() error {
	if c == "" {
		return os.ErrInvalid
	}
	return nil
}

func ready() bool { return true }
func readyB() bool { return true }

func fatalHelper() bool {
	os.Exit(1)
	return true
}

func validateHelper(c *CommandName) bool {
	return c.Validate() == nil
}

//plint:ignore -- raw test input
func shortCircuitTwoCallFatalRHS(raw string) CommandName {
	x := CommandName(raw) // want "has inconclusive Validate\\(\\) path analysis"
	if ready() && fatalHelper() {
		return ""
	}
	return x
}

//plint:ignore -- raw test input
func shortCircuitOneCallFatalRHS(raw string, cond bool) CommandName {
	x := CommandName(raw) // want "has inconclusive Validate\\(\\) path analysis"
	if cond && fatalHelper() {
		return ""
	}
	return x
}

//plint:ignore -- raw test input
func shortCircuitValidatingHelperRHS(raw string) CommandName {
	x := CommandName(raw) // want "has inconclusive Validate\\(\\) path analysis"
	if ready() && validateHelper(&x) {
		return x
	}
	return x
}

//plint:ignore -- raw test input
func shortCircuitMethodValueValidateRHS(raw string) CommandName {
	x := CommandName(raw) // want "has inconclusive Validate\\(\\) path analysis"
	vf := x.Validate
	if ready() && (vf() == nil) {
		return x
	}
	return x
}

//plint:ignore -- raw test input
func shortCircuitAssignValidatingHelperRHS(raw string) CommandName {
	x := CommandName(raw) // want "type conversion to CommandName from non-constant"
	ok := ready() && validateHelper(&x)
	_ = ok
	return x
}

//plint:ignore -- raw test input
func shortCircuitAssignMethodValueValidateRHS(raw string) CommandName {
	x := CommandName(raw) // want "type conversion to CommandName from non-constant"
	vf := x.Validate
	ok := ready() && (vf() == nil)
	_ = ok
	return x
}

//plint:ignore -- raw test input
func shortCircuitValidatedBeforeSafe(raw string) (CommandName, error) {
	x := CommandName(raw)
	if err := x.Validate(); err != nil {
		return "", err
	}
	if ready() && readyB() {
		return x, nil
	}
	return x, nil
}
`
		diags := runRegressionAnalyzer(t, map[string]string{"scpkg/sc.go": src}, map[string]string{
			"check-cast-validation":     "true",
			"check-use-before-validate": "true",
		}, "scpkg")
		assertHasCategory(t, diags, CategoryUnvalidatedCast, 2)
		assertHasCategory(t, diags, CategoryUnvalidatedCastInconclusive, 4)
	})
}

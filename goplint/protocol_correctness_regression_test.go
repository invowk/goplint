// SPDX-License-Identifier: MPL-2.0

package goplint

import "testing"

func TestProtocolRegressionFalsePositivesCastAndUBV(t *testing.T) {
	t.Parallel()

	t.Run("FP1_wrapped_separate_and_naked_error_returns", func(t *testing.T) {
		t.Parallel()

		src := `package fp1

import (
	"errors"
	"fmt"
)

type CommandName string

func (c CommandName) Validate() error {
	if c == "" {
		return errors.New("empty")
	}
	return nil
}

//plint:ignore -- raw test input
func wrappedErrorf(raw string) error {
	x := CommandName(raw)
	if err := x.Validate(); err != nil {
		return fmt.Errorf("invalid: %w", err)
	}
	return nil
}

//plint:ignore -- raw test input
func separateErrCheck(raw string) error {
	x := CommandName(raw)
	err := x.Validate()
	if err != nil {
		return fmt.Errorf("bad: %w", err)
	}
	return nil
}

//plint:ignore -- raw test input
func nakedReturnOnError(raw string) (out CommandName, err error) {
	x := CommandName(raw)
	if err = x.Validate(); err != nil {
		return
	}
	return x, nil
}

//plint:ignore -- raw test input
func continuedAfterFailureStillFlagged(raw string) error {
	x := CommandName(raw) // want "type conversion to CommandName from non-constant without Validate\\(\\) check"
	if err := x.Validate(); err != nil {
		_ = err
	}
	return nil
}

//plint:ignore -- raw test input
func nakedReturnLeaksUnvalidatedTargetStillFlagged(raw string) (out CommandName, err error) {
	out = CommandName(raw) // want "type conversion to CommandName from non-constant without Validate\\(\\) check"
	if err = out.Validate(); err != nil {
		return
	}
	return out, nil
}
`
		diags := runRegressionAnalyzer(t, map[string]string{"fp1/fp1.go": src}, map[string]string{
			"check-cast-validation":       "true",
			"check-use-before-validate":   "true",
			"check-constructor-validates": "true",
		}, "fp1")
		assertHasCategory(t, diags, CategoryUnvalidatedCast, 2)
		assertNoRegressionCategory(t, diags, CategoryUseBeforeValidateSameBlock)
		assertNoRegressionCategory(t, diags, CategoryUnvalidatedCastInconclusive)
	})

	t.Run("FP2_log_in_failure_branch_vs_pre_validate_use", func(t *testing.T) {
		t.Parallel()

		src := `package fp2

import (
	"errors"
	"fmt"
	"log"
)

type CommandName string

func (c CommandName) Validate() error {
	if c == "" {
		return errors.New("empty")
	}
	return nil
}

//plint:ignore -- raw test input
func logOnFailureSafe(raw string) error {
	x := CommandName(raw)
	if err := x.Validate(); err != nil {
		log.Printf("invalid %v: %v", x, err)
		return err
	}
	return nil
}

//plint:ignore -- raw test input
func printBeforeValidateFlagged(raw string) error {
	x := CommandName(raw) // want "variable x of type CommandName used before Validate\\(\\) in same block"
	fmt.Println(x)
	return x.Validate()
}
`
		diags := runRegressionAnalyzer(t, map[string]string{"fp2/fp2.go": src}, map[string]string{
			"check-cast-validation":     "true",
			"check-use-before-validate": "true",
		}, "fp2")
		assertHasCategory(t, diags, CategoryUseBeforeValidateSameBlock, 1)
		assertNoRegressionCategory(t, diags, CategoryUnvalidatedCast)
	})

	t.Run("FP3_compound_predicate_retains_err_nil", func(t *testing.T) {
		t.Parallel()

		src := `package fp3

import "errors"

type CommandName string

func (c CommandName) Validate() error {
	if c == "" {
		return errors.New("empty")
	}
	return nil
}

//plint:ignore -- external guard
func isReady() bool { return true }

//plint:ignore -- raw test input
func compoundErrNil(raw string) (CommandName, error) {
	x := CommandName(raw)
	err := x.Validate()
	if err == nil && isReady() {
		return x, nil
	}
	if err != nil {
		return "", err
	}
	return "", errors.New("not ready")
}
`
		diags := runRegressionAnalyzer(t, map[string]string{"fp3/fp3.go": src}, map[string]string{
			"check-cast-validation": "true",
		}, "fp3")
		assertNoRegressionCategory(t, diags, CategoryUnvalidatedCast)
		assertNoRegressionCategory(t, diags, CategoryUnvalidatedCastInconclusive)
	})

	t.Run("FP4_composite_lit_field_cast", func(t *testing.T) {
		t.Parallel()

		src := `package fp4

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
func compositeValueValidated(raw string) error {
	h := Holder{Name: CommandName(raw)}
	return h.Name.Validate()
}

//plint:ignore -- raw test input
func compositePointerValidated(raw string) error {
	h := &Holder{Name: CommandName(raw)}
	return h.Name.Validate()
}

//plint:ignore -- raw test input
func compositeUnvalidatedFlagged(raw string) Holder {
	h := Holder{Name: CommandName(raw)} // want "type conversion to CommandName from non-constant without Validate\\(\\) check"
	return h
}
`
		diags := runRegressionAnalyzer(t, map[string]string{"fp4/fp4.go": src}, map[string]string{
			"check-cast-validation": "true",
		}, "fp4")
		assertHasCategory(t, diags, CategoryUnvalidatedCast, 1)
	})

	t.Run("FP5_loop_multi_stmt_continue_and_break", func(t *testing.T) {
		t.Parallel()

		src := `package fp5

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

//plint:ignore -- raw test input
func loopMultiStmtContinue(items []string) {
	for _, raw := range items {
		x := CommandName(raw)
		if err := x.Validate(); err != nil {
			log.Println(err)
			continue
		}
		_ = x
	}
}

//plint:ignore -- raw test input
func loopLabeledContinueAndLocalBreak(items []string) {
outer:
	for _, raw := range items {
		x := CommandName(raw)
		if err := x.Validate(); err != nil {
			log.Println(err)
			continue outer
		}
		_ = x
	}
	for _, raw := range items {
		y := CommandName(raw)
		if err := y.Validate(); err != nil {
			log.Println(err)
			break
		}
		_ = y
	}
}

//plint:ignore -- raw test input
func outerVarBreakFlagged(items []string) CommandName {
	var out CommandName
	for _, raw := range items {
		out = CommandName(raw) // want "type conversion to CommandName from non-constant without Validate\\(\\) check"
		if err := out.Validate(); err != nil {
			break
		}
	}
	return out
}
`
		diags := runRegressionAnalyzer(t, map[string]string{"fp5/fp5.go": src}, map[string]string{
			"check-cast-validation": "true",
		}, "fp5")
		assertHasCategory(t, diags, CategoryUnvalidatedCast, 1)
	})

	t.Run("FP6_local_alias_copy_before_validate", func(t *testing.T) {
		t.Parallel()

		src := `package fp6

import "errors"

type CommandName string

func (c CommandName) Validate() error {
	if c == "" {
		return errors.New("empty")
	}
	return nil
}

var sink CommandName

//plint:ignore -- raw test input
func localAliasBeforeValidateSafe(raw string) error {
	x := CommandName(raw)
	y := x
	if err := y.Validate(); err != nil {
		return err
	}
	_ = y
	return nil
}

//plint:ignore -- raw test input
func globalAssignBeforeValidateFlagged(raw string) error {
	x := CommandName(raw) // want "variable x of type CommandName used before Validate\\(\\) in same block"
	sink = x
	return x.Validate()
}
`
		diags := runRegressionAnalyzer(t, map[string]string{"fp6/fp6.go": src}, map[string]string{
			"check-cast-validation":     "true",
			"check-use-before-validate": "true",
		}, "fp6")
		assertHasCategory(t, diags, CategoryUseBeforeValidateSameBlock, 1)
		assertNoRegressionCategory(t, diags, CategoryUnvalidatedCast)
	})
}

func TestProtocolRegressionSummariesAndInconclusives(t *testing.T) {
	t.Parallel()

	t.Run("FP7_conditional_factory_summary_fact", func(t *testing.T) {
		t.Parallel()

		src := `package fp7

import "errors"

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

// NewThingValidated exercises exported multi-statement constructor summary export.
func NewThingValidated(raw Label) (*Thing, error) { // want NewThingValidated:"protocol-summary:v5:fp7:fp7.NewThingValidated:1"
	t := &Thing{name: string(raw)}
	if err := t.Validate(); err != nil {
		return nil, err
	}
	return t, nil
}

// NewThingPartial must not export a result validation summary.
func NewThingPartial(raw Label, strict bool) (*Thing, error) { // want "constructor fp7\\.NewThingPartial returns fp7\\.Thing which has Validate\\(\\) but never calls it"
	t := &Thing{name: string(raw)}
	if strict {
		if err := t.Validate(); err != nil {
			return nil, err
		}
	}
	return t, nil
}
`
		diags := runRegressionAnalyzer(t, map[string]string{"fp7/fp7.go": src}, map[string]string{
			"check-constructor-validates": "true",
		}, "fp7")
		assertHasCategory(t, diags, CategoryMissingConstructorValidate, 1)
	})

	t.Run("INC2_INC3_INC4_constructor_sentinel_shortcircuit_stdlib", func(t *testing.T) {
		t.Parallel()

		src := `package incpack

import (
	"errors"
	"fmt"
	"strings"
)

type MyErr struct{}

func (MyErr) Error() string { return "my err" }

var errSentinel = errors.New("sentinel error")

func newHelperErr() error { return errors.New("helper error") }

type Label string

func (l Label) Validate() error { return nil }
func (l Label) String() string  { return string(l) }

type Thing struct {
	name Label
}

func (t *Thing) Validate() error {
	if t.name == "" {
		return errors.New("empty")
	}
	return nil
}

//plint:ignore -- test flag
func readyA() bool { return true }

//plint:ignore -- test flag
func readyB() bool { return true }

// NewThingWithSentinel validates clean error provenance and read-only stdlib calls.
func NewThingWithSentinel(raw Label) (*Thing, error) {
	if raw == "a" {
		return nil, errSentinel
	}
	if raw == "b" {
		return nil, MyErr{}
	}
	if raw == "c" {
		return nil, newHelperErr()
	}
	t := &Thing{name: raw}
	if err := t.Validate(); err != nil {
		return nil, err
	}
	if readyA() && readyB() {
		_ = fmt.Sprintf("%p", t)
		_ = strings.TrimSpace(string(t.name))
	}
	return t, nil
}

type sinkIface interface {
	Touch(*Thing)
}

// NewThingUnknownInterface remains inconclusive.
func NewThingUnknownInterface(raw Label, s sinkIface) (*Thing, error) { // want "constructor incpack\\.NewThingUnknownInterface returns incpack\\.Thing with inconclusive Validate\\(\\) path analysis"
	t := &Thing{name: raw}
	if err := t.Validate(); err != nil {
		return nil, err
	}
	s.Touch(t)
	return t, nil
}
`
		diags := runRegressionAnalyzer(t, map[string]string{"incpack/incpack.go": src}, map[string]string{
			"check-constructor-validates": "true",
		}, "incpack")
		assertHasCategory(t, diags, CategoryMissingConstructorValidateInc, 1)
		assertNoRegressionCategory(t, diags, CategoryMissingConstructorValidate)
	})
}

func TestProtocolRegressionFalseNegatives(t *testing.T) {
	t.Parallel()

	t.Run("FN1_branch_bound_method_value", func(t *testing.T) {
		t.Parallel()

		src := `package fn1

type CommandName string

func (c CommandName) Validate() error { return nil }

func noop() error { return nil }

//plint:ignore -- raw test input
func branchBoundMethodValueFlagged(raw string, cond bool) error {
	x := CommandName(raw) // want "type conversion to CommandName from non-constant without Validate\\(\\) check"
	var fn func() error
	if cond {
		fn = noop
	} else {
		fn = x.Validate
	}
	if err := fn(); err != nil {
		return err
	}
	return nil
}
`
		diags := runRegressionAnalyzer(t, map[string]string{"fn1/fn1.go": src}, map[string]string{
			"check-cast-validation": "true",
		}, "fn1")
		assertHasCategory(t, diags, CategoryUnvalidatedCast, 1)
	})

	t.Run("FN2_FN3_post_validate_direct_and_deferred_mutation", func(t *testing.T) {
		t.Parallel()

		src := `package fn23

import "errors"

type NameArg string

type Thing struct {
	//plint:ignore -- test fields
	name string
	//plint:ignore -- test fields
	count int
}

func (t *Thing) Validate() error {
	if t.name == "" {
		return errors.New("empty")
	}
	return nil
}

// NewThingPostValidateWrite flags post-validation field mutation.
func NewThingPostValidateWrite(raw NameArg) (*Thing, error) { // want "constructor fn23\\.NewThingPostValidateWrite returns fn23\\.Thing which has Validate\\(\\) but never calls it"
	t := &Thing{name: "init"}
	if err := t.Validate(); err != nil {
		return nil, err
	}
	t.name = string(raw)
	return t, nil
}

// NewThingPostValidateIncDec flags post-validation increment mutation.
func NewThingPostValidateIncDec(raw NameArg) (*Thing, error) { // want "constructor fn23\\.NewThingPostValidateIncDec returns fn23\\.Thing which has Validate\\(\\) but never calls it"
	t := &Thing{name: string(raw)}
	if err := t.Validate(); err != nil {
		return nil, err
	}
	t.count++
	return t, nil
}

// NewThingUnnamedErrDeferredMutation flags deferred mutation even with unnamed error return.
func NewThingUnnamedErrDeferredMutation(raw NameArg) (*Thing, error) { // want "constructor fn23\\.NewThingUnnamedErrDeferredMutation returns fn23\\.Thing which has Validate\\(\\) but never calls it"
	t := &Thing{name: "ok"}
	defer func() {
		t.name = string(raw)
	}()
	if err := t.Validate(); err != nil {
		return nil, err
	}
	return t, nil
}
`
		diags := runRegressionAnalyzer(t, map[string]string{"fn23/fn23.go": src}, map[string]string{
			"check-constructor-validates": "true",
		}, "fn23")
		assertHasCategory(t, diags, CategoryMissingConstructorValidate, 3)
	})

	t.Run("FN4_FN6_FN7_FN9_FN10_cast_ubv_alias_and_recover", func(t *testing.T) {
		t.Parallel()

		src := `package fnother

import (
	"errors"
	"fmt"
)

type CommandName string

func (c CommandName) Validate() error {
	if c == "" {
		return errors.New("empty")
	}
	return nil
}

//plint:ignore -- domain helper
func execDomain(c CommandName) string { return string(c) }

type Holder struct {
	Cmd CommandName
}

func consume(CommandName) {}

func redirect(dst **CommandName, src *CommandName) {
	*dst = src
}

//plint:ignore -- raw test input
func autoSkipNoCallTunnel(raw string) {
	fmt.Println(execDomain(CommandName(raw))) // want "type conversion to CommandName from non-constant without Validate\\(\\) check"
}

//plint:ignore -- raw test input
func unkeyedCompositeUBV(raw string) error {
	x := CommandName(raw) // want "variable x of type CommandName used before Validate\\(\\) in same block"
	_ = Holder{x}
	return x.Validate()
}

//plint:ignore -- raw test input
func concatBinaryUBV(raw string) error {
	x := CommandName(raw) // want "variable x of type CommandName used before Validate\\(\\) in same block"
	_ = x + "suffix"
	return x.Validate()
}

//plint:ignore -- raw test input
func comparisonGuardNotUBV(raw string) error {
	x := CommandName(raw)
	if x == "" {
		return x.Validate()
	}
	return x.Validate()
}

//plint:ignore -- raw test input
func asyncClosureCaptureUBV(raw string) error {
	x := CommandName(raw) // want "variable x of type CommandName used before Validate\\(\\) in same block"
	cb := func() {
		consume(x)
	}
	_ = cb
	return x.Validate()
}

//plint:ignore -- raw test input
func indirectPointerRedirectFlagged(raw string) error {
	a := CommandName(raw) // want "type conversion to CommandName from non-constant has inconclusive Validate\\(\\) path analysis"
	b := CommandName("safe")
	_ = b.Validate()
	p := &a
	redirect(&p, &b)
	return (*p).Validate()
}

//plint:ignore -- raw test input
func panicWithRecoverReachable(raw string, boom bool) {
	defer func() {
		_ = recover()
	}()
	x := CommandName(raw) // want "type conversion to CommandName from non-constant without Validate\\(\\) check"
	if boom {
		panic("boom")
	}
	if err := x.Validate(); err != nil {
		return
	}
	_ = x
}
`
		diags := runRegressionAnalyzer(t, map[string]string{"fnother/fnother.go": src}, map[string]string{
			"check-cast-validation":     "true",
			"check-use-before-validate": "true",
		}, "fnother")
		assertHasCategory(t, diags, CategoryUnvalidatedCast, 2)
		assertHasCategory(t, diags, CategoryUseBeforeValidateSameBlock, 3)
		assertHasCategory(t, diags, CategoryUnvalidatedCastInconclusive, 1)
	})
}

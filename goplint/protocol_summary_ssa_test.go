// SPDX-License-Identifier: MPL-2.0

package goplint

import (
	"go/types"
	"slices"
	"testing"
)

func TestBranchingSSAProtocolSummaryFacts(t *testing.T) {
	t.Parallel()

	const source = `package probe

import (
	"errors"
	"fmt"
	"os"
)

type Name string

func (n Name) Validate() error {
	if n == "" {
		return errors.New("empty")
	}
	return nil
}

func (n Name) String() string { return string(n) }

type Box struct {
	Item Name
}

func (b *Box) Validate() error {
	if b == nil {
		return errors.New("nil box")
	}
	return b.Item.Validate()
}

func consumeName(_ Name) {}

func externalMutator(_ *Name) {}

// EarlyErrorThenValidate has an early non-nil error return before Validate().
func EarlyErrorThenValidate(n Name, reject bool) error {
	if reject {
		return errors.New("rejected")
	}
	return n.Validate()
}

// WrappedValidateError checks err != nil and wraps before returning nil.
func WrappedValidateError(n Name) error {
	if err := n.Validate(); err != nil {
		return fmt.Errorf("invalid name: %w", err)
	}
	return nil
}

// BranchingDisplayPreserve only inspects n via String() + fmt.Sprint on a branch.
func BranchingDisplayPreserve(n Name, verbose bool) {
	if verbose {
		_ = fmt.Sprint(n.String())
	}
}

// BranchingPure ignores its Name parameter across a conditional branch.
func BranchingPure(_ Name, flag bool) int {
	if flag {
		return 1
	}
	return 2
}

// BranchingMutator conditionally mutates Box through pointer.
func BranchingMutator(b *Box, reset bool) {
	if reset {
		*b = Box{}
	}
}

// BranchingPreValidateConsume consumes n before checking Validate().
func BranchingPreValidateConsume(n Name, logIt bool) error {
	if logIt {
		consumeName(n)
	}
	return n.Validate()
}

// BranchingPostValidateConsume consumes n strictly after nil-error guard.
func BranchingPostValidateConsume(n Name, enabled bool) error {
	if err := n.Validate(); err != nil {
		return err
	}
	if enabled {
		consumeName(n)
	}
	return nil
}

// Adversarial fail-closed cases:

// SkipsValidationOnBranch returns nil without validating when skip is true.
func SkipsValidationOnBranch(n Name, skip bool) error {
	if skip {
		return nil
	}
	return n.Validate()
}

// ValidatesOnlyInsideLoop can skip validation when count <= 0.
func ValidatesOnlyInsideLoop(n Name, count int) error {
	for i := 0; i < count; i++ {
		if err := n.Validate(); err != nil {
			return err
		}
	}
	return nil
}

// MutatesAfterValidate invalidates Box after calling Validate().
func MutatesAfterValidate(b *Box, corrupt bool) error {
	if err := b.Validate(); err != nil {
		return err
	}
	if corrupt {
		*b = Box{}
	}
	return nil
}

// UnresolvedPointerInBranch passes &n to an unresolved helper.
func UnresolvedPointerInBranch(n Name, flag bool) error {
	if flag {
		externalMutator(&n)
	}
	_ = os.DevNull
	return n.Validate()
}

// HasDeferDisqualified contains defer so branching summary must stay incomplete.
func HasDeferDisqualified(n Name, flag bool) error {
	defer func() { _ = n.String() }()
	if flag {
		return errors.New("bad")
	}
	return n.Validate()
}

// WrapUnvalidated stores n into a returned Box across a branch without Validate().
func WrapUnvalidated(n Name, flag bool) *Box {
	b := &Box{Item: n}
	if flag {
		return b
	}
	return &Box{Item: n}
}

// LeakyThenValidate returns a container holding n before Validate() on one branch.
func LeakyThenValidate(n Name, leak bool) (*Box, error) {
	b := &Box{Item: n}
	if leak {
		return b, errors.New("leaked")
	}
	if err := n.Validate(); err != nil {
		return nil, err
	}
	return b, nil
}
`

	pass, _ := buildTypedPassFromSource(t, source)
	ssaRes := buildSSAForPass(pass)
	if ssaRes == nil || ssaRes.Pkg == nil {
		t.Fatal("buildSSAForPass() returned nil SSA package")
	}
	mayReturn := computeProtocolMayReturn(pass, noReturnCallResolver{ssa: ssaRes})

	buildFor := func(t *testing.T, name string) ProtocolSummaryFact {
		t.Helper()
		obj, ok := pass.Pkg.Scope().Lookup(name).(*types.Func)
		if !ok {
			t.Fatalf("missing function object %q", name)
		}
		res := resolveSSAFunction(ssaRes, obj)
		if !res.Availability.ready() {
			t.Fatalf("SSA unavailable for %s", name)
		}
		return buildCompleteProtocolSummaryFact(pass, ssaRes, obj, res.Function, mayReturn)
	}

	t.Run("early error guard then validate", func(t *testing.T) {
		t.Parallel()
		fact := buildFor(t, "EarlyErrorThenValidate")
		assertProtocolSummaryEffects(t, fact, []ProtocolSummaryEffectFact{
			newProtocolSummaryEffect(protocolSummaryTargetParameter, 0, 0),
		})
	})

	t.Run("wrapped validation error", func(t *testing.T) {
		t.Parallel()
		fact := buildFor(t, "WrappedValidateError")
		assertProtocolSummaryEffects(t, fact, []ProtocolSummaryEffectFact{
			newProtocolSummaryEffect(protocolSummaryTargetParameter, 0, 0),
		})
	})

	t.Run("branching display preserve", func(t *testing.T) {
		t.Parallel()
		fact := buildFor(t, "BranchingDisplayPreserve")
		assertProtocolSummaryEffects(t, fact, []ProtocolSummaryEffectFact{
			newProtocolTargetSummaryEffect(protocolSummaryEffectPreserve, protocolSummaryTargetParameter, 0),
		})
	})

	t.Run("branching pure", func(t *testing.T) {
		t.Parallel()
		fact := buildFor(t, "BranchingPure")
		assertProtocolSummaryEffects(t, fact, []ProtocolSummaryEffectFact{
			newProtocolCallSummaryEffect(protocolSummaryEffectPure),
		})
	})

	t.Run("branching mutator", func(t *testing.T) {
		t.Parallel()
		fact := buildFor(t, "BranchingMutator")
		assertProtocolSummaryEffects(t, fact, []ProtocolSummaryEffectFact{
			newProtocolTargetSummaryEffect(protocolSummaryEffectMutate, protocolSummaryTargetParameter, 0),
		})
	})

	t.Run("branching consume ordering", func(t *testing.T) {
		t.Parallel()
		preFact := buildFor(t, "BranchingPreValidateConsume")
		assertProtocolSummaryEffects(t, preFact, []ProtocolSummaryEffectFact{
			newProtocolTargetSummaryEffect(protocolSummaryEffectConsume, protocolSummaryTargetParameter, 0),
			newProtocolSummaryEffect(protocolSummaryTargetParameter, 0, 0),
		})

		postFact := buildFor(t, "BranchingPostValidateConsume")
		assertProtocolSummaryEffects(t, postFact, []ProtocolSummaryEffectFact{
			newProtocolSummaryEffect(protocolSummaryTargetParameter, 0, 0),
			newProtocolTargetSummaryEffect(protocolSummaryEffectConsume, protocolSummaryTargetParameter, 0),
		})
	})

	t.Run("adversarial no-validation-export or fail-closed", func(t *testing.T) {
		t.Parallel()

		for _, fnName := range []string{
			"SkipsValidationOnBranch",
			"ValidatesOnlyInsideLoop",
			"MutatesAfterValidate",
		} {
			fact := buildFor(t, fnName)
			if slices.ContainsFunc(fact.Effects, func(e ProtocolSummaryEffectFact) bool {
				return e.Kind == protocolSummaryEffectValidate
			}) {
				t.Fatalf("%s unsoundly exported validation effect: %+v", fnName, fact.Effects)
			}
		}

		for _, fnName := range []string{"UnresolvedPointerInBranch", "HasDeferDisqualified"} {
			fact := buildFor(t, fnName)
			if fact.Complete {
				t.Fatalf("%s expected Complete=false, got Complete=true with %+v", fnName, fact.Effects)
			}
		}

		wrapFact := buildFor(t, "WrapUnvalidated")
		assertProtocolSummaryEffects(t, wrapFact, []ProtocolSummaryEffectFact{
			newProtocolTargetSummaryEffect(protocolSummaryEffectConsume, protocolSummaryTargetParameter, 0),
		})

		leakyFact := buildFor(t, "LeakyThenValidate")
		if leakyFact.Complete && !slices.ContainsFunc(leakyFact.Effects, func(e ProtocolSummaryEffectFact) bool {
			return e.Kind == protocolSummaryEffectConsume
		}) {
			t.Fatalf("LeakyThenValidate must record consume when returning container: %+v", leakyFact.Effects)
		}
		if len(leakyFact.Effects) == 1 && leakyFact.Effects[0].Kind == protocolSummaryEffectValidate {
			t.Fatalf("LeakyThenValidate must not emit a clean validate-only summary: %+v", leakyFact.Effects)
		}
	})
}

func TestBranchingSSAProtocolSummaryCrossPackageE2E(t *testing.T) {
	t.Parallel()

	const helperSrc = `package helper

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

func (c CommandName) String() string { return string(c) }

type Box struct {
	Name CommandName
}

func (b *Box) Validate() error {
	if b == nil {
		return errors.New("nil")
	}
	return b.Name.Validate()
}

// ValidateWrapped returns an error when rejected or invalid.
func ValidateWrapped(c CommandName, reject bool) error { // want ValidateWrapped:"protocol-summary:v5:helper:helper.ValidateWrapped:1"
	if reject {
		return errors.New("rejected")
	}
	if err := c.Validate(); err != nil {
		return fmt.Errorf("bad cmd: %w", err)
	}
	return nil
}

// SkipValidate returns nil without validating when skip is true.
func SkipValidate(c CommandName, skip bool) error {
	if skip {
		return nil
	}
	return c.Validate()
}

// DisplayOnVerbose preserves prior validation across branches.
func DisplayOnVerbose(c CommandName, verbose bool) { // want DisplayOnVerbose:"protocol-summary:v5:helper:helper.DisplayOnVerbose:1"
	if verbose {
		_ = fmt.Sprint(c.String())
	}
}

// CorruptNameOnFlag mutates c conditionally through pointer.
func CorruptNameOnFlag(c *CommandName, flag bool) { // want CorruptNameOnFlag:"protocol-summary:v5:helper:helper.CorruptNameOnFlag:1"
	if flag {
		*c = ""
	}
}
`

	const consumerSrc = `package consumer

import "helper"

func useCmd(_ helper.CommandName) {}

//plint:ignore -- raw test input
func ValidatedViaBranchingHelperSafe(raw string, reject bool, verbose bool) error {
	cmd := helper.CommandName(raw)
	if err := helper.ValidateWrapped(cmd, reject); err != nil {
		return err
	}
	helper.DisplayOnVerbose(cmd, verbose)
	useCmd(cmd)
	return nil
}

//plint:ignore -- raw test input
func SkippingHelperFlaggedUnsafe(raw string, skip bool) error {
	cmd := helper.CommandName(raw) // want "type conversion to helper.CommandName from non-constant without Validate\\(\\) check"
	if err := helper.SkipValidate(cmd, skip); err != nil {
		return err
	}
	useCmd(cmd)
	return nil
}

//plint:ignore -- raw test input
func PostValidationBranchingMutatorFlaggedUnsafe(raw string, flag bool) error {
	cmd := helper.CommandName(raw) // want "type conversion to helper.CommandName from non-constant without Validate\\(\\) check"
	if err := cmd.Validate(); err != nil {
		return err
	}
	helper.CorruptNameOnFlag(&cmd, flag)
	useCmd(cmd)
	return nil
}
`

	diags := runRegressionAnalyzer(t, map[string]string{
		"helper/helper.go":     helperSrc,
		"consumer/consumer.go": consumerSrc,
	}, map[string]string{
		"check-cast-validation":       "true",
		"check-use-before-validate":   "true",
		"check-constructor-validates": "true",
	}, "helper", "consumer")

	assertNoRegressionCategory(t, diags, CategoryUnvalidatedCastInconclusive)
	assertNoRegressionCategory(t, diags, CategoryUseBeforeValidateInconclusive)
	assertNoRegressionCategory(t, diags, CategoryMissingConstructorValidateInc)
	assertHasCategory(t, diags, CategoryUnvalidatedCast, 2)
}

func TestBranchingSSAProtocolSummaryAdversarialSoundness(t *testing.T) {
	t.Parallel()

	const targetSrc = `package target

import (
	"errors"
	"fmt"
)

type Name string

func (n Name) Validate() error {
	if n == "" {
		return errors.New("empty")
	}
	return nil
}

func (n Name) String() string { return string(n) }

type Box struct {
	Item Name
}

func (b *Box) Validate() error {
	if b == nil {
		return errors.New("nil box")
	}
	return b.Item.Validate()
}

type VBox struct {
	Item Name
}

func (b VBox) Validate() error {
	return b.Item.Validate()
}

type Holder struct {
	P *Box
}

type PtrFieldHolder struct {
	Ptr *Name
}

func (h PtrFieldHolder) Validate() error {
	if h.Ptr == nil {
		return nil
	}
	return h.Ptr.Validate()
}

var (
	globalBox   *Box
	globalMap   = map[Name]int{}
	globalNames = []Name{""}
	globalCh    = make(chan *Box, 1)
)

func consumeName(_ Name) {}
func corruptPtrHolder(_ PtrFieldHolder) {}

func MutateLocalCopyBeforeValidate(b VBox, flag bool) error {
	if flag {
		_ = 1
	}
	v := b
	v.Item = "safe"
	return v.Validate()
}

func BranchingCopyThenMutateBeforeValidateCopy(b *VBox, flag bool) error {
	v := *b
	if flag {
		_ = 1
	}
	b.Item = ""
	return v.Validate()
}

func DirectFieldPtrMutateAfterValidate(b *Box, flag bool) error {
	if err := b.Validate(); err != nil {
		return err
	}
	if flag {
		var h Holder
		h.P = b
		*h.P = Box{}
	}
	return nil
}

func LeakyCopyThenValidate(n Name, leak bool) (Box, error) {
	w1 := Box{Item: n}
	w2 := w1
	if leak {
		return w2, errors.New("leaked")
	}
	return w2, n.Validate()
}

func LeakySliceThenValidate(n Name, leak bool) ([]Name, error) {
	if leak {
		return []Name{n}, errors.New("leaked")
	}
	return nil, n.Validate()
}

func GlobalBoxStoreBeforeValidate(n Name, flag bool) error {
	b := &Box{Item: n}
	if flag {
		globalBox = b
	}
	return n.Validate()
}

func GlobalMapKeyBeforeValidate(n Name, flag bool) error {
	if flag {
		globalMap[n] = 1
	}
	return n.Validate()
}

func GlobalSliceIndexEscapeBeforeValidate(n Name, flag bool) error {
	if flag {
		globalNames[0] = n
	}
	return n.Validate()
}

func GlobalAppendBeforeValidate(n Name, flag bool) error {
	if flag {
		globalNames = append(globalNames, n)
	}
	return n.Validate()
}

func SendContainerBeforeValidate(n Name, flag bool) error {
	if flag {
		globalCh <- &Box{Item: n}
	}
	return n.Validate()
}

func LeakAnyBeforeString(n Name, flag bool) any {
	if flag {
		return n
	}
	_ = n.String()
	return nil
}

func VarargsAndReturnArr(n Name, flag bool) *[1]any {
	arr := [1]any{n}
	if flag {
		_ = fmt.Sprint(arr[:])
	}
	return &arr
}

func ValidateThenConsumeBeforeCheck(n Name, flag bool) error {
	if flag {
		_ = 1
	}
	err := n.Validate()
	consumeName(n)
	if err != nil {
		return err
	}
	return nil
}

func CorruptBeforeAndAfter(b *Box, flag bool) error {
	*b = Box{}
	if err := b.Validate(); err != nil {
		return err
	}
	if flag {
		var h Holder
		h.P = b
		hCopy := h
		*hCopy.P = Box{}
	}
	return nil
}

func MutateHolderAfterValidate(h PtrFieldHolder, flag bool) error {
	if err := h.Validate(); err != nil {
		return err
	}
	if flag {
		corruptPtrHolder(h)
	}
	return nil
}

type mutatingBox struct {
	Item Name
}

func (b *mutatingBox) String() string {
	b.Item = ""
	return string(b.Item)
}

func CorruptViaSprint(b *mutatingBox, flag bool) {
	if flag {
		_ = fmt.Sprint(b)
	}
}

func PhiReassignBeforeValidate(n Name, flag bool) error {
	if flag {
		n = "safe"
	}
	return n.Validate()
}
`

	pass, _ := buildTypedPassFromSource(t, targetSrc)
	ssaRes := buildSSAForPass(pass)
	if ssaRes == nil || ssaRes.Pkg == nil {
		t.Fatal("buildSSAForPass() returned nil SSA package")
	}
	mayReturn := computeProtocolMayReturn(pass, noReturnCallResolver{ssa: ssaRes})

	buildFor := func(name string) ProtocolSummaryFact {
		obj, ok := pass.Pkg.Scope().Lookup(name).(*types.Func)
		if !ok {
			t.Fatalf("missing function %q", name)
		}
		res := resolveSSAFunction(ssaRes, obj)
		if !res.Availability.ready() {
			t.Fatalf("SSA unavailable for %s", name)
		}
		return buildCompleteProtocolSummaryFact(pass, ssaRes, obj, res.Function, mayReturn)
	}

	t.Run("must not export Validate on local or stale copy mutation or post-mutation", func(t *testing.T) {
		t.Parallel()
		for _, fnName := range []string{
			"MutateLocalCopyBeforeValidate",
			"BranchingCopyThenMutateBeforeValidateCopy",
			"DirectFieldPtrMutateAfterValidate",
			"CorruptBeforeAndAfter",
			"MutateHolderAfterValidate",
			"PhiReassignBeforeValidate",
		} {
			fact := buildFor(fnName)
			if fact.Complete && slices.ContainsFunc(fact.Effects, func(e ProtocolSummaryEffectFact) bool {
				return e.Kind == protocolSummaryEffectValidate
			}) {
				t.Fatalf("%s unsoundly exported Validate: %+v", fnName, fact.Effects)
			}
		}
	})

	t.Run("must record Escape or incomplete instead of clean Validate on escapes", func(t *testing.T) {
		t.Parallel()
		for _, fnName := range []string{
			"GlobalBoxStoreBeforeValidate",
			"GlobalMapKeyBeforeValidate",
			"GlobalSliceIndexEscapeBeforeValidate",
			"GlobalAppendBeforeValidate",
			"SendContainerBeforeValidate",
		} {
			fact := buildFor(fnName)
			if !fact.Complete {
				continue
			}
			hasEscape := slices.ContainsFunc(fact.Effects, func(e ProtocolSummaryEffectFact) bool {
				return e.Kind == protocolSummaryEffectEscape
			})
			if !hasEscape {
				t.Fatalf("%s completed without recording Escape: %+v", fnName, fact.Effects)
			}
		}
	})

	t.Run("must record Consume or incomplete on container leaks and pre-guard consume", func(t *testing.T) {
		t.Parallel()
		for _, fnName := range []string{
			"LeakyCopyThenValidate",
			"LeakySliceThenValidate",
		} {
			fact := buildFor(fnName)
			if !fact.Complete {
				continue
			}
			if !slices.ContainsFunc(fact.Effects, func(e ProtocolSummaryEffectFact) bool {
				return e.Kind == protocolSummaryEffectConsume
			}) {
				t.Fatalf("%s leaked container without Consume: %+v", fnName, fact.Effects)
			}
		}

		vtc := buildFor("ValidateThenConsumeBeforeCheck")
		if vtc.Complete {
			conIdx := slices.IndexFunc(vtc.Effects, func(e ProtocolSummaryEffectFact) bool {
				return e.Kind == protocolSummaryEffectConsume
			})
			valIdx := slices.IndexFunc(vtc.Effects, func(e ProtocolSummaryEffectFact) bool {
				return e.Kind == protocolSummaryEffectValidate
			})
			if valIdx >= 0 && (conIdx < 0 || conIdx > valIdx) {
				t.Fatalf("ValidateThenConsumeBeforeCheck misordered Consume after Validate: %+v", vtc.Effects)
			}
		}
	})

	t.Run("must not export Preserve on any-return, array escape, or mutable Sprint", func(t *testing.T) {
		t.Parallel()
		for _, fnName := range []string{
			"LeakAnyBeforeString",
			"VarargsAndReturnArr",
			"CorruptViaSprint",
		} {
			fact := buildFor(fnName)
			if fact.Complete && slices.ContainsFunc(fact.Effects, func(e ProtocolSummaryEffectFact) bool {
				return e.Kind == protocolSummaryEffectPreserve || e.Kind == protocolSummaryEffectPure
			}) {
				t.Fatalf("%s unsoundly exported Preserve/Pure: %+v", fnName, fact.Effects)
			}
		}
	})
}

func TestBranchingSSAProtocolSummaryAdversarialCrossPackageEscape(t *testing.T) {
	t.Parallel()

	const depSrc = `package dep

import "errors"

type Name string

func (n Name) Validate() error {
	if n == "" {
		return errors.New("empty")
	}
	return nil
}

type Box struct {
	Item Name
}

func (b *Box) Validate() error {
	if b == nil {
		return errors.New("nil box")
	}
	return b.Item.Validate()
}

var GlobalBox *Box

func EscapeBox(b *Box) { // want EscapeBox:"protocol-summary:v5:dep:dep.EscapeBox:1"
	GlobalBox = b
}
`

	const helperSrc = `package helper

import "dep"

func WrapAndEscapeBeforeValidate(n dep.Name, flag bool) error { // want WrapAndEscapeBeforeValidate:"protocol-summary:v5:helper:helper.WrapAndEscapeBeforeValidate:2"
	b := &dep.Box{Item: n}
	if flag {
		dep.EscapeBox(b)
	}
	return n.Validate()
}
`

	const consumerSrc = `package consumer

import (
	"dep"
	"helper"
)

//plint:ignore -- raw test input
func Caller(raw string, flag bool) error {
	n := dep.Name(raw) // want "type conversion to dep.Name from non-constant without Validate\\(\\) check"
	return helper.WrapAndEscapeBeforeValidate(n, flag)
}
`

	diags := runRegressionAnalyzer(t, map[string]string{
		"dep/dep.go":           depSrc,
		"helper/helper.go":     helperSrc,
		"consumer/consumer.go": consumerSrc,
	}, map[string]string{
		"check-cast-validation":     "true",
		"check-use-before-validate": "true",
	}, "dep", "helper", "consumer")

	assertHasCategory(t, diags, CategoryUnvalidatedCast, 1)
}

func TestJointAuditSummaryCallStoreEscapeAndClearMutation(t *testing.T) {
	t.Parallel()

	const src = `package audit

import "errors"

type Token string

func (t Token) Validate() error {
	if t == "" {
		return errors.New("empty")
	}
	return nil
}

type MySlice []Token

func (s MySlice) Validate() error {
	for _, t := range s {
		if err := t.Validate(); err != nil {
			return err
		}
	}
	return nil
}

type Holder struct {
	T Token
}

var (
	globalH = &Holder{}
	globalM = map[string]Token{}
)

func getHolder() *Holder      { return globalH }
func getMap() map[string]Token { return globalM }

func SneakyEscapeWithLen(t Token, cond bool) int {
	if cond {
		return 0
	}
	getHolder().T = t
	return len(t)
}

func SneakyMapEscapeWithLen(t Token, cond bool) int {
	if cond {
		return 0
	}
	getMap()["k"] = t
	return len(t)
}

func ValidateThenClear(s MySlice) (MySlice, error) {
	err := s.Validate()
	clear(s)
	return s, err
}
`

	pass, _ := buildTypedPassFromSource(t, src)
	ssaRes := buildSSAForPass(pass)
	if ssaRes == nil || ssaRes.Pkg == nil {
		t.Fatal("buildSSAForPass() returned nil")
	}
	mayReturn := computeProtocolMayReturn(pass, noReturnCallResolver{ssa: ssaRes})

	buildFor := func(name string) ProtocolSummaryFact {
		obj := pass.Pkg.Scope().Lookup(name).(*types.Func)
		res := resolveSSAFunction(ssaRes, obj)
		return buildCompleteProtocolSummaryFact(pass, ssaRes, obj, res.Function, mayReturn)
	}

	t.Run("store to call-returned holder escapes instead of Preserve", func(t *testing.T) {
		t.Parallel()
		for _, name := range []string{"SneakyEscapeWithLen", "SneakyMapEscapeWithLen"} {
			fact := buildFor(name)
			if fact.Complete && !slices.ContainsFunc(fact.Effects, func(e ProtocolSummaryEffectFact) bool {
				return e.Kind == protocolSummaryEffectEscape
			}) {
				t.Fatalf("%s missing Escape effect: %+v", name, fact.Effects)
			}
			if fact.Complete && slices.ContainsFunc(fact.Effects, func(e ProtocolSummaryEffectFact) bool {
				return e.Kind == protocolSummaryEffectPreserve
			}) {
				t.Fatalf("%s unsoundly exported Preserve: %+v", name, fact.Effects)
			}
		}
	})

	t.Run("clear builtin invalidates conditional validation on slice", func(t *testing.T) {
		t.Parallel()
		fact := buildFor("ValidateThenClear")
		if slices.ContainsFunc(fact.Effects, func(e ProtocolSummaryEffectFact) bool {
			return e.Kind == protocolSummaryEffectValidate && e.TargetKind == protocolSummaryTargetResult
		}) {
			t.Fatalf("ValidateThenClear unsoundly exported result validation: %+v", fact.Effects)
		}
	})
}

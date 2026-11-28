// SPDX-License-Identifier: MPL-2.0

package goplint

import (
	"slices"
	"sync"
	"testing"

	"golang.org/x/tools/go/ssa"
)

func TestProtocolAliasSnapshotJoinAndStoreKill(t *testing.T) {
	t.Parallel()

	const (
		alias  protocolIdentity = 1
		left   protocolIdentity = 2
		right  protocolIdentity = 3
		shared protocolIdentity = 4
	)
	leftPath := newProtocolAliasSnapshot()
	leftPath.bind(alias, left)
	leftPath.bind(shared, left)
	rightPath := newProtocolAliasSnapshot()
	rightPath.bind(alias, right)
	rightPath.bind(shared, left)

	joined := leftPath.join(rightPath)
	if _, resolution := joined.resolve(alias); resolution != protocolAliasAmbiguous {
		t.Fatalf("conflicting alias join resolution = %d, want ambiguous", resolution)
	}
	if object, resolution := joined.resolve(shared); resolution != protocolAliasMust || object != left {
		t.Fatalf("shared alias join = (%d, %d), want (%d, must)", object, resolution, left)
	}

	leftPath.killObject(left)
	for _, identity := range []protocolIdentity{alias, shared} {
		if _, resolution := leftPath.resolve(identity); resolution != protocolAliasAmbiguous {
			t.Fatalf("store kill identity %d resolution = %d, want ambiguous", identity, resolution)
		}
	}
}

func TestProtocolAliasAnalysisPhiAndStoreSemantics(t *testing.T) {
	t.Parallel()

	const source = `package probe

type Item struct{ value int }

func Same(left *Item, choose bool) *Item {
	var selected *Item
	if choose {
		selected = left
	} else {
		selected = left
	}
	return selected
}

func Different(left, right *Item, choose bool) *Item {
	var selected *Item
	if choose {
		selected = left
	} else {
		selected = right
	}
	return selected
}

func Store(slot **Item, value *Item) {
	*slot = value
	*slot = value
}
`
	pass, _ := buildTypedPassFromSource(t, source)
	ssaRes := buildSSAForPass(pass)
	if ssaRes == nil || ssaRes.Pkg == nil {
		t.Fatal("buildSSAForPass() returned no package")
	}

	tests := []struct {
		name           string
		wantResolution protocolAliasResolution
	}{
		{name: "Same", wantResolution: protocolAliasMust},
		{name: "Different", wantResolution: protocolAliasAmbiguous},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			fn := findMemberFunc(ssaRes.Pkg, tt.name)
			if fn == nil {
				t.Fatalf("SSA function %s is missing", tt.name)
			}
			phi := findFirstProtocolPhi(t, fn)
			ret := findFirstProtocolReturn(t, fn)
			interner := newProtocolIdentityInterner()
			analysis := analyzeProtocolAliases(fn, interner)
			_, resolution := analysis.resolveBefore(ret, phi)
			if resolution != tt.wantResolution {
				t.Fatalf("phi resolution = %d, want %d", resolution, tt.wantResolution)
			}
			if tt.wantResolution == protocolAliasAmbiguous {
				if got := analysis.uncertaintyBefore(ret, phi); got != protocolUncertaintyAmbiguousIdentity {
					t.Fatalf("phi uncertainty = %d, want ambiguous-identity", got)
				}
			}
		})
	}

	storeFn := findMemberFunc(ssaRes.Pkg, "Store")
	if storeFn == nil {
		t.Fatal("SSA function Store is missing")
	}
	stores := findProtocolStores(storeFn)
	if len(stores) < 2 {
		t.Fatalf("stores = %d, want at least two", len(stores))
	}
	interner := newProtocolIdentityInterner()
	analysis := analyzeProtocolAliases(storeFn, interner)
	snapshot := analysis.before[stores[1]]
	addressObject, addressResolution := snapshot.resolve(interner.internValue(stores[1].Addr))
	if addressResolution != protocolAliasMust {
		t.Fatalf("address resolution after prior store = %d, want must", addressResolution)
	}
	valueObject, valueResolution := snapshot.resolve(interner.internValue(stores[0].Val))
	storeState := "updated-with-stored-identity"
	if valueResolution != protocolAliasMust || snapshot.memoryMust[addressObject] != valueObject {
		storeState = "missing-stored-identity"
	}
	requireMutationGuardObservation(
		t,
		"alias-memory/store-transfer",
		mutationGuardState("pointed-memory-cell", "updated-with-stored-identity"),
		mutationGuardState("pointed-memory-cell", storeState),
	)
	if valueResolution != protocolAliasMust || snapshot.memoryMust[addressObject] != valueObject {
		t.Fatalf("stored object = %d, want %d with must resolution", snapshot.memoryMust[addressObject], valueObject)
	}
}

func TestProtocolAliasAnalysisEscapeAndClosureSemantics(t *testing.T) {
	t.Parallel()

	const source = `package probe

type Item struct{ value int }

var global *Item
var closureSink func()

func Send(value, unrelated *Item, sink chan *Item) *Item {
	sink <- value
	_ = unrelated
	return value
}

func SendValue(value Item, sink chan Item) Item {
	sink <- value
	return value
}

func Publish(value *Item) *Item {
	global = value
	return value
}

func MapUpdate(value *Item, items map[string]*Item) *Item {
	items["value"] = value
	return value
}

func EscapingClosure(value, unrelated *Item) *Item {
	closureSink = func() { _ = value }
	_ = unrelated
	return value
}

func ImmediateClosure(value *Item) *Item {
	func() { _ = value }()
	return value
}

func DeferredClosure(value *Item) *Item {
	defer func() { _ = value }()
	return value
}

func ConcurrentClosure(value *Item) *Item {
	go func() { _ = value }()
	return value
}
`
	pass, _ := buildTypedPassFromSource(t, source)
	ssaRes := buildSSAForPass(pass)
	if ssaRes == nil || ssaRes.Pkg == nil {
		t.Fatal("buildSSAForPass() returned no package")
	}

	tests := []struct {
		name           string
		wantResolution protocolAliasResolution
		checkUnrelated bool
	}{
		{name: "Send", wantResolution: protocolAliasAmbiguous, checkUnrelated: true},
		{name: "SendValue", wantResolution: protocolAliasMust},
		{name: "Publish", wantResolution: protocolAliasAmbiguous},
		{name: "MapUpdate", wantResolution: protocolAliasAmbiguous},
		{name: "EscapingClosure", wantResolution: protocolAliasAmbiguous, checkUnrelated: true},
		{name: "ImmediateClosure", wantResolution: protocolAliasMust},
		{name: "DeferredClosure", wantResolution: protocolAliasMust},
		{name: "ConcurrentClosure", wantResolution: protocolAliasAmbiguous},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			fn := findMemberFunc(ssaRes.Pkg, tt.name)
			if fn == nil || len(fn.Params) == 0 {
				t.Fatalf("SSA function %s or its parameter is missing", tt.name)
			}
			ret := findFirstProtocolReturn(t, fn)
			if len(ret.Results) == 0 {
				t.Fatalf("SSA function %s has no return result", tt.name)
			}
			interner := newProtocolIdentityInterner()
			analysis := analyzeProtocolAliases(fn, interner)
			if _, resolution := analysis.resolveBefore(ret, ret.Results[0]); resolution != tt.wantResolution {
				t.Fatalf("escaped parameter resolution = %d, want %d", resolution, tt.wantResolution)
			}
			if tt.checkUnrelated {
				if _, resolution := analysis.resolveBefore(ret, fn.Params[1]); resolution != protocolAliasMust {
					t.Fatalf("unrelated parameter resolution = %d, want must", resolution)
				}
			}
		})
	}
}

func findFirstProtocolPhi(t *testing.T, fn *ssa.Function) *ssa.Phi {
	t.Helper()
	for _, block := range fn.Blocks {
		for _, instruction := range block.Instrs {
			if phi, ok := instruction.(*ssa.Phi); ok {
				return phi
			}
		}
	}
	t.Fatalf("SSA function %s has no phi", fn.Name())
	return nil
}

func findFirstProtocolReturn(t *testing.T, fn *ssa.Function) *ssa.Return {
	t.Helper()
	for _, block := range fn.Blocks {
		for _, instruction := range block.Instrs {
			if ret, ok := instruction.(*ssa.Return); ok {
				return ret
			}
		}
	}
	t.Fatalf("SSA function %s has no return", fn.Name())
	return nil
}

func findProtocolStores(fn *ssa.Function) []*ssa.Store {
	stores := make([]*ssa.Store, 0)
	for _, block := range fn.Blocks {
		for _, instruction := range block.Instrs {
			if store, ok := instruction.(*ssa.Store); ok {
				stores = append(stores, store)
			}
		}
	}
	return stores
}

func TestProtocolAliasNestedStructPropagationAndConcurrentCache(t *testing.T) {
	t.Parallel()

	const source = `package probe

type Item string

type Inner struct {
	Value Item
}

type Outer struct {
	In Inner
}

func use(_ Item) {}

func NestedCopy(raw Item) {
	var src Outer
	src.In.Value = raw
	copied := src
	use(copied.In.Value)
}

func NestedPtrFieldLoad(o *Outer, raw Item) Item {
	o.In.Value = raw
	v := *o
	return v.In.Value
}
`

	pass, _ := buildTypedPassFromSource(t, source)
	ssaRes := buildSSAForPass(pass)
	if ssaRes == nil || ssaRes.Pkg == nil {
		t.Fatal("buildSSAForPass() returned nil SSA package")
	}

	t.Run("nested struct value copy preserves inner field alias", func(t *testing.T) {
		t.Parallel()
		fn := findMemberFunc(ssaRes.Pkg, "NestedCopy")
		if fn == nil || len(fn.Params) == 0 {
			t.Fatal("missing NestedCopy function")
		}
		analysis := cachedProtocolAliases(ssaRes, fn)
		rawID, ok := analysis.interner.lookupValue(fn.Params[0])
		if !ok || rawID == 0 {
			t.Fatal("missing param identity")
		}
		var call *ssa.Call
		for _, block := range fn.Blocks {
			for _, instr := range block.Instrs {
				if c, isCall := instr.(*ssa.Call); isCall {
					call = c
				}
			}
		}
		if call == nil || len(call.Call.Args) == 0 {
			t.Fatal("missing call to use()")
		}
		id, res := analysis.resolveBefore(call, call.Call.Args[0])
		if res != protocolAliasMust || id != rawID {
			t.Fatalf("NestedCopy arg resolution = (%d, %d), want (%d, must)", id, res, rawID)
		}
	})

	t.Run("nested chained Field load through deref resolves inner field", func(t *testing.T) {
		t.Parallel()
		fn := findMemberFunc(ssaRes.Pkg, "NestedPtrFieldLoad")
		if fn == nil || len(fn.Params) < 2 {
			t.Fatal("missing NestedPtrFieldLoad function")
		}
		analysis := cachedProtocolAliases(ssaRes, fn)
		rawID, ok := analysis.interner.lookupValue(fn.Params[1])
		if !ok || rawID == 0 {
			t.Fatal("missing raw param identity")
		}
		ret := findFirstProtocolReturn(t, fn)
		if len(ret.Results) == 0 {
			t.Fatal("missing return in NestedPtrFieldLoad")
		}
		id, res := analysis.resolveBefore(ret, ret.Results[0])
		if res != protocolAliasMust || id != rawID {
			t.Fatalf("NestedPtrFieldLoad return resolution = (%d, %d), want (%d, must)", id, res, rawID)
		}
	})

	t.Run("cached alias analysis is safe for concurrent read-only queries", func(t *testing.T) {
		t.Parallel()
		fn := findMemberFunc(ssaRes.Pkg, "NestedPtrFieldLoad")
		ret := findFirstProtocolReturn(t, fn)
		var wg sync.WaitGroup
		for range 8 {
			wg.Go(func() {
				a := cachedProtocolAliases(ssaRes, fn)
				_, _ = a.resolveBefore(ret, ret.Results[0])
				_, _ = a.resolvePointeeBefore(ret, fn.Params[0])
				_ = a.mayAliasBefore(ret, ret.Results[0], 1)
				_ = a.pointeeMayAliasBefore(ret, fn.Params[0], 1)
			})
		}
		wg.Wait()
	})
}

func TestProtocolAliasAdversarialStructPropagationAndColdRace(t *testing.T) {
	t.Parallel()

	const source = `package probe

type Item string

func (i Item) Validate() error { return nil }

type Inner struct {
	Value Item
}

type Outer struct {
	In Inner
}

type EmbeddedOuter struct {
	Inner
}

type PtrHolder struct {
	Ptr *Inner
}

type D1 struct{ D2 D2 }
type D2 struct{ D3 D3 }
type D3 struct{ D4 D4 }
type D4 struct{ D5 D5 }
type D5 struct{ D6 D6 }
type D6 struct{ D7 D7 }
type D7 struct{ V Item }

func use(_ Item) {}
func mutateOuter(_ *Outer) {}

func TemporalSnapshotBeforeWrite(o *Outer, raw Item) Item {
	v := *o
	o.In.Value = raw
	return v.In.Value
}

func OverwriteWithEmptyClearsCell(raw Item) Item {
	var dst, empty Outer
	dst.In.Value = raw
	dst = empty
	return dst.In.Value
}

func OverwriteWithParamClearsCell(param Outer, raw Item) Item {
	var dst Outer
	dst.In.Value = raw
	dst = param
	return dst.In.Value
}

func OverwriteWithAmbiguousDropsOld(left, right Item, choose bool) Item {
	var dst, src1, src2 Outer
	dst.In.Value = left
	src1.In.Value = right
	src2.In.Value = right
	src := src1
	if choose {
		src = src2
	}
	dst = src
	return dst.In.Value
}

func IndirectPtrInvalidatesNested(raw Item) Item {
	var o Outer
	o.In.Value = raw
	mutateOuter(&o)
	return o.In.Value
}

func MixedTrackedAndUnknownBase(unknown *Outer, raw Item, flag bool) *Outer {
	var local Outer
	local.In.Value = raw
	selected := unknown
	if flag {
		selected = &local
	}
	use(selected.In.Value)
	return selected
}

func DepthSevenFieldTruncation(o *D1) Item {
	v := *o
	return v.D2.D3.D4.D5.D6.D7.V
}

func EmbeddedAndPtrCopy(raw Item, p *Inner) Item {
	var emb EmbeddedOuter
	emb.Value = raw
	embCopy := emb
	var ph PtrHolder
	ph.Ptr = p
	_ = ph
	return embCopy.Value
}

func BranchingSummaryTarget(n Item, flag bool) error {
	if flag {
		return nil
	}
	return n.Validate()
}
`

	pass, _ := buildTypedPassFromSource(t, source)
	ssaRes := buildSSAForPass(pass)
	if ssaRes == nil || ssaRes.Pkg == nil {
		t.Fatal("buildSSAForPass() returned nil SSA package")
	}

	assertReturnNotMust := func(t *testing.T, fnName string, paramIdx int) {
		t.Helper()
		fn := findMemberFunc(ssaRes.Pkg, fnName)
		if fn == nil || len(fn.Params) <= paramIdx {
			t.Fatalf("missing %s", fnName)
		}
		analysis := cachedProtocolAliases(ssaRes, fn)
		rawID, ok := analysis.interner.lookupValue(fn.Params[paramIdx])
		if !ok || rawID == 0 {
			t.Fatalf("missing param %d identity in %s", paramIdx, fnName)
		}
		ret := findFirstProtocolReturn(t, fn)
		id, res := analysis.resolveBefore(ret, ret.Results[0])
		if res == protocolAliasMust && id == rawID {
			t.Fatalf("%s unsoundly resolved return to param (%d, must)", fnName, id)
		}
	}

	t.Run("temporal snapshot before write", func(t *testing.T) {
		t.Parallel()
		assertReturnNotMust(t, "TemporalSnapshotBeforeWrite", 1)
	})

	t.Run("overwrite with empty struct clears cell", func(t *testing.T) {
		t.Parallel()
		assertReturnNotMust(t, "OverwriteWithEmptyClearsCell", 0)
	})

	t.Run("overwrite with param struct clears cell", func(t *testing.T) {
		t.Parallel()
		assertReturnNotMust(t, "OverwriteWithParamClearsCell", 1)
	})

	t.Run("indirect pointer arg invalidates nested field", func(t *testing.T) {
		t.Parallel()
		assertReturnNotMust(t, "IndirectPtrInvalidatesNested", 0)
	})

	t.Run("strong overwrite with ambiguous source does not retain old left object", func(t *testing.T) {
		t.Parallel()
		fn := findMemberFunc(ssaRes.Pkg, "OverwriteWithAmbiguousDropsOld")
		analysis := cachedProtocolAliases(ssaRes, fn)
		leftID, _ := analysis.interner.lookupValue(fn.Params[0])
		rightID, _ := analysis.interner.lookupValue(fn.Params[1])
		ret := findFirstProtocolReturn(t, fn)
		if analysis.mayAliasBefore(ret, ret.Results[0], leftID) {
			t.Fatalf("OverwriteWithAmbiguousDropsOld retained overwritten leftID=%d", leftID)
		}
		snapshot := analysis.before[ret]
		retID, _ := analysis.interner.lookupValue(ret.Results[0])
		if possible := snapshot.possibleObjects(retID); len(possible) > 0 && !slices.Contains(possible, rightID) {
			t.Fatalf("expected rightID=%d in possibleObjects=%v", rightID, possible)
		}
	})

	t.Run("mixed tracked and unknown base stays unbounded", func(t *testing.T) {
		t.Parallel()
		fn := findMemberFunc(ssaRes.Pkg, "MixedTrackedAndUnknownBase")
		analysis := cachedProtocolAliases(ssaRes, fn)
		rawID, _ := analysis.interner.lookupValue(fn.Params[1])
		var call *ssa.Call
		for _, block := range fn.Blocks {
			for _, instr := range block.Instrs {
				if c, isCall := instr.(*ssa.Call); isCall {
					call = c
				}
			}
		}
		if call == nil || len(call.Call.Args) == 0 {
			t.Fatal("missing call to use")
		}
		_, res := analysis.resolveBefore(call, call.Call.Args[0])
		if res == protocolAliasMust {
			t.Fatal("mixed tracked+unknown base falsely resolved to must")
		}
		snapshot := analysis.before[call]
		argID, _ := analysis.interner.lookupValue(call.Call.Args[0])
		if possible := snapshot.possibleObjects(argID); len(possible) > 0 && rawID != 0 {
			t.Fatalf("mixed tracked+unknown base fabricated bounded possibleObjects=%v", possible)
		}
	})

	t.Run("depth truncation marks ambiguous instead of self must-alias", func(t *testing.T) {
		t.Parallel()
		fn := findMemberFunc(ssaRes.Pkg, "DepthSevenFieldTruncation")
		analysis := cachedProtocolAliases(ssaRes, fn)
		ret := findFirstProtocolReturn(t, fn)
		_, res := analysis.resolveBefore(ret, ret.Results[0])
		if res != protocolAliasAmbiguous {
			t.Fatalf("depth-truncated Field resolution = %d, want ambiguous", res)
		}
	})

	t.Run("embedded struct copy preserves field alias", func(t *testing.T) {
		t.Parallel()
		fn := findMemberFunc(ssaRes.Pkg, "EmbeddedAndPtrCopy")
		analysis := cachedProtocolAliases(ssaRes, fn)
		rawID, ok := analysis.interner.lookupValue(fn.Params[0])
		if !ok || rawID == 0 {
			t.Fatal("missing raw identity")
		}
		ret := findFirstProtocolReturn(t, fn)
		id, res := analysis.resolveBefore(ret, ret.Results[0])
		if res != protocolAliasMust || id != rawID {
			t.Fatalf("EmbeddedAndPtrCopy resolution = (%d, %d), want (%d, must)", id, res, rawID)
		}
	})

	t.Run("cold cache concurrent stress with summary and constructor consumers", func(t *testing.T) {
		t.Parallel()
		coldPass, _ := buildTypedPassFromSource(t, source)
		coldSSA := buildSSAForPass(coldPass)
		fnSSA := findMemberFunc(coldSSA.Pkg, "BranchingSummaryTarget")
		decl := findProbeFuncDecl(t, coldPass, "BranchingSummaryTarget")
		var wg sync.WaitGroup
		for range 8 {
			wg.Go(func() {
				a := cachedProtocolAliases(coldSSA, fnSSA)
				_ = a.interner.internResult(fnSSA, 0)
				_ = newSSAFlowAliasMatcherForIdentity(coldPass, fnSSA, a, a.interner.internValue(fnSSA.Params[0]), false, fnSSA.Params[0])
				_, _ = buildBranchingSSAProtocolSummaryForSlot(coldPass, coldSSA, fnSSA, calleeTargetSlot{kind: calleeTargetSlotArg, argIndex: 0})
				_, _ = buildConstructorSSAIdentityModel(coldPass, coldSSA, decl, 0)
			})
		}
		wg.Wait()
	})
}

func TestJointAuditAliasLatticeUnboundedJoinAndDeepOverwrite(t *testing.T) {
	t.Parallel()

	t.Run("join and markMemoryAmbiguous preserve unbounded ambiguity", func(t *testing.T) {
		t.Parallel()
		const (
			idReg  protocolIdentity = 10
			idPtr  protocolIdentity = 12
			idCell protocolIdentity = 11
			objA   protocolIdentity = 100
			objB   protocolIdentity = 101
		)
		left := newProtocolAliasSnapshot()
		left.markAmbiguous(idReg)
		left.bind(idPtr, idCell)
		left.markMemoryAmbiguous(idCell)

		right := newProtocolAliasSnapshot()
		right.bind(idReg, objA)
		right.bind(idPtr, idCell)
		right.memoryMust[idCell] = objA

		joined := left.join(right)
		if possible := joined.possibleObjects(idReg); len(possible) != 0 {
			t.Fatalf("join narrowed unbounded register ambiguity to %v", possible)
		}
		memObjs, bounded, ambig := joined.memoryState(idPtr)
		if !ambig || bounded || len(memObjs) != 0 {
			t.Fatalf("join narrowed unbounded memory ambiguity: objects=%v bounded=%t ambig=%t", memObjs, bounded, ambig)
		}

		// Calling markMemoryAmbiguous with specific objects on an already-unbounded cell stays unbounded.
		left.markMemoryAmbiguous(idCell, objB)
		if len(left.memoryPossible[idCell]) != 0 {
			t.Fatalf("markMemoryAmbiguous narrowed unbounded cell to %v", left.memoryPossible[idCell])
		}
	})

	t.Run("whole-struct overwrite clears depth 7 nested struct cell", func(t *testing.T) {
		t.Parallel()
		const source = `package probe

type Item string
type D1 struct{ D2 D2 }
type D2 struct{ D3 D3 }
type D3 struct{ D4 D4 }
type D4 struct{ D5 D5 }
type D5 struct{ D6 D6 }
type D6 struct{ D7 D7 }
type D7 struct{ V Item }

func OverwriteDepthSeven(raw Item) Item {
	var dst, empty D1
	dst.D2.D3.D4.D5.D6.D7.V = raw
	dst = empty
	return dst.D2.D3.D4.D5.D6.D7.V
}
`
		pass, _ := buildTypedPassFromSource(t, source)
		ssaRes := buildSSAForPass(pass)
		fn := findMemberFunc(ssaRes.Pkg, "OverwriteDepthSeven")
		a := cachedProtocolAliases(ssaRes, fn)
		rawID, _ := a.interner.lookupValue(fn.Params[0])
		ret := findFirstProtocolReturn(t, fn)
		id, res := a.resolveBefore(ret, ret.Results[0])
		if res == protocolAliasMust && id == rawID {
			t.Fatalf("OverwriteDepthSeven kept stale depth-7 cell after overwrite")
		}
	})
}

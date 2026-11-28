// SPDX-License-Identifier: MPL-2.0

package goplint

import (
	"go/token"
	"go/types"
	"maps"
	"slices"

	"golang.org/x/tools/go/ssa"
)

const (
	maxNestedStructFieldDepth = 6
	maxNestedStructCopyDepth  = 32
)

type protocolStructFieldStep struct {
	index int
	name  string
}

func unwrapNestedStructFieldChain(fieldVal *ssa.Field) (root ssa.Value, chain []protocolStructFieldStep, truncated bool) {
	var reversed []protocolStructFieldStep
	var cur ssa.Value = fieldVal
	for range maxNestedStructFieldDepth + 1 {
		f, ok := cur.(*ssa.Field)
		if !ok {
			break
		}
		if len(reversed) >= maxNestedStructFieldDepth {
			return nil, nil, true
		}
		reversed = append(reversed, protocolStructFieldStep{
			index: f.Field,
			name:  protocolStaticFieldName(f.X.Type(), f.Field),
		})
		cur = f.X
	}
	slices.Reverse(reversed)
	return cur, reversed, false
}

func (s *protocolAliasSnapshot) snapshotStructFieldCellsOnLoad(
	identity protocolIdentity,
	load *ssa.UnOp,
	interner *protocolIdentityInterner,
) {
	if load == nil || load.Op != token.MUL || load.X == nil || load.Type() == nil || interner == nil {
		return
	}
	structType, ok := types.Unalias(load.Type()).Underlying().(*types.Struct)
	if !ok {
		return
	}
	srcAddr := interner.internValue(load.X)
	srcBases := s.possibleObjects(srcAddr)
	if len(srcBases) == 0 {
		return
	}
	_, srcRes := s.resolve(srcAddr)
	s.copyStructFieldCellsRecursive([]protocolIdentity{identity}, srcBases, protocolAliasMust, srcRes, structType, 0, interner)
}

func (s *protocolAliasSnapshot) loadNestedStructField(
	identity protocolIdentity,
	rootIdentity protocolIdentity,
	chain []protocolStructFieldStep,
	interner *protocolIdentityInterner,
) {
	if interner == nil || len(chain) == 0 || rootIdentity == 0 {
		s.markAmbiguous(identity)
		return
	}
	cur := rootIdentity
	for _, step := range chain[:len(chain)-1] {
		cur = interner.internFieldAddress(cur, step.index, step.name, 0)
	}
	last := chain[len(chain)-1]
	s.loadStructFieldFromBases(identity, protocolAliasMust, []protocolIdentity{cur}, last.index, last.name, interner)
}

func (s *protocolAliasSnapshot) loadStructFieldFromBases(
	identity protocolIdentity,
	baseRes protocolAliasResolution,
	bases []protocolIdentity,
	fieldIndex int,
	fieldName string,
	interner *protocolIdentityInterner,
) {
	if len(bases) == 0 {
		s.markAmbiguous(identity)
		return
	}
	if baseRes == protocolAliasMust && len(bases) == 1 {
		cell := interner.internFieldAddress(bases[0], fieldIndex, fieldName, 0)
		if _, ambig := s.memoryAmbiguous[cell]; !ambig {
			if obj, ok := s.memoryMust[cell]; ok {
				s.bind(identity, obj)
				return
			}
			s.markAmbiguous(identity)
			return
		}
		possible := make([]protocolIdentity, 0, len(s.memoryPossible[cell]))
		for obj := range s.memoryPossible[cell] {
			possible = append(possible, obj)
		}
		slices.Sort(possible)
		s.markAmbiguous(identity, possible...)
		return
	}
	possible := make([]protocolIdentity, 0, len(bases))
	hasUnknown := false
	for _, base := range bases {
		cell := interner.internFieldAddress(base, fieldIndex, fieldName, 0)
		if obj, ok := s.memoryMust[cell]; ok {
			possible = append(possible, obj)
			continue
		}
		if _, ambig := s.memoryAmbiguous[cell]; ambig {
			cellPossible := s.memoryPossible[cell]
			if len(cellPossible) == 0 {
				hasUnknown = true
				break
			}
			for obj := range cellPossible {
				possible = append(possible, obj)
			}
			continue
		}
		hasUnknown = true
		break
	}
	if hasUnknown {
		s.markAmbiguous(identity)
		return
	}
	s.markAmbiguous(identity, possible...)
}

func (s *protocolAliasSnapshot) copyStructFieldCellsOnStore(store *ssa.Store, interner *protocolIdentityInterner) {
	if store == nil || store.Addr == nil || store.Val == nil || store.Val.Type() == nil || interner == nil {
		return
	}
	structType, ok := types.Unalias(store.Val.Type()).Underlying().(*types.Struct)
	if !ok {
		return
	}
	dstAddr := interner.internValue(store.Addr)
	dstBases := s.possibleObjects(dstAddr)
	if len(dstBases) == 0 {
		return
	}
	_, dstRes := s.resolve(dstAddr)
	switch val := store.Val.(type) {
	case *ssa.UnOp:
		if val.Op == token.MUL && val.X != nil {
			srcBases := []protocolIdentity{interner.internValue(val)}
			s.copyStructFieldCellsRecursive(dstBases, srcBases, dstRes, protocolAliasMust, structType, 0, interner)
			return
		}
	case *ssa.Field:
		if root, _, truncated := unwrapNestedStructFieldChain(val); !truncated {
			if load, isLoad := root.(*ssa.UnOp); isLoad && load.Op == token.MUL {
				srcBases := []protocolIdentity{interner.internValue(val)}
				s.copyStructFieldCellsRecursive(dstBases, srcBases, dstRes, protocolAliasMust, structType, 0, interner)
				return
			}
		}
	case *ssa.Phi:
		if len(val.Edges) > 0 {
			srcBases := make([]protocolIdentity, 0, len(val.Edges))
			for _, edge := range val.Edges {
				srcBases = append(srcBases, interner.internValue(edge))
			}
			s.copyStructFieldCellsRecursive(dstBases, srcBases, dstRes, protocolAliasAmbiguous, structType, 0, interner)
			return
		}
	}
	s.invalidateStructFieldCellsRecursive(dstBases, dstRes, structType, 0, interner)
}

func (s *protocolAliasSnapshot) invalidateStructFieldCellsRecursive(
	dstBases []protocolIdentity,
	dstRes protocolAliasResolution,
	structType *types.Struct,
	depth int,
	interner *protocolIdentityInterner,
) {
	if structType == nil || depth >= maxNestedStructCopyDepth || len(dstBases) == 0 {
		return
	}
	strongDst := dstRes == protocolAliasMust && len(dstBases) == 1
	for fieldIdx := range structType.NumFields() {
		field := structType.Field(fieldIdx)
		fieldName := field.Name()
		dstCells := make([]protocolIdentity, 0, len(dstBases))
		for _, dstBase := range dstBases {
			dstCell := interner.internFieldAddress(dstBase, fieldIdx, fieldName, 0)
			dstCells = append(dstCells, dstCell)
			if strongDst {
				s.overwriteMemoryAmbiguous(dstCell)
			} else {
				s.markMemoryAmbiguous(dstCell)
			}
		}
		if nestedStruct, isStruct := types.Unalias(field.Type()).Underlying().(*types.Struct); isStruct {
			s.invalidateStructFieldCellsRecursive(dstCells, dstRes, nestedStruct, depth+1, interner)
		}
	}
}

func (s *protocolAliasSnapshot) copyStructFieldCellsRecursive(
	dstBases []protocolIdentity,
	srcBases []protocolIdentity,
	dstRes protocolAliasResolution,
	srcRes protocolAliasResolution,
	structType *types.Struct,
	depth int,
	interner *protocolIdentityInterner,
) {
	if structType == nil || depth >= maxNestedStructCopyDepth || len(dstBases) == 0 || len(srcBases) == 0 {
		return
	}
	strongDst := dstRes == protocolAliasMust && len(dstBases) == 1
	allMust := strongDst && srcRes == protocolAliasMust && len(srcBases) == 1
	for fieldIdx := range structType.NumFields() {
		field := structType.Field(fieldIdx)
		fieldName := field.Name()
		srcCells := make([]protocolIdentity, 0, len(srcBases))
		dstCells := make([]protocolIdentity, 0, len(dstBases))
		for _, srcBase := range srcBases {
			srcCells = append(srcCells, interner.internFieldAddress(srcBase, fieldIdx, fieldName, 0))
		}
		for _, dstBase := range dstBases {
			dstCells = append(dstCells, interner.internFieldAddress(dstBase, fieldIdx, fieldName, 0))
		}

		var values []protocolIdentity
		fieldMust := allMust
		var mustObj protocolIdentity
		hasAny := false
		hasUnknown := false
		for _, srcCell := range srcCells {
			if obj, ok := s.memoryMust[srcCell]; ok {
				hasAny = true
				values = append(values, obj)
				mustObj = obj
				continue
			}
			fieldMust = false
			if _, ambig := s.memoryAmbiguous[srcCell]; ambig {
				cellPossible := s.memoryPossible[srcCell]
				if len(cellPossible) == 0 {
					hasUnknown = true
					break
				}
				for obj := range cellPossible {
					hasAny = true
					values = append(values, obj)
				}
				continue
			}
			hasUnknown = true
			break
		}
		for _, dstCell := range dstCells {
			switch {
			case !hasUnknown && fieldMust && mustObj != 0:
				s.memoryMust[dstCell] = mustObj
				delete(s.memoryAmbiguous, dstCell)
				delete(s.memoryPossible, dstCell)
			case !hasUnknown && hasAny && strongDst:
				s.overwriteMemoryAmbiguous(dstCell, values...)
			case !hasUnknown && hasAny:
				s.markMemoryAmbiguous(dstCell, values...)
			case strongDst:
				s.overwriteMemoryAmbiguous(dstCell)
			default:
				s.markMemoryAmbiguous(dstCell)
			}
		}
		if nestedStruct, isStruct := types.Unalias(field.Type()).Underlying().(*types.Struct); isStruct {
			s.copyStructFieldCellsRecursive(dstCells, srcCells, dstRes, srcRes, nestedStruct, depth+1, interner)
		}
	}
}

func (s *protocolAliasSnapshot) invalidateStructCellsRecursive(
	cell protocolIdentity,
	structType *types.Struct,
	depth int,
	interner *protocolIdentityInterner,
) {
	if structType == nil || depth >= maxNestedStructCopyDepth || cell == 0 {
		return
	}
	for fieldIdx := range structType.NumFields() {
		field := structType.Field(fieldIdx)
		fieldCell := interner.internFieldAddress(cell, fieldIdx, field.Name(), 0)
		s.markMemoryAmbiguous(fieldCell)
		underlying := types.Unalias(field.Type()).Underlying()
		if nestedStruct, isStruct := underlying.(*types.Struct); isStruct {
			s.invalidateStructCellsRecursive(fieldCell, nestedStruct, depth+1, interner)
			continue
		}
		if ptr, isPtr := underlying.(*types.Pointer); isPtr {
			ptrStruct, elemIsStruct := types.Unalias(ptr.Elem()).Underlying().(*types.Struct)
			targets, _, _ := s.memoryState(fieldCell)
			for _, targetObj := range targets {
				s.markMemoryAmbiguous(targetObj)
				if elemIsStruct {
					s.invalidateStructCellsRecursive(targetObj, ptrStruct, depth+1, interner)
				}
			}
		}
	}
}

func (s protocolAliasSnapshot) resolveMemory(address protocolIdentity) (protocolIdentity, protocolAliasResolution) {
	addressObjects := s.possibleObjects(address)
	_, addressResolution := s.resolve(address)
	if addressResolution == protocolAliasUnknown || len(addressObjects) == 0 {
		return 0, protocolAliasUnknown
	}
	objects, bounded, ambiguous := s.memoryState(address)
	if addressResolution == protocolAliasMust && len(addressObjects) == 1 && !ambiguous && bounded && len(objects) == 1 {
		if object, ok := s.memoryMust[addressObjects[0]]; ok {
			return object, protocolAliasMust
		}
	}
	if ambiguous || len(objects) > 0 {
		return 0, protocolAliasAmbiguous
	}
	return 0, protocolAliasUnknown
}

func (s protocolAliasSnapshot) memoryState(address protocolIdentity) (objects []protocolIdentity, bounded bool, ambiguous bool) {
	objectsSet := make(map[protocolIdentity]struct{})
	sawUntracked := false
	unboundedAmbig := false
	for _, cell := range s.possibleObjects(address) {
		if object, ok := s.memoryMust[cell]; ok {
			objectsSet[object] = struct{}{}
			continue
		}
		if _, ambig := s.memoryAmbiguous[cell]; ambig {
			ambiguous = true
			cellPossible := s.memoryPossible[cell]
			if len(cellPossible) == 0 {
				unboundedAmbig = true
				continue
			}
			for object := range cellPossible {
				objectsSet[object] = struct{}{}
			}
			continue
		}
		sawUntracked = true
	}
	if unboundedAmbig || (sawUntracked && (len(objectsSet) > 0 || ambiguous)) {
		return nil, false, true
	}
	if sawUntracked {
		return nil, false, false
	}
	objects = make([]protocolIdentity, 0, len(objectsSet))
	for object := range objectsSet {
		objects = append(objects, object)
	}
	slices.Sort(objects)
	return objects, true, ambiguous
}

func (s *protocolAliasSnapshot) overwriteMemoryAmbiguous(cell protocolIdentity, objects ...protocolIdentity) {
	delete(s.memoryMust, cell)
	s.memoryAmbiguous[cell] = struct{}{}
	if len(objects) == 0 {
		delete(s.memoryPossible, cell)
		return
	}
	possible := make(map[protocolIdentity]struct{}, len(objects))
	for _, object := range objects {
		if object != 0 {
			possible[object] = struct{}{}
		}
	}
	if len(possible) == 0 {
		delete(s.memoryPossible, cell)
		return
	}
	s.memoryPossible[cell] = possible
}

func (s *protocolAliasSnapshot) markMemoryAmbiguous(cell protocolIdentity, objects ...protocolIdentity) {
	_, alreadyAmbig := s.memoryAmbiguous[cell]
	alreadyUnbounded := alreadyAmbig && len(s.memoryPossible[cell]) == 0
	if object, ok := s.memoryMust[cell]; ok {
		objects = append(objects, object)
	}
	delete(s.memoryMust, cell)
	s.memoryAmbiguous[cell] = struct{}{}
	if alreadyUnbounded || len(objects) == 0 {
		delete(s.memoryPossible, cell)
		return
	}
	possible := s.memoryPossible[cell]
	if possible == nil {
		possible = make(map[protocolIdentity]struct{}, len(objects))
		s.memoryPossible[cell] = possible
	}
	for _, object := range objects {
		if object != 0 {
			possible[object] = struct{}{}
		}
	}
}

func (s *protocolAliasSnapshot) escape(identity protocolIdentity) {
	for _, cell := range s.possibleObjects(identity) {
		objects := make([]protocolIdentity, 0, 1+len(s.memoryPossible[cell]))
		if object, ok := s.memoryMust[cell]; ok {
			objects = append(objects, object)
		}
		for object := range s.memoryPossible[cell] {
			objects = append(objects, object)
		}
		s.markMemoryAmbiguous(cell, objects...)
	}
	s.killObject(identity)
}

func (s *protocolAliasSnapshot) killObject(identity protocolIdentity) {
	object, resolution := s.resolve(identity)
	if resolution == protocolAliasAmbiguous {
		s.markAmbiguous(identity, s.possibleObjects(identity)...)
		return
	}
	if resolution == protocolAliasUnknown {
		object = identity
	}
	for candidate, target := range s.must {
		if target == object {
			s.markAmbiguous(candidate, object)
		}
	}
	s.markAmbiguous(identity, object)
}

func (s protocolAliasSnapshot) resolve(identity protocolIdentity) (protocolIdentity, protocolAliasResolution) {
	if _, ambiguous := s.ambiguous[identity]; ambiguous {
		return 0, protocolAliasAmbiguous
	}
	object, ok := s.must[identity]
	if !ok {
		return 0, protocolAliasUnknown
	}
	return object, protocolAliasMust
}

func (s protocolAliasSnapshot) possibleObjects(identity protocolIdentity) []protocolIdentity {
	if object, ok := s.must[identity]; ok {
		return []protocolIdentity{object}
	}
	possible := s.possible[identity]
	objects := make([]protocolIdentity, 0, len(possible))
	for object := range possible {
		objects = append(objects, object)
	}
	slices.Sort(objects)
	return objects
}

func (s protocolAliasSnapshot) mayResolveTo(identity, object protocolIdentity) bool {
	if resolved, ok := s.must[identity]; ok {
		return resolved == object
	}
	if _, ambiguous := s.ambiguous[identity]; !ambiguous {
		return false
	}
	possible, bounded := s.possible[identity]
	if !bounded {
		return true
	}
	_, ok := possible[object]
	return ok
}

func (s protocolAliasSnapshot) join(other protocolAliasSnapshot) protocolAliasSnapshot {
	joined := joinProtocolAliasBindings(s, other)
	if len(s.memoryMust) == 0 && len(s.memoryAmbiguous) == 0 && len(other.memoryMust) == 0 && len(other.memoryAmbiguous) == 0 {
		return joined
	}
	memory := joinProtocolAliasBindings(
		protocolAliasSnapshot{must: s.memoryMust, ambiguous: s.memoryAmbiguous, possible: s.memoryPossible},
		protocolAliasSnapshot{must: other.memoryMust, ambiguous: other.memoryAmbiguous, possible: other.memoryPossible},
	)
	joined.memoryMust = memory.must
	joined.memoryAmbiguous = memory.ambiguous
	joined.memoryPossible = memory.possible
	return joined
}

func joinProtocolAliasBindings(s, other protocolAliasSnapshot) protocolAliasSnapshot {
	joined := newProtocolAliasSnapshot()
	identities := make(map[protocolIdentity]struct{}, len(s.must)+len(other.must))
	for identity := range s.must {
		identities[identity] = struct{}{}
	}
	for identity := range other.must {
		identities[identity] = struct{}{}
	}
	for identity := range s.ambiguous {
		identities[identity] = struct{}{}
	}
	for identity := range other.ambiguous {
		identities[identity] = struct{}{}
	}
	for identity := range identities {
		left, leftOK := s.must[identity]
		right, rightOK := other.must[identity]
		if leftOK && rightOK && left == right {
			joined.must[identity] = left
			continue
		}
		joined.ambiguous[identity] = struct{}{}
		possible := make(map[protocolIdentity]struct{}, 2)
		leftUnbounded := addProtocolAliasPossibilities(possible, s, identity)
		rightUnbounded := addProtocolAliasPossibilities(possible, other, identity)
		if !leftUnbounded && !rightUnbounded && len(possible) > 0 {
			joined.possible[identity] = possible
		}
	}
	return joined
}

func addProtocolAliasPossibilities(
	destination map[protocolIdentity]struct{},
	source protocolAliasSnapshot,
	identity protocolIdentity,
) (unbounded bool) {
	if object, ok := source.must[identity]; ok {
		destination[object] = struct{}{}
		return false
	}
	if _, ambig := source.ambiguous[identity]; ambig {
		possible := source.possible[identity]
		if len(possible) == 0 {
			return true
		}
		for object := range possible {
			destination[object] = struct{}{}
		}
		return false
	}
	return false
}

func (s protocolAliasSnapshot) clone() protocolAliasSnapshot {
	cloned := newProtocolAliasSnapshot()
	maps.Copy(cloned.must, s.must)
	maps.Copy(cloned.ambiguous, s.ambiguous)
	for identity, possible := range s.possible {
		cloned.possible[identity] = maps.Clone(possible)
	}
	maps.Copy(cloned.memoryMust, s.memoryMust)
	maps.Copy(cloned.memoryAmbiguous, s.memoryAmbiguous)
	for identity, possible := range s.memoryPossible {
		cloned.memoryPossible[identity] = maps.Clone(possible)
	}
	return cloned
}

func (s protocolAliasSnapshot) equal(other protocolAliasSnapshot) bool {
	if !maps.Equal(s.must, other.must) || !maps.Equal(s.ambiguous, other.ambiguous) || len(s.possible) != len(other.possible) ||
		!maps.Equal(s.memoryMust, other.memoryMust) || !maps.Equal(s.memoryAmbiguous, other.memoryAmbiguous) ||
		len(s.memoryPossible) != len(other.memoryPossible) {
		return false
	}
	for identity, possible := range s.possible {
		if !maps.Equal(possible, other.possible[identity]) {
			return false
		}
	}
	for identity, possible := range s.memoryPossible {
		if !maps.Equal(possible, other.memoryPossible[identity]) {
			return false
		}
	}
	return true
}

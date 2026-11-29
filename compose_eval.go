package gogenconf

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// ComposedValue holds the typed, schema-directed state of a configuration node
// after evaluating ordered layers, mutations, queries, and interface refinements.
type ComposedValue struct {
	Type          *TypeModel
	ConcreteType  string
	ConcreteModel *TypeModel
	Scalar        Expr
	Fields        map[string]*ComposedValue
	FieldOrder    []string
	Entries       map[string]*ComposedValue
	EntryOrder    []string
	Elements      []*ComposedValue
	Present       bool
	Span          Span
	Layer         string
}

// Clone returns an independent deep copy of v for atomic staging and rollback.
func (v *ComposedValue) Clone() *ComposedValue {
	if v == nil {
		return nil
	}
	out := &ComposedValue{
		Type:          v.Type,
		ConcreteType:  v.ConcreteType,
		ConcreteModel: v.ConcreteModel,
		Scalar:        CloneExpr(v.Scalar),
		Present:       v.Present,
		Span:          v.Span,
		Layer:         v.Layer,
	}
	if v.Fields != nil {
		out.Fields = make(map[string]*ComposedValue, len(v.Fields))
		for k, child := range v.Fields {
			out.Fields[k] = child.Clone()
		}
		out.FieldOrder = append([]string(nil), v.FieldOrder...)
	}
	if v.Entries != nil {
		out.Entries = make(map[string]*ComposedValue, len(v.Entries))
		for k, child := range v.Entries {
			out.Entries[k] = child.Clone()
		}
		out.EntryOrder = append([]string(nil), v.EntryOrder...)
	}
	if v.Elements != nil {
		out.Elements = make([]*ComposedValue, len(v.Elements))
		for i, el := range v.Elements {
			out.Elements[i] = el.Clone()
		}
	}
	return out
}

// PathValue traverses structs, dereferenced pointers, concrete interface bodies,
// and maps by key/field name.
func (v *ComposedValue) PathValue(path ...string) *ComposedValue {
	curr := v
	for _, seg := range path {
		if curr == nil || !curr.Present {
			return nil
		}
		tm := unwrapPointerModel(curr.effectiveModel())
		if tm == nil {
			return nil
		}
		switch tm.Kind {
		case KindStruct:
			if f := tm.LookupField(seg); f != nil {
				seg = f.Key
			}
			curr = curr.Fields[seg]
		case KindMap:
			curr = curr.Entries[seg]
		default:
			return nil
		}
	}
	if curr == nil || !curr.Present {
		return nil
	}
	return curr
}

func (v *ComposedValue) effectiveModel() *TypeModel {
	if v == nil {
		return nil
	}
	if v.ConcreteModel != nil {
		return v.ConcreteModel
	}
	return v.Type
}

func unwrapPointerModel(tm *TypeModel) *TypeModel {
	for tm != nil && tm.Kind == KindPointer {
		tm = tm.ElemType
	}
	return tm
}

// ModelComposeResult contains the canonical effective document, the typed
// ComposedValue tree, and all nonfatal diagnostics emitted during composition.
type ModelComposeResult struct {
	Document    *Document
	Value       *ComposedValue
	Diagnostics []Diagnostic
}

type modelComposeEngine struct {
	model     *Model
	sensitive map[string]bool
	tracker   *modelTracker
}

type modelTracker struct {
	opts        CompositionOptions
	diagnostics []Diagnostic
	lastLayer   map[string]string
	lastSpan    map[string]Span
}

func newModelTracker(opts CompositionOptions) *modelTracker {
	return &modelTracker{
		opts:      opts,
		lastLayer: map[string]string{},
		lastSpan:  map[string]Span{},
	}
}

func (t *modelTracker) clone() *modelTracker {
	c := &modelTracker{
		opts:        t.opts,
		diagnostics: append([]Diagnostic(nil), t.diagnostics...),
		lastLayer:   make(map[string]string, len(t.lastLayer)),
		lastSpan:    make(map[string]Span, len(t.lastSpan)),
	}
	for k, v := range t.lastLayer {
		c.lastLayer[k] = v
	}
	for k, v := range t.lastSpan {
		c.lastSpan[k] = v
	}
	return c
}

func (t *modelTracker) record(path, layer string, span Span, completeOverwrite bool) {
	if completeOverwrite && layer != "" {
		if prevLayer, ok := t.lastLayer[path]; ok && prevLayer == layer {
			var superseded []Span
			if prevSpan, okSpan := t.lastSpan[path]; okSpan && !prevSpan.IsZero() {
				superseded = []Span{prevSpan}
			}
			msg := fmt.Sprintf("declaration at %s completely supersedes an earlier contribution in layer %q", path, layer)
			d := Diagnostic{
				Severity:        SeverityWarning,
				Code:            CodeSameLayerOverwrite,
				Stage:           StageCompose,
				Path:            path,
				Layer:           layer,
				Span:            span,
				SupersededSpans: superseded,
				Message:         msg,
			}
			t.diagnostics = append(t.diagnostics, d)
		}
	}
	t.lastLayer[path] = layer
	t.lastSpan[path] = span
}

func (t *modelTracker) clearPrefix(prefix string) {
	dot := prefix + "."
	for k := range t.lastLayer {
		if k == prefix || strings.HasPrefix(k, dot) {
			delete(t.lastLayer, k)
			delete(t.lastSpan, k)
		}
	}
}

// ComposeModel performs schema-directed sequential composition across layers,
// enforcing all Go-type, collection, mutation, predicate, keyed-guard, and
// interface-refinement semantics atomically per operation.
func ComposeModel(model *Model, layers []SourceLayer, opts CompositionOptions) (*ModelComposeResult, error) {
	if err := model.Validate(); err != nil {
		return nil, &ConfigError{Stage: StageCompose, Err: err}
	}

	expectedID := opts.ExpectedIdentity
	if expectedID == "" {
		expectedID = model.Identity
	}
	maxVer := opts.MaxVersion
	if maxVer == 0 {
		maxVer = model.Version
	}

	ordered := orderSourceLayers(layers)
	for _, l := range ordered {
		if l.Document == nil {
			return nil, &ConfigError{
				Stage: StageCompose,
				Err:   fmt.Errorf("layer %q has nil document", l.Name),
			}
		}
		if expectedID != "" || maxVer > 0 {
			if err := l.Document.CheckCompatibility(expectedID, maxVer); err != nil {
				return nil, &ConfigError{
					Stage: StageCompose,
					Err:   fmt.Errorf("layer %q compatibility error: %w", l.Name, err),
				}
			}
		}
	}

	sens := map[string]bool{}
	for k, v := range opts.SensitivePaths {
		if v {
			sens[k] = true
		}
	}
	collectSensitivePaths(model.Root, "", sens, map[*TypeModel]bool{})

	eng := &modelComposeEngine{
		model:     model,
		sensitive: sens,
		tracker:   newModelTracker(opts),
	}

	rootVal := newComposedValue(model.Root)
	rootVal.Present = true

	identity := model.Identity
	version := model.Version
	hasVersion := version > 0
	var headerSpan Span
	if len(ordered) > 0 && ordered[0].Document != nil {
		if ordered[0].Document.Identity != "" {
			identity = ordered[0].Document.Identity
		}
		if ordered[0].Document.HasVersion {
			version = ordered[0].Document.Version
			hasVersion = true
			headerSpan = ordered[0].Document.HeaderSpan
		}
	}

	for _, layer := range ordered {
		layerName := layer.logicalLayer()
		for _, item := range layer.Document.Items {
			snapshotVal := rootVal.Clone()
			snapshotTracker := eng.tracker.clone()
			var err error
			switch v := item.(type) {
			case Entry:
				if v.Anonymous {
					err = &ConfigError{Stage: StageCompose, Source: v.Span, Err: fmt.Errorf("anonymous value not allowed at document root")}
				} else {
					err = applyEntryToValue(eng, snapshotVal, nil, v, "", layerName, snapshotTracker)
				}
			case *Section:
				err = applySectionToValue(eng, snapshotVal, nil, v, "", layerName, snapshotTracker)
			}
			if err != nil {
				// Atomic rollback: discard snapshotVal and snapshotTracker on failure.
				return nil, err
			}
			rootVal = snapshotVal
			eng.tracker = snapshotTracker
		}
	}

	for _, d := range eng.tracker.diagnostics {
		if opts.Diagnostics != nil {
			*opts.Diagnostics = append(*opts.Diagnostics, d)
		}
		if opts.OnDiagnostic != nil {
			opts.OnDiagnostic(d)
		}
		if opts.WarnCollector != nil {
			opts.WarnCollector(CompositionWarning{
				Stage:   d.Stage,
				Path:    d.Path,
				Message: d.Message,
				Span:    d.Span,
			})
		}
	}

	doc := composedValueToDocument(rootVal, identity, version, hasVersion, headerSpan)
	return &ModelComposeResult{
		Document:    doc,
		Value:       rootVal,
		Diagnostics: eng.tracker.diagnostics,
	}, nil
}

func collectSensitivePaths(tm *TypeModel, prefix string, out map[string]bool, seen map[*TypeModel]bool) {
	if tm == nil || seen[tm] {
		return
	}
	seen[tm] = true
	tm = unwrapPointerModel(tm)
	if tm == nil {
		return
	}
	switch tm.Kind {
	case KindStruct:
		for _, f := range tm.Fields {
			p := joinComposePath(prefix, f.Key)
			if f.Sensitive {
				out[p] = true
			}
			collectSensitivePaths(f.Type, p, out, seen)
		}
	case KindMap, KindSlice:
		collectSensitivePaths(tm.ElemType, prefix, out, seen)
	case KindInterface:
		for _, impl := range tm.Implementations {
			collectSensitivePaths(impl.Type, prefix, out, seen)
		}
	}
}

func newComposedValue(tm *TypeModel) *ComposedValue {
	v := &ComposedValue{Type: tm}
	base := unwrapPointerModel(tm)
	if base != nil {
		switch base.Kind {
		case KindStruct:
			v.Fields = map[string]*ComposedValue{}
		case KindMap:
			v.Entries = map[string]*ComposedValue{}
		}
	}
	return v
}

func applyEntryToValue(eng *modelComposeEngine, curr *ComposedValue, ownerField *FieldModel, e Entry, path, layerName string, tracker *modelTracker) error {
	segs := e.Path
	if len(segs) == 0 {
		segs = []PathSegment{{
			TypeQualifier: e.TypeQualifier,
			Name:          e.Key,
			Predicates:    e.Predicates,
			Mutation:      e.Mutation,
			Span:          e.Span,
		}}
	}

	leaf := segs[len(segs)-1]
	allowCreate := leaf.Mutation == MutationNone || (leaf.Mutation.IsUpsert() && len(leaf.Predicates) == 0) || leaf.Mutation == MutationAdd

	targetContainer := curr
	curField := ownerField
	curPath := path

	for i := 0; i < len(segs)-1; i++ {
		seg := segs[i]
		// Only allow creating intermediate map keys for ordinary declarations or unguarded upserts.
		// Strict operations ([=], [~], [-]) and guarded upserts require existing intermediate targets unless the immediate parent of [+] is the collection itself.
		stepAllowCreate := allowCreate
		if leaf.Mutation == MutationAdd && i < len(segs)-2 {
			stepAllowCreate = true
		}
		if leaf.Mutation == MutationAdd && i == len(segs)-2 {
			// e.g. `services newservice[+]`: `services` is a struct field, `newservice` is the leaf;
			// `jobs[+]`: len(segs)==1.
			stepAllowCreate = true
		}
		nextVal, nextField, nextPath, err := descendSegment(targetContainer, curPath, seg, stepAllowCreate, layerName)
		if err != nil {
			// Starred terminal ops succeed as no-op when an intermediate map key does not exist.
			if leaf.Mutation.IsStarred() && isMissingTargetComposeErr(err) {
				return nil
			}
			return err
		}
		targetContainer = nextVal
		curField = nextField
		curPath = nextPath
	}
	leafEntry := Entry{
		Key:           leaf.Name,
		TypeQualifier: leaf.TypeQualifier,
		Predicates:    leaf.Predicates,
		Mutation:      leaf.Mutation,
		Value:         e.Value,
		Bodyless:      e.Bodyless,
		Span:          e.Span,
		Origin:        e.Origin,
	}
	return applyTerminalEntryToValue(eng, targetContainer, curField, leafEntry, curPath, layerName, tracker)
}

func applySectionToValue(eng *modelComposeEngine, curr *ComposedValue, ownerField *FieldModel, sec *Section, path, layerName string, tracker *modelTracker) error {
	if sec.Name == "" {
		return &ConfigError{
			Stage:  StageCompose,
			Path:   path,
			Source: sec.Span,
			Err:    fmt.Errorf("unexpected anonymous block at non-slice target %q", path),
		}
	}

	baseModel := unwrapPointerModel(curr.effectiveModel())
	if baseModel == nil {
		return &ConfigError{Stage: StageCompose, Path: path, Source: sec.Span, Err: fmt.Errorf("cannot traverse into nil schema model")}
	}

	targetName := sec.Name
	var nextField *FieldModel
	var childModel *TypeModel
	switch baseModel.Kind {
	case KindStruct:
		f := baseModel.LookupField(sec.Name)
		if f == nil || f.RuntimeOnly {
			return &ConfigError{
				Stage:  StageCompose,
				Path:   joinComposePath(path, sec.Name),
				Source: sec.Span,
				Err:    fmt.Errorf("unknown field %q on %s", sec.Name, baseModel.GoType),
			}
		}
		targetName = f.Key
		nextField = f
		childModel = f.Type
	case KindMap:
		nextField = ownerField
		childModel = baseModel.ElemType
	default:
		return &ConfigError{
			Stage:  StageCompose,
			Path:   joinComposePath(path, sec.Name),
			Source: sec.Span,
			Err:    fmt.Errorf("cannot select member %q on non-struct/non-map type %s", sec.Name, baseModel.GoType),
		}
	}

	targetPath := joinComposePath(path, targetName)
	targetBaseModel := unwrapPointerModel(childModel)

	// Slice field block (e.g. mirrors { ... }, jobs { { ... } }, jobs[+] { ... }, jobs[?command="sync"][~] { ... })
	if targetBaseModel != nil && targetBaseModel.Kind == KindSlice {
		return applySliceSectionOp(eng, curr, nextField, targetName, childModel, sec, targetPath, layerName, tracker)
	}

	// Query predicate on a whole map container (e.g. services[?role="backend"][~*] { enabled false }).
	if targetBaseModel != nil && targetBaseModel.Kind == KindMap && len(sec.Predicates) > 0 {
		return applyMapQuerySectionOp(eng, curr, nextField, targetName, childModel, sec, targetPath, layerName, tracker)
	}

	// Keyed guard or mutation on a map entry or struct/interface child field.
	existing := getChildSlot(curr, baseModel.Kind, targetName)
	if len(sec.Predicates) > 0 {
		if baseModel.Kind != KindMap {
			return &ConfigError{
				Stage:  StageCompose,
				Path:   targetPath,
				Source: sec.Span,
				Err:    fmt.Errorf("query predicates are only valid on collection or keyed targets, not field %q", targetName),
			}
		}
		if sec.Mutation == MutationAdd {
			return &ConfigError{
				Stage:  StageCompose,
				Path:   targetPath,
				Source: sec.Span,
				Err:    fmt.Errorf("insertion operator [+] does not accept predicates"),
			}
		}
		if existing != nil && existing.Present {
			ok, err := evalModelPredicates(existing, nextField, sec.Predicates, targetPath)
			if err != nil {
				return err
			}
			if !ok {
				return &ConfigError{
					Stage:  StageCompose,
					Path:   targetPath,
					Source: sec.Span,
					Err:    fmt.Errorf("keyed guard failed for existing key %q", targetName),
				}
			}
			return applyMatchedSectionBody(eng, curr, baseModel.Kind, targetName, existing, nextField, childModel, sec, targetPath, layerName, tracker)
		}
		// Target key is absent while predicates are present.
		if sec.Mutation.IsStarred() {
			return nil
		}
		if sec.Mutation.IsUpsert() {
			return &ConfigError{
				Stage:  StageCompose,
				Path:   targetPath,
				Source: sec.Span,
				Err:    fmt.Errorf("guarded creation for absent key %q is undefined (predicates are not initializers)", targetName),
			}
		}
		return &ConfigError{
			Stage:  StageCompose,
			Path:   targetPath,
			Source: sec.Span,
			Err:    fmt.Errorf("target key %q does not exist for %s", targetName, sec.Mutation),
		}
	}

	// Unguarded mutations & bare blocks on Struct, Map, or Interface fields / Map entries.
	switch sec.Mutation {
	case MutationDelete:
		if existing == nil || !existing.Present {
			return &ConfigError{
				Stage:  StageCompose,
				Path:   targetPath,
				Source: sec.Span,
				Err:    fmt.Errorf("deletion target %q does not exist", targetPath),
			}
		}
		deleteChildSlot(curr, baseModel.Kind, targetName)
		tracker.record(targetPath, layerName, sec.Span, true)
		tracker.clearPrefix(targetPath)
		return nil

	case MutationDeleteAll:
		if existing != nil && existing.Present {
			deleteChildSlot(curr, baseModel.Kind, targetName)
			tracker.record(targetPath, layerName, sec.Span, true)
			tracker.clearPrefix(targetPath)
		}
		return nil

	case MutationAdd:
		if baseModel.Kind != KindMap {
			return &ConfigError{
				Stage:  StageCompose,
				Path:   targetPath,
				Source: sec.Span,
				Err:    fmt.Errorf("[+] insertion is only supported on collections/maps, not field %q", targetName),
			}
		}
		if existing != nil && existing.Present {
			return &ConfigError{
				Stage:  StageCompose,
				Path:   targetPath,
				Source: sec.Span,
				Err:    fmt.Errorf("map key %q already exists for [+] insertion", targetPath),
			}
		}
		slot, err := createAndConfigureSlot(eng, childModel, nextField, sec, targetPath, layerName, tracker, false)
		if err != nil {
			return err
		}
		setChildSlot(curr, baseModel.Kind, targetName, slot)
		return nil

	case MutationReplace:
		if (existing == nil || !existing.Present) && !(targetBaseModel.Kind == KindStruct && baseModel.Kind == KindStruct) {
			return &ConfigError{
				Stage:  StageCompose,
				Path:   targetPath,
				Source: sec.Span,
				Err:    fmt.Errorf("replacement target %q does not exist", targetPath),
			}
		}
		if baseModel.Kind == KindStruct && existing == nil {
			// Struct fields cannot be queried as absent unless interface or map entry; check presence for interface.
			if targetBaseModel.Kind == KindInterface {
				slot, err := createAndConfigureSlot(eng, childModel, nextField, sec, targetPath, layerName, tracker, false)
				if err != nil {
					return err
				}
				setChildSlot(curr, baseModel.Kind, targetName, slot)
				return nil
			}
			return &ConfigError{
				Stage:  StageCompose,
				Path:   targetPath,
				Source: sec.Span,
				Err:    fmt.Errorf("replacement target %q does not exist", targetPath),
			}
		}
		return applyMatchedSectionBody(eng, curr, baseModel.Kind, targetName, existing, nextField, childModel, sec, targetPath, layerName, tracker)

	case MutationReplaceAll:
		if existing == nil || !existing.Present {
			return nil
		}
		return applyMatchedSectionBody(eng, curr, baseModel.Kind, targetName, existing, nextField, childModel, sec, targetPath, layerName, tracker)

	case MutationMutate:
		if existing == nil || !existing.Present {
			return &ConfigError{
				Stage:  StageCompose,
				Path:   targetPath,
				Source: sec.Span,
				Err:    fmt.Errorf("modification target %q does not exist", targetPath),
			}
		}
		return applyMatchedSectionBody(eng, curr, baseModel.Kind, targetName, existing, nextField, childModel, sec, targetPath, layerName, tracker)

	case MutationMutateAll:
		if existing == nil || !existing.Present {
			return nil
		}
		return applyMatchedSectionBody(eng, curr, baseModel.Kind, targetName, existing, nextField, childModel, sec, targetPath, layerName, tracker)

	case MutationUpsertReplace, MutationUpsertMutate:
		if existing != nil && existing.Present {
			return applyMatchedSectionBody(eng, curr, baseModel.Kind, targetName, existing, nextField, childModel, sec, targetPath, layerName, tracker)
		}
		slot, err := createAndConfigureSlot(eng, childModel, nextField, sec, targetPath, layerName, tracker, false)
		if err != nil {
			return err
		}
		setChildSlot(curr, baseModel.Kind, targetName, slot)
		return nil

	case MutationNone:
		// Bare empty map check (e.g. `labels {}` when Type is KindMap) -> invalid per #24 / #25.
		if targetBaseModel != nil && targetBaseModel.Kind == KindMap && (sec.EmptyBrace || len(sec.Items) == 0) {
			return &ConfigError{
				Stage:  StageCompose,
				Path:   targetPath,
				Source: sec.Span,
				Err:    fmt.Errorf("bare empty map declaration %q is invalid; use [=] {} to replace or clear a map", targetPath),
			}
		}
		if existing != nil && existing.Present {
			return applyMatchedSectionBody(eng, curr, baseModel.Kind, targetName, existing, nextField, childModel, sec, targetPath, layerName, tracker)
		}
		slot, err := createAndConfigureSlot(eng, childModel, nextField, sec, targetPath, layerName, tracker, false)
		if err != nil {
			return err
		}
		setChildSlot(curr, baseModel.Kind, targetName, slot)
		return nil
	}
	return nil
}

func applyMatchedSectionBody(
	eng *modelComposeEngine,
	parent *ComposedValue,
	parentKind TypeKind,
	slotKey string,
	existing *ComposedValue,
	ownerField *FieldModel,
	slotModel *TypeModel,
	sec *Section,
	targetPath string,
	layerName string,
	tracker *modelTracker,
) error {
	isReplace := sec.Mutation == MutationReplace || sec.Mutation == MutationReplaceAll || sec.Mutation == MutationUpsertReplace
	if isReplace {
		tracker.clearPrefix(targetPath)
		slot, err := createAndConfigureSlot(eng, slotModel, ownerField, sec, targetPath, layerName, tracker, true)
		if err != nil {
			return err
		}
		setChildSlot(parent, parentKind, slotKey, slot)
		return nil
	}

	// Partial merge / modify (MutationNone, MutationMutate, MutationMutateAll, MutationUpsertMutate).
	baseTM := unwrapPointerModel(slotModel)
	if baseTM != nil && baseTM.Kind == KindInterface {
		if err := ensureInterfaceMergeAllowed(existing, baseTM, sec.TypeQualifier, targetPath, sec.Span); err != nil {
			return err
		}
	}
	for _, it := range sec.Items {
		switch v := it.(type) {
		case Entry:
			if v.Anonymous {
				return &ConfigError{Stage: StageCompose, Path: targetPath, Source: v.Span, Err: fmt.Errorf("unexpected anonymous entry in %s", targetPath)}
			}
			if err := applyEntryToValue(eng, existing, ownerField, v, targetPath, layerName, tracker); err != nil {
				return err
			}
		case *Section:
			if err := applySectionToValue(eng, existing, ownerField, v, targetPath, layerName, tracker); err != nil {
				return err
			}
		}
	}
	return nil
}

func createAndConfigureSlot(
	eng *modelComposeEngine,
	slotModel *TypeModel,
	ownerField *FieldModel,
	sec *Section,
	targetPath string,
	layerName string,
	tracker *modelTracker,
	overwriting bool,
) (*ComposedValue, error) {
	slot := newComposedValue(slotModel)
	slot.Present = true
	slot.Span = sec.Span
	slot.Layer = layerName

	baseTM := unwrapPointerModel(slotModel)
	if baseTM != nil && baseTM.Kind == KindInterface {
		impl, err := resolveInterfaceQualifier(baseTM, sec.TypeQualifier, targetPath, sec.Span)
		if err != nil {
			return nil, err
		}
		slot.ConcreteType = impl.Name
		slot.ConcreteModel = impl.Type
		slot.Fields = map[string]*ComposedValue{}
	}

	if overwriting {
		tracker.record(targetPath, layerName, sec.Span, true)
	} else {
		tracker.record(targetPath, layerName, sec.Span, false)
	}

	for _, it := range sec.Items {
		switch v := it.(type) {
		case Entry:
			if v.Anonymous {
				return nil, &ConfigError{Stage: StageCompose, Path: targetPath, Source: v.Span, Err: fmt.Errorf("unexpected anonymous entry in %s", targetPath)}
			}
			if err := applyEntryToValue(eng, slot, ownerField, v, targetPath, layerName, tracker); err != nil {
				return nil, err
			}
		case *Section:
			if err := applySectionToValue(eng, slot, ownerField, v, targetPath, layerName, tracker); err != nil {
				return nil, err
			}
		}
	}
	return slot, nil
}

func applyMapQuerySectionOp(
	eng *modelComposeEngine,
	parent *ComposedValue,
	mapField *FieldModel,
	fieldKey string,
	mapModel *TypeModel,
	sec *Section,
	targetPath string,
	layerName string,
	tracker *modelTracker,
) error {
	if sec.Mutation == MutationAdd {
		return &ConfigError{
			Stage:  StageCompose,
			Path:   targetPath,
			Source: sec.Span,
			Err:    fmt.Errorf("insertion operator [+] does not accept query predicates"),
		}
	}
	mapVal := parent.Fields[fieldKey]
	if mapVal == nil || !mapVal.Present {
		if sec.Mutation.IsStarred() {
			return nil
		}
		return &ConfigError{
			Stage:  StageCompose,
			Path:   targetPath,
			Source: sec.Span,
			Err:    fmt.Errorf("query target %q has no entries matching predicate for %s", targetPath, sec.Mutation),
		}
	}

	// Establish the complete match set before applying any mutation (atomic).
	var matches []string
	for _, k := range mapVal.EntryOrder {
		entryVal := mapVal.Entries[k]
		if entryVal == nil || !entryVal.Present {
			continue
		}
		ok, err := evalModelPredicates(entryVal, mapField, sec.Predicates, joinComposePath(targetPath, k))
		if err != nil {
			return err
		}
		if ok {
			matches = append(matches, k)
		}
	}

	if len(matches) == 0 {
		if sec.Mutation.IsStarred() {
			return nil
		}
		return &ConfigError{
			Stage:  StageCompose,
			Path:   targetPath,
			Source: sec.Span,
			Err:    fmt.Errorf("query on %q matched 0 entries for strict %s", targetPath, sec.Mutation),
		}
	}
	if !sec.Mutation.IsStarred() && len(matches) > 1 {
		return &ConfigError{
			Stage:  StageCompose,
			Path:   targetPath,
			Source: sec.Span,
			Err:    fmt.Errorf("query on %q matched %d entries; strict %s requires exactly 1 match", targetPath, len(matches), sec.Mutation),
		}
	}

	if sec.Mutation.IsDelete() {
		for _, k := range matches {
			kp := joinComposePath(targetPath, k)
			deleteChildSlot(mapVal, KindMap, k)
			tracker.record(kp, layerName, sec.Span, true)
			tracker.clearPrefix(kp)
		}
		return nil
	}

	elemModel := unwrapPointerModel(mapModel).ElemType
	for _, k := range matches {
		kp := joinComposePath(targetPath, k)
		entryVal := mapVal.Entries[k]
		if err := applyMatchedSectionBody(eng, mapVal, KindMap, k, entryVal, mapField, elemModel, sec, kp, layerName, tracker); err != nil {
			return err
		}
	}
	return nil
}

func applySliceSectionOp(
	eng *modelComposeEngine,
	parent *ComposedValue,
	sliceField *FieldModel,
	fieldKey string,
	sliceModel *TypeModel,
	sec *Section,
	targetPath string,
	layerName string,
	tracker *modelTracker,
) error {
	elemModel := unwrapPointerModel(sliceModel).ElemType
	elemBase := unwrapPointerModel(elemModel)

	existing := parent.Fields[fieldKey]

	// Queried slice operation: jobs[?command="sync"][~] { retries 5 } or mirrors[?="https://a"][-*]
	if len(sec.Predicates) > 0 {
		if sec.Mutation == MutationAdd {
			return &ConfigError{Stage: StageCompose, Path: targetPath, Source: sec.Span, Err: fmt.Errorf("insertion operator [+] does not accept query predicates")}
		}
		if existing == nil || !existing.Present {
			if sec.Mutation.IsStarred() {
				return nil
			}
			return &ConfigError{Stage: StageCompose, Path: targetPath, Source: sec.Span, Err: fmt.Errorf("query on %q matched 0 elements for strict %s", targetPath, sec.Mutation)}
		}
		var matches []int
		for i, el := range existing.Elements {
			ok, err := evalModelPredicates(el, sliceField, sec.Predicates, targetPath)
			if err != nil {
				return err
			}
			if ok {
				matches = append(matches, i)
			}
		}
		if len(matches) == 0 {
			if sec.Mutation.IsStarred() {
				return nil
			}
			return &ConfigError{Stage: StageCompose, Path: targetPath, Source: sec.Span, Err: fmt.Errorf("query on %q matched 0 elements for strict %s", targetPath, sec.Mutation)}
		}
		if !sec.Mutation.IsStarred() && len(matches) > 1 {
			return &ConfigError{Stage: StageCompose, Path: targetPath, Source: sec.Span, Err: fmt.Errorf("query on %q matched %d elements; strict %s requires exactly 1 match", targetPath, len(matches), sec.Mutation)}
		}
		if sec.Mutation.IsDelete() {
			delSet := map[int]bool{}
			for _, idx := range matches {
				delSet[idx] = true
			}
			var kept []*ComposedValue
			for i, el := range existing.Elements {
				if !delSet[i] {
					kept = append(kept, el)
				}
			}
			existing.Elements = kept
			tracker.record(targetPath, layerName, sec.Span, true)
			return nil
		}
		for _, idx := range matches {
			el := existing.Elements[idx]
			if sec.Mutation == MutationReplace || sec.Mutation == MutationReplaceAll {
				repl, err := buildSliceStructOrInterfaceElement(eng, elemModel, sliceField, sec, targetPath, layerName, tracker)
				if err != nil {
					return err
				}
				existing.Elements[idx] = repl
			} else {
				if err := applyMatchedSectionBody(eng, existing, KindStruct, "", el, sliceField, elemModel, sec, targetPath, layerName, tracker); err != nil {
					return err
				}
			}
		}
		return nil
	}

	switch sec.Mutation {
	case MutationDelete:
		if existing == nil || !existing.Present {
			return &ConfigError{Stage: StageCompose, Path: targetPath, Source: sec.Span, Err: fmt.Errorf("deletion target %q does not exist", targetPath)}
		}
		delete(parent.Fields, fieldKey)
		tracker.record(targetPath, layerName, sec.Span, true)
		return nil

	case MutationDeleteAll:
		if existing != nil && existing.Present {
			delete(parent.Fields, fieldKey)
			tracker.record(targetPath, layerName, sec.Span, true)
		}
		return nil

	case MutationAdd:
		// Single-element insertion: jobs[+] { command sync; retries 3 } or rules[+] Regex: { ... }
		if elemBase != nil && elemBase.Kind != KindStruct && elemBase.Kind != KindInterface {
			return &ConfigError{
				Stage:  StageCompose,
				Path:   targetPath,
				Source: sec.Span,
				Err:    fmt.Errorf("block [+] on scalar slice %q is ambiguous; pass a single scalar value per [+] operation", targetPath),
			}
		}
		var elem *ComposedValue
		var err error
		if elemBase != nil && elemBase.Kind == KindInterface && len(sec.Items) == 1 {
			if childSec, ok := sec.Items[0].(*Section); ok && childSec.Name == "" {
				elem, err = buildSliceStructOrInterfaceElement(eng, elemModel, sliceField, childSec, targetPath, layerName, tracker)
			} else {
				elem, err = buildSliceStructOrInterfaceElement(eng, elemModel, sliceField, sec, targetPath, layerName, tracker)
			}
		} else {
			// Check for batch insertion of multiple anonymous `{ ... }` blocks inside `jobs[+] { { ... } { ... } }`!
			anonBlocks := 0
			for _, it := range sec.Items {
				if cs, ok := it.(*Section); ok && cs.Name == "" {
					anonBlocks++
				}
			}
			if anonBlocks > 0 {
				return &ConfigError{
					Stage:  StageCompose,
					Path:   targetPath,
					Source: sec.Span,
					Err:    fmt.Errorf("batch insertion is not supported for [+]; insert one element per operation"),
				}
			}
			elem, err = buildSliceStructOrInterfaceElement(eng, elemModel, sliceField, sec, targetPath, layerName, tracker)
		}
		if err != nil {
			return err
		}
		if existing == nil {
			existing = newComposedValue(sliceModel)
			existing.Present = true
			existing.Span = sec.Span
			existing.Layer = layerName
			setChildSlot(parent, KindStruct, fieldKey, existing)
		}
		existing.Elements = append(existing.Elements, elem)
		return nil

	case MutationNone, MutationReplace, MutationReplaceAll, MutationUpsertReplace:
		if sec.Mutation == MutationReplace && (existing == nil || !existing.Present) {
			return &ConfigError{Stage: StageCompose, Path: targetPath, Source: sec.Span, Err: fmt.Errorf("replacement target %q does not exist", targetPath)}
		}
		if sec.Mutation == MutationReplaceAll && (existing == nil || !existing.Present) {
			return nil
		}
		overwrote := existing != nil && existing.Present
		newSlice := newComposedValue(sliceModel)
		newSlice.Present = true
		newSlice.Span = sec.Span
		newSlice.Layer = layerName

		// Bare empty slice `mirrors {}` -> clear inherited slice cleanly.
		if !sec.EmptyBrace {
			for _, it := range sec.Items {
				switch v := it.(type) {
				case Entry:
					if !v.Anonymous {
						return &ConfigError{Stage: StageCompose, Path: targetPath, Source: v.Span, Err: fmt.Errorf("unexpected keyed entry %q inside slice %q", v.Key, targetPath)}
					}
					el, err := buildSliceScalarElement(eng, elemModel, sliceField, v.Value, v.Span, targetPath, layerName)
					if err != nil {
						return err
					}
					newSlice.Elements = append(newSlice.Elements, el)
				case *Section:
					if v.Name != "" {
						return &ConfigError{Stage: StageCompose, Path: targetPath, Source: v.Span, Err: fmt.Errorf("unexpected named block %q inside anonymous slice %q", v.Name, targetPath)}
					}
					el, err := buildSliceStructOrInterfaceElement(eng, elemModel, sliceField, v, targetPath, layerName, tracker)
					if err != nil {
						return err
					}
					newSlice.Elements = append(newSlice.Elements, el)
				}
			}
		}
		setChildSlot(parent, KindStruct, fieldKey, newSlice)
		tracker.record(targetPath, layerName, sec.Span, overwrote)
		return nil

	default:
		return &ConfigError{Stage: StageCompose, Path: targetPath, Source: sec.Span, Err: fmt.Errorf("unsupported slice block operator %s on %q", sec.Mutation, targetPath)}
	}
}

func buildSliceScalarElement(eng *modelComposeEngine, elemModel *TypeModel, ownerField *FieldModel, expr Expr, span Span, targetPath, layerName string) (*ComposedValue, error) {
	base := unwrapPointerModel(elemModel)
	if base != nil && base.Kind != KindScalar {
		return nil, &ConfigError{Stage: StageCompose, Path: targetPath, Source: span, Err: fmt.Errorf("expected structured element for %q, got scalar", targetPath)}
	}
	if err := validateScalarExprAgainstModel(eng.model, ownerField, elemModel, expr, targetPath, span); err != nil {
		return nil, err
	}
	return &ComposedValue{
		Type:    elemModel,
		Scalar:  CloneExpr(expr),
		Present: true,
		Span:    span,
		Layer:   layerName,
	}, nil
}

func buildSliceStructOrInterfaceElement(
	eng *modelComposeEngine,
	elemModel *TypeModel,
	ownerField *FieldModel,
	sec *Section,
	targetPath string,
	layerName string,
	tracker *modelTracker,
) (*ComposedValue, error) {
	base := unwrapPointerModel(elemModel)
	if base == nil || (base.Kind != KindStruct && base.Kind != KindInterface) {
		return nil, &ConfigError{Stage: StageCompose, Path: targetPath, Source: sec.Span, Err: fmt.Errorf("cannot populate scalar slice %q with structured block", targetPath)}
	}
	el := newComposedValue(elemModel)
	el.Present = true
	el.Span = sec.Span
	el.Layer = layerName
	if base.Kind == KindInterface {
		impl, err := resolveInterfaceQualifier(base, sec.TypeQualifier, targetPath, sec.Span)
		if err != nil {
			return nil, err
		}
		el.ConcreteType = impl.Name
		el.ConcreteModel = impl.Type
		el.Fields = map[string]*ComposedValue{}
	}
	for _, it := range sec.Items {
		switch v := it.(type) {
		case Entry:
			if v.Anonymous {
				return nil, &ConfigError{Stage: StageCompose, Path: targetPath, Source: v.Span, Err: fmt.Errorf("unexpected anonymous entry in slice element")}
			}
			if err := applyEntryToValue(eng, el, ownerField, v, targetPath, layerName, tracker); err != nil {
				return nil, err
			}
		case *Section:
			if err := applySectionToValue(eng, el, ownerField, v, targetPath, layerName, tracker); err != nil {
				return nil, err
			}
		}
	}
	return el, nil
}

func descendSegment(curr *ComposedValue, curPath string, seg PathSegment, allowCreate bool, layerName string) (*ComposedValue, *FieldModel, string, error) {
	base := unwrapPointerModel(curr.effectiveModel())
	if base == nil {
		return nil, nil, "", &ConfigError{Stage: StageCompose, Path: curPath, Source: seg.Span, Err: fmt.Errorf("cannot traverse nil schema type")}
	}
	switch base.Kind {
	case KindStruct:
		f := base.LookupField(seg.Name)
		if f == nil || f.RuntimeOnly {
			return nil, nil, "", &ConfigError{
				Stage:  StageCompose,
				Path:   joinComposePath(curPath, seg.Name),
				Source: seg.Span,
				Err:    fmt.Errorf("unknown field %q on %s", seg.Name, base.GoType),
			}
		}
		nextPath := joinComposePath(curPath, f.Key)
		slot := curr.Fields[f.Key]
		fBase := unwrapPointerModel(f.Type)
		if fBase != nil && fBase.Kind == KindInterface {
			if slot != nil && slot.Present {
				if err := ensureInterfaceMergeAllowed(slot, fBase, seg.TypeQualifier, nextPath, seg.Span); err != nil {
					return nil, nil, "", err
				}
				return slot, f, nextPath, nil
			}
			if !allowCreate {
				return nil, nil, "", &ConfigError{
					Stage:  StageCompose,
					Path:   nextPath,
					Source: seg.Span,
					Err:    fmt.Errorf("target %q does not exist", nextPath),
				}
			}
			impl, err := resolveInterfaceQualifier(fBase, seg.TypeQualifier, nextPath, seg.Span)
			if err != nil {
				return nil, nil, "", err
			}
			slot = newComposedValue(f.Type)
			slot.Present = true
			slot.ConcreteType = impl.Name
			slot.ConcreteModel = impl.Type
			slot.Fields = map[string]*ComposedValue{}
			slot.Span = seg.Span
			slot.Layer = layerName
			setChildSlot(curr, KindStruct, f.Key, slot)
			return slot, f, nextPath, nil
		}
		if slot == nil || !slot.Present {
			if !allowCreate && fBase != nil && (fBase.Kind == KindMap || fBase.Kind == KindPointer) {
				return nil, nil, "", &ConfigError{
					Stage:  StageCompose,
					Path:   nextPath,
					Source: seg.Span,
					Err:    fmt.Errorf("target %q does not exist", nextPath),
				}
			}
			slot = newComposedValue(f.Type)
			slot.Present = true
			slot.Span = seg.Span
			slot.Layer = layerName
			setChildSlot(curr, KindStruct, f.Key, slot)
		}
		return slot, f, nextPath, nil

	case KindMap:
		nextPath := joinComposePath(curPath, seg.Name)
		slot := curr.Entries[seg.Name]
		eBase := unwrapPointerModel(base.ElemType)
		if slot == nil || !slot.Present {
			if !allowCreate {
				return nil, nil, "", &ConfigError{
					Stage:  StageCompose,
					Path:   nextPath,
					Source: seg.Span,
					Err:    fmt.Errorf("target map key %q does not exist", nextPath),
				}
			}
			slot = newComposedValue(base.ElemType)
			slot.Present = true
			slot.Span = seg.Span
			slot.Layer = layerName
			if eBase != nil && eBase.Kind == KindInterface {
				impl, err := resolveInterfaceQualifier(eBase, seg.TypeQualifier, nextPath, seg.Span)
				if err != nil {
					return nil, nil, "", err
				}
				slot.ConcreteType = impl.Name
				slot.ConcreteModel = impl.Type
				slot.Fields = map[string]*ComposedValue{}
			}
			setChildSlot(curr, KindMap, seg.Name, slot)
			return slot, nil, nextPath, nil
		} else if eBase != nil && eBase.Kind == KindInterface {
			if err := ensureInterfaceMergeAllowed(slot, eBase, seg.TypeQualifier, nextPath, seg.Span); err != nil {
				return nil, nil, "", err
			}
		}
		return slot, nil, nextPath, nil

	default:
		return nil, nil, "", &ConfigError{
			Stage:  StageCompose,
			Path:   joinComposePath(curPath, seg.Name),
			Source: seg.Span,
			Err:    fmt.Errorf("cannot traverse %q on %s (%s)", seg.Name, base.GoType, base.Kind),
		}
	}
}

func isMissingTargetComposeErr(err error) bool {
	if err == nil {
		return false
	}
	return strings.Contains(err.Error(), "does not exist")
}

func applyTerminalEntryToValue(
	eng *modelComposeEngine,
	curr *ComposedValue,
	ownerField *FieldModel,
	e Entry,
	curPath string,
	layerName string,
	tracker *modelTracker,
) error {
	base := unwrapPointerModel(curr.effectiveModel())
	if base == nil {
		return &ConfigError{Stage: StageCompose, Path: curPath, Source: e.Span, Err: fmt.Errorf("cannot assign %q on nil model", e.Key)}
	}

	var targetName string
	var targetField *FieldModel
	var targetModel *TypeModel
	switch base.Kind {
	case KindStruct:
		f := base.LookupField(e.Key)
		if f == nil || f.RuntimeOnly {
			return &ConfigError{
				Stage:  StageCompose,
				Path:   joinComposePath(curPath, e.Key),
				Source: e.Span,
				Err:    fmt.Errorf("unknown field %q on %s", e.Key, base.GoType),
			}
		}
		targetName = f.Key
		targetField = f
		targetModel = f.Type
	case KindMap:
		targetName = e.Key
		targetField = ownerField
		targetModel = base.ElemType
	default:
		return &ConfigError{
			Stage:  StageCompose,
			Path:   joinComposePath(curPath, e.Key),
			Source: e.Span,
			Err:    fmt.Errorf("cannot set %q on %s (%s)", e.Key, base.GoType, base.Kind),
		}
	}

	targetPath := joinComposePath(curPath, targetName)
	targetBase := unwrapPointerModel(targetModel)
	existing := getChildSlot(curr, base.Kind, targetName)

	// Guarded / queried terminal entry (e.g. `services web[-]` with guard or `mirrors[?="..."]`).
	if len(e.Predicates) > 0 {
		if targetBase != nil && targetBase.Kind == KindSlice {
			if e.Mutation == MutationAdd {
				return &ConfigError{Stage: StageCompose, Path: targetPath, Source: e.Span, Err: fmt.Errorf("insertion operator [+] does not accept predicates")}
			}
			if existing == nil || !existing.Present {
				if e.Mutation.IsStarred() {
					return nil
				}
				return &ConfigError{Stage: StageCompose, Path: targetPath, Source: e.Span, Err: fmt.Errorf("query on %q matched 0 elements", targetPath)}
			}
			var matches []int
			for i, el := range existing.Elements {
				ok, err := evalModelPredicates(el, targetField, e.Predicates, targetPath)
				if err != nil {
					return err
				}
				if ok {
					matches = append(matches, i)
				}
			}
			if len(matches) == 0 {
				if e.Mutation.IsStarred() {
					return nil
				}
				return &ConfigError{Stage: StageCompose, Path: targetPath, Source: e.Span, Err: fmt.Errorf("query on %q matched 0 elements for strict %s", targetPath, e.Mutation)}
			}
			if !e.Mutation.IsStarred() && len(matches) > 1 {
				return &ConfigError{Stage: StageCompose, Path: targetPath, Source: e.Span, Err: fmt.Errorf("query on %q matched %d elements; strict %s requires 1 match", targetPath, len(matches), e.Mutation)}
			}
			if e.Mutation.IsDelete() {
				delSet := map[int]bool{}
				for _, idx := range matches {
					delSet[idx] = true
				}
				var kept []*ComposedValue
				for i, el := range existing.Elements {
					if !delSet[i] {
						kept = append(kept, el)
					}
				}
				existing.Elements = kept
				tracker.record(targetPath, layerName, e.Span, true)
				return nil
			}
			for _, idx := range matches {
				el, err := buildSliceScalarElement(eng, targetBase.ElemType, targetField, e.Value, e.Span, targetPath, layerName)
				if err != nil {
					return err
				}
				existing.Elements[idx] = el
			}
			tracker.record(targetPath, layerName, e.Span, true)
			return nil
		}

		if base.Kind != KindMap {
			return &ConfigError{Stage: StageCompose, Path: targetPath, Source: e.Span, Err: fmt.Errorf("predicates not valid on field %q", targetName)}
		}
		if existing != nil && existing.Present {
			ok, err := evalModelPredicates(existing, targetField, e.Predicates, targetPath)
			if err != nil {
				return err
			}
			if !ok {
				return &ConfigError{Stage: StageCompose, Path: targetPath, Source: e.Span, Err: fmt.Errorf("keyed guard failed on existing key %q", targetName)}
			}
			if e.Mutation.IsDelete() {
				deleteChildSlot(curr, KindMap, targetName)
				tracker.record(targetPath, layerName, e.Span, true)
				tracker.clearPrefix(targetPath)
				return nil
			}
		} else {
			if e.Mutation.IsStarred() {
				return nil
			}
			if e.Mutation.IsUpsert() {
				return &ConfigError{Stage: StageCompose, Path: targetPath, Source: e.Span, Err: fmt.Errorf("guarded creation for absent key %q is undefined", targetName)}
			}
			return &ConfigError{Stage: StageCompose, Path: targetPath, Source: e.Span, Err: fmt.Errorf("target key %q does not exist", targetName)}
		}
	}

	// Deletes.
	if e.Mutation.IsDelete() || (e.Mutation == MutationNone && e.Bodyless && e.Value == nil) {
		if existing == nil || !existing.Present {
			if e.Mutation.IsStarred() {
				return nil
			}
			return &ConfigError{Stage: StageCompose, Path: targetPath, Source: e.Span, Err: fmt.Errorf("deletion target %q does not exist", targetPath)}
		}
		deleteChildSlot(curr, base.Kind, targetName)
		tracker.record(targetPath, layerName, e.Span, true)
		tracker.clearPrefix(targetPath)
		return nil
	}

	// Slice field inline mutations (`mirrors[+] https://c...`, `tags []`, `tags [ "a", "b" ]`).
	if targetBase != nil && targetBase.Kind == KindSlice {
		if e.Mutation == MutationAdd {
			if _, isList := e.Value.(List); isList {
				return &ConfigError{Stage: StageCompose, Path: targetPath, Source: e.Span, Err: fmt.Errorf("batch insertion is not supported for [+]; insert one element per operation")}
			}
			el, err := buildSliceScalarElement(eng, targetBase.ElemType, targetField, e.Value, e.Span, targetPath, layerName)
			if err != nil {
				return err
			}
			if existing == nil {
				existing = newComposedValue(targetModel)
				existing.Present = true
				existing.Span = e.Span
				existing.Layer = layerName
				setChildSlot(curr, base.Kind, targetName, existing)
			}
			existing.Elements = append(existing.Elements, el)
			return nil
		}
		list, isList := e.Value.(List)
		if !isList {
			return &ConfigError{Stage: StageCompose, Path: targetPath, Source: e.Span, Err: fmt.Errorf("slice field %q requires a list or block of elements", targetPath)}
		}
		if e.Mutation == MutationReplace && (existing == nil || !existing.Present) {
			return &ConfigError{Stage: StageCompose, Path: targetPath, Source: e.Span, Err: fmt.Errorf("replacement target %q does not exist", targetPath)}
		}
		if e.Mutation == MutationReplaceAll && (existing == nil || !existing.Present) {
			return nil
		}
		overwrote := existing != nil && existing.Present
		newSlice := newComposedValue(targetModel)
		newSlice.Present = true
		newSlice.Span = e.Span
		newSlice.Layer = layerName
		for _, item := range list.Items {
			el, err := buildSliceScalarElement(eng, targetBase.ElemType, targetField, item, SpanOf(item), targetPath, layerName)
			if err != nil {
				return err
			}
			newSlice.Elements = append(newSlice.Elements, el)
		}
		setChildSlot(curr, base.Kind, targetName, newSlice)
		tracker.record(targetPath, layerName, e.Span, overwrote)
		return nil
	}

	// Map field inline `{ k: v }` expression.
	if targetBase != nil && targetBase.Kind == KindMap {
		mp, isMap := e.Value.(Map)
		if !isMap {
			return &ConfigError{Stage: StageCompose, Path: targetPath, Source: e.Span, Err: fmt.Errorf("map field %q requires a map expression or block", targetPath)}
		}
		if len(mp.Entries) == 0 && e.Mutation == MutationNone {
			return &ConfigError{Stage: StageCompose, Path: targetPath, Source: e.Span, Err: fmt.Errorf("bare empty map declaration %q is invalid; use [=] {} to clear or replace", targetPath)}
		}
		if e.Mutation == MutationReplace || e.Mutation == MutationReplaceAll || e.Mutation == MutationUpsertReplace {
			if e.Mutation == MutationReplace && (existing == nil || !existing.Present) {
				return &ConfigError{Stage: StageCompose, Path: targetPath, Source: e.Span, Err: fmt.Errorf("replacement target %q does not exist", targetPath)}
			}
			if e.Mutation == MutationReplaceAll && (existing == nil || !existing.Present) {
				return nil
			}
			overwrote := existing != nil && existing.Present
			tracker.clearPrefix(targetPath)
			existing = newComposedValue(targetModel)
			existing.Present = true
			existing.Span = e.Span
			existing.Layer = layerName
			setChildSlot(curr, base.Kind, targetName, existing)
			tracker.record(targetPath, layerName, e.Span, overwrote)
		} else if existing == nil || !existing.Present {
			if e.Mutation == MutationMutate {
				return &ConfigError{Stage: StageCompose, Path: targetPath, Source: e.Span, Err: fmt.Errorf("modification target %q does not exist", targetPath)}
			}
			if e.Mutation == MutationMutateAll {
				return nil
			}
			existing = newComposedValue(targetModel)
			existing.Present = true
			existing.Span = e.Span
			existing.Layer = layerName
			setChildSlot(curr, base.Kind, targetName, existing)
		}
		for _, en := range mp.Entries {
			subPath := joinComposePath(targetPath, en.Key)
			if err := validateScalarExprAgainstModel(eng.model, targetField, targetBase.ElemType, en.Value, subPath, en.Span); err != nil {
				return err
			}
			_, had := existing.Entries[en.Key]
			setChildSlot(existing, KindMap, en.Key, &ComposedValue{
				Type:    targetBase.ElemType,
				Scalar:  CloneExpr(en.Value),
				Present: true,
				Span:    en.Span,
				Layer:   layerName,
			})
			tracker.record(subPath, layerName, en.Span, had)
		}
		return nil
	}

	// Scalar field or scalar map entry assignment/mutation.
	if targetBase != nil && targetBase.Kind != KindScalar {
		return &ConfigError{Stage: StageCompose, Path: targetPath, Source: e.Span, Err: fmt.Errorf("field %q is %s (%s), cannot assign scalar value directly", targetPath, targetBase.GoType, targetBase.Kind)}
	}
	switch e.Mutation {
	case MutationAdd:
		if base.Kind != KindMap {
			return &ConfigError{Stage: StageCompose, Path: targetPath, Source: e.Span, Err: fmt.Errorf("[+] cannot be applied to scalar field %q", targetPath)}
		}
		if existing != nil && existing.Present {
			return &ConfigError{Stage: StageCompose, Path: targetPath, Source: e.Span, Err: fmt.Errorf("key %q already exists for [+]", targetPath)}
		}
	case MutationReplace, MutationMutate:
		if (existing == nil || !existing.Present) && base.Kind != KindStruct {
			return &ConfigError{Stage: StageCompose, Path: targetPath, Source: e.Span, Err: fmt.Errorf("target %q does not exist for %s", targetPath, e.Mutation)}
		}
	case MutationReplaceAll, MutationMutateAll:
		if existing == nil || !existing.Present {
			return nil
		}
	}

	if err := validateScalarExprAgainstModel(eng.model, targetField, targetModel, e.Value, targetPath, e.Span); err != nil {
		return err
	}
	overwrote := existing != nil && existing.Present
	setChildSlot(curr, base.Kind, targetName, &ComposedValue{
		Type:    targetModel,
		Scalar:  CloneExpr(e.Value),
		Present: true,
		Span:    e.Span,
		Layer:   layerName,
	})
	tracker.record(targetPath, layerName, e.Span, overwrote)
	return nil
}

func validateScalarExprAgainstModel(model *Model, field *FieldModel, tm *TypeModel, expr Expr, path string, span Span) error {
	if expr == nil {
		return nil
	}
	if _, isCall := expr.(Call); isCall {
		// Provider/runtime call expressions remain unresolved until Resolve stage.
		return nil
	}
	lit, ok := expr.(Literal)
	if !ok {
		return &ConfigError{Stage: StageCompose, Path: path, Source: span, Err: fmt.Errorf("expected scalar expression for %q, got %T", path, expr)}
	}
	base := unwrapPointerModel(tm)
	if base == nil {
		return nil
	}
	// If custom parser exists, leave value lexical text for custom parser decoding.
	if model != nil && model.EffectiveParser(field, base) != nil {
		return nil
	}
	switch base.GoType {
	case "bool":
		if _, err := strconv.ParseBool(lit.Value); err != nil {
			return &ConfigError{Stage: StageCompose, Path: path, Source: span, Err: fmt.Errorf("invalid bool value for %q: %w", path, err)}
		}
	case "int", "int8", "int16", "int32", "int64":
		if _, err := strconv.ParseInt(lit.Value, 10, 64); err != nil {
			return &ConfigError{Stage: StageCompose, Path: path, Source: span, Err: fmt.Errorf("invalid integer value for %q: %w", path, err)}
		}
	case "uint", "uint8", "uint16", "uint32", "uint64":
		if _, err := strconv.ParseUint(lit.Value, 10, 64); err != nil {
			return &ConfigError{Stage: StageCompose, Path: path, Source: span, Err: fmt.Errorf("invalid unsigned integer value for %q: %w", path, err)}
		}
	case "float32", "float64":
		if _, err := strconv.ParseFloat(lit.Value, 64); err != nil {
			return &ConfigError{Stage: StageCompose, Path: path, Source: span, Err: fmt.Errorf("invalid float value for %q: %w", path, err)}
		}
	case "time.Duration":
		if _, err := time.ParseDuration(lit.Value); err != nil {
			return &ConfigError{Stage: StageCompose, Path: path, Source: span, Err: fmt.Errorf("invalid duration value for %q: %w", path, err)}
		}
	}
	return nil
}

func resolveInterfaceQualifier(iface *TypeModel, qual, path string, sp Span) (*InterfaceImpl, error) {
	if qual == "" {
		return nil, &ConfigError{
			Stage:  StageCompose,
			Path:   path,
			Source: sp,
			Err:    fmt.Errorf("interface %q requires an explicit concrete type qualifier (e.g. Type:%s)", iface.GoType, lastPathSeg(path)),
		}
	}
	impl := iface.LookupImpl(qual)
	if impl == nil {
		return nil, &ConfigError{
			Stage:  StageCompose,
			Path:   path,
			Source: sp,
			Err:    fmt.Errorf("unknown concrete implementation %q for interface %s", qual, iface.GoType),
		}
	}
	return impl, nil
}

func ensureInterfaceMergeAllowed(existing *ComposedValue, iface *TypeModel, qual, path string, sp Span) error {
	if !existing.Present || existing.ConcreteType == "" {
		return &ConfigError{
			Stage:  StageCompose,
			Path:   path,
			Source: sp,
			Err:    fmt.Errorf("interface %q has no active implementation; refine with explicit Type:", path),
		}
	}
	if qual == "" {
		return &ConfigError{
			Stage:  StageCompose,
			Path:   path,
			Source: sp,
			Err:    fmt.Errorf("nested access/modification on interface %q requires explicit concrete type qualifier %s:", path, existing.ConcreteType),
		}
	}
	impl, err := resolveInterfaceQualifier(iface, qual, path, sp)
	if err != nil {
		return err
	}
	if existing.ConcreteType != impl.Name {
		return &ConfigError{
			Stage:  StageCompose,
			Path:   path,
			Source: sp,
			Err:    fmt.Errorf("incompatible implementation %q on %q (current implementation is %q); use [=] for whole replacement", impl.Name, path, existing.ConcreteType),
		}
	}
	return nil
}

func lastPathSeg(path string) string {
	if idx := strings.LastIndexByte(path, '.'); idx >= 0 {
		return path[idx+1:]
	}
	return path
}

func evalModelPredicates(candidate *ComposedValue, ownerField *FieldModel, preds []Predicate, path string) (bool, error) {
	for _, p := range preds {
		ok, err := evalModelPredicate(candidate, ownerField, p, path)
		if err != nil {
			return false, err
		}
		if !ok {
			return false, nil
		}
	}
	return true, nil
}

func evalModelPredicate(candidate *ComposedValue, ownerField *FieldModel, p Predicate, path string) (bool, error) {
	switch v := p.(type) {
	case AndPredicate:
		return evalModelPredicates(candidate, ownerField, v.Items, path)
	case OrPredicate:
		for _, item := range v.Items {
			ok, err := evalModelPredicate(candidate, ownerField, item, path)
			if err != nil {
				return false, err
			}
			if ok {
				return true, nil
			}
		}
		return false, nil
	case NotPredicate:
		ok, err := evalModelPredicate(candidate, ownerField, v.Inner, path)
		if err != nil {
			return false, err
		}
		return !ok, nil
	case SelfValuePredicate:
		return evalSelfValuePredicate(candidate, ownerField, v, path)
	case FieldPredicate:
		return evalFieldPredicateSteps(candidate, v.Steps, v.Value, path, v.Span)
	default:
		return false, &ConfigError{Stage: StageCompose, Path: path, Err: fmt.Errorf("unsupported predicate type %T", p)}
	}
}

func evalSelfValuePredicate(candidate *ComposedValue, ownerField *FieldModel, p SelfValuePredicate, path string) (bool, error) {
	if candidate == nil || !candidate.Present {
		return false, nil
	}
	base := unwrapPointerModel(candidate.effectiveModel())
	if base == nil || base.Kind != KindScalar {
		return false, &ConfigError{Stage: StageCompose, Path: path, Source: p.Span, Err: fmt.Errorf("self-value predicate [?=...] is only supported on primitive scalar values")}
	}
	// Reject [?=value] on custom/registered types (e.g. *url.URL, *regexp.Regexp, custom named parsers).
	if (ownerField != nil && ownerField.Parser != nil) || base.Parser != nil || !isBuiltinPrimitiveComparisonType(base.GoType) {
		return false, &ConfigError{
			Stage:  StageCompose,
			Path:   path,
			Source: p.Span,
			Err:    fmt.Errorf("self-value predicate [?=...] is undefined for custom/non-primitive type %s", base.GoType),
		}
	}
	return typedScalarEqual(base.GoType, candidate.Scalar, p.Value), nil
}

func evalFieldPredicateSteps(curr *ComposedValue, steps []PredicateStep, want Expr, path string, sp Span) (bool, error) {
	if len(steps) == 0 || curr == nil || !curr.Present {
		return false, nil
	}
	step := steps[0]
	base := unwrapPointerModel(curr.effectiveModel())
	if base == nil {
		return false, nil
	}

	var child *ComposedValue
	var childField *FieldModel
	switch base.Kind {
	case KindStruct:
		f := base.LookupField(step.Field)
		if f == nil {
			return false, &ConfigError{
				Stage:  StageCompose,
				Path:   path,
				Source: sp,
				Err:    fmt.Errorf("unknown field %q in query predicate on %s", step.Field, base.GoType),
			}
		}
		childField = f
		child = curr.Fields[f.Key]
	case KindMap:
		child = curr.Entries[step.Field]
	default:
		return false, &ConfigError{Stage: StageCompose, Path: path, Source: sp, Err: fmt.Errorf("cannot select field %q on %s in predicate", step.Field, base.GoType)}
	}

	if child == nil || !child.Present {
		return false, nil
	}

	childBase := unwrapPointerModel(child.effectiveModel())

	// Nested collection filter in predicate path: e.g. [?policy[?id="1"].role="backend"].
	// Evaluate remaining steps on the SAME matched element (correlated existential check).
	if len(step.Predicates) > 0 {
		switch childBase.Kind {
		case KindSlice:
			for _, el := range child.Elements {
				ok, err := evalModelPredicates(el, childField, step.Predicates, joinComposePath(path, step.Field))
				if err != nil {
					return false, err
				}
				if !ok {
					continue
				}
				if len(steps) == 1 {
					return true, nil
				}
				matchedRest, err := evalFieldPredicateSteps(el, steps[1:], want, joinComposePath(path, step.Field), sp)
				if err != nil {
					return false, err
				}
				if matchedRest {
					return true, nil
				}
			}
			return false, nil
		case KindMap:
			for _, k := range child.EntryOrder {
				entry := child.Entries[k]
				ok, err := evalModelPredicates(entry, childField, step.Predicates, joinComposePath(path, step.Field+"."+k))
				if err != nil {
					return false, err
				}
				if !ok {
					continue
				}
				if len(steps) == 1 {
					return true, nil
				}
				matchedRest, err := evalFieldPredicateSteps(entry, steps[1:], want, joinComposePath(path, step.Field+"."+k), sp)
				if err != nil {
					return false, err
				}
				if matchedRest {
					return true, nil
				}
			}
			return false, nil
		default:
			ok, err := evalModelPredicates(child, childField, step.Predicates, joinComposePath(path, step.Field))
			if err != nil {
				return false, err
			}
			if !ok {
				return false, nil
			}
		}
	}

	if len(steps) == 1 {
		if childBase.Kind != KindScalar {
			return false, &ConfigError{Stage: StageCompose, Path: path, Source: sp, Err: fmt.Errorf("predicate comparison target %q must be a scalar, got %s", step.Field, childBase.Kind)}
		}
		if (childField != nil && childField.Parser != nil) || childBase.Parser != nil || !isBuiltinPrimitiveComparisonType(childBase.GoType) {
			return false, &ConfigError{Stage: StageCompose, Path: path, Source: sp, Err: fmt.Errorf("predicate comparison not defined for custom/non-primitive type %s", childBase.GoType)}
		}
		return typedScalarEqual(childBase.GoType, child.Scalar, want), nil
	}
	return evalFieldPredicateSteps(child, steps[1:], want, joinComposePath(path, step.Field), sp)
}

func isBuiltinPrimitiveComparisonType(goType string) bool {
	switch goType {
	case "string", "bool",
		"int", "int8", "int16", "int32", "int64",
		"uint", "uint8", "uint16", "uint32", "uint64",
		"float32", "float64", "time.Duration":
		return true
	default:
		return false
	}
}

func typedScalarEqual(goType string, actual, want Expr) bool {
	la, oka := actual.(Literal)
	lb, okb := want.(Literal)
	if !oka || !okb {
		return false
	}
	switch goType {
	case "bool":
		ba, err1 := strconv.ParseBool(la.Value)
		bb, err2 := strconv.ParseBool(lb.Value)
		return err1 == nil && err2 == nil && ba == bb
	case "int", "int8", "int16", "int32", "int64":
		ia, err1 := strconv.ParseInt(la.Value, 10, 64)
		ib, err2 := strconv.ParseInt(lb.Value, 10, 64)
		return err1 == nil && err2 == nil && ia == ib
	case "uint", "uint8", "uint16", "uint32", "uint64":
		ua, err1 := strconv.ParseUint(la.Value, 10, 64)
		ub, err2 := strconv.ParseUint(lb.Value, 10, 64)
		return err1 == nil && err2 == nil && ua == ub
	case "float32", "float64":
		fa, err1 := strconv.ParseFloat(la.Value, 64)
		fb, err2 := strconv.ParseFloat(lb.Value, 64)
		return err1 == nil && err2 == nil && fa == fb
	case "time.Duration":
		da, err1 := time.ParseDuration(la.Value)
		db, err2 := time.ParseDuration(lb.Value)
		return err1 == nil && err2 == nil && da == db
	default:
		return la.Value == lb.Value
	}
}

func getChildSlot(parent *ComposedValue, parentKind TypeKind, key string) *ComposedValue {
	if parent == nil {
		return nil
	}
	if parentKind == KindMap {
		return parent.Entries[key]
	}
	return parent.Fields[key]
}

func setChildSlot(parent *ComposedValue, parentKind TypeKind, key string, val *ComposedValue) {
	if parentKind == KindMap {
		if parent.Entries == nil {
			parent.Entries = map[string]*ComposedValue{}
		}
		if _, exists := parent.Entries[key]; !exists {
			parent.EntryOrder = append(parent.EntryOrder, key)
		}
		parent.Entries[key] = val
		return
	}
	if parent.Fields == nil {
		parent.Fields = map[string]*ComposedValue{}
	}
	if _, exists := parent.Fields[key]; !exists {
		parent.FieldOrder = append(parent.FieldOrder, key)
	}
	parent.Fields[key] = val
}

func deleteChildSlot(parent *ComposedValue, parentKind TypeKind, key string) {
	if parent == nil {
		return
	}
	if parentKind == KindMap {
		delete(parent.Entries, key)
		for i, k := range parent.EntryOrder {
			if k == key {
				parent.EntryOrder = append(parent.EntryOrder[:i], parent.EntryOrder[i+1:]...)
				break
			}
		}
		return
	}
	delete(parent.Fields, key)
	for i, k := range parent.FieldOrder {
		if k == key {
			parent.FieldOrder = append(parent.FieldOrder[:i], parent.FieldOrder[i+1:]...)
			break
		}
	}
}

func composedValueToDocument(root *ComposedValue, identity string, version int, hasVersion bool, headerSpan Span) *Document {
	d := &Document{
		Identity:   identity,
		Version:    version,
		HasVersion: hasVersion,
		HeaderSpan: headerSpan,
	}
	if hasVersion {
		if identity != "" {
			d.Items = append(d.Items, Header{Identity: identity, Version: version, Span: headerSpan})
		} else {
			d.Items = append(d.Items, Version{})
		}
	}
	if root == nil {
		return d
	}
	for _, k := range root.FieldOrder {
		child := root.Fields[k]
		if child == nil || !child.Present {
			continue
		}
		appendComposedNodeToDoc(d, nil, k, child)
	}
	return d
}

func appendComposedNodeToDoc(doc *Document, parentSec *Section, name string, v *ComposedValue) {
	addItem := func(it Item) {
		if parentSec != nil {
			parentSec.Items = append(parentSec.Items, it)
			if sub, ok := it.(*Section); ok {
				parentSec.Sections = append(parentSec.Sections, sub)
			}
		} else {
			doc.Items = append(doc.Items, it)
			if sub, ok := it.(*Section); ok {
				doc.Sections = append(doc.Sections, sub)
			}
		}
	}

	base := unwrapPointerModel(v.effectiveModel())
	if base == nil {
		return
	}
	switch base.Kind {
	case KindScalar:
		addItem(Entry{
			Key:       name,
			Anonymous: name == "",
			Value:     CloneExpr(v.Scalar),
			Span:      v.Span,
			Origin:    OriginAuthored,
		})
	case KindStruct, KindInterface:
		sec := &Section{
			Name:          name,
			TypeQualifier: v.ConcreteType,
			Brace:         true,
			EmptyBrace:    len(v.FieldOrder) == 0,
			Span:          v.Span,
			Origin:        OriginAuthored,
		}
		for _, k := range v.FieldOrder {
			child := v.Fields[k]
			if child != nil && child.Present {
				appendComposedNodeToDoc(doc, sec, k, child)
			}
		}
		addItem(sec)
	case KindMap:
		sec := &Section{
			Name:       name,
			Brace:      true,
			EmptyBrace: len(v.EntryOrder) == 0,
			Span:       v.Span,
			Origin:     OriginAuthored,
		}
		for _, k := range v.EntryOrder {
			child := v.Entries[k]
			if child != nil && child.Present {
				appendComposedNodeToDoc(doc, sec, k, child)
			}
		}
		addItem(sec)
	case KindSlice:
		sec := &Section{
			Name:       name,
			Brace:      true,
			EmptyBrace: len(v.Elements) == 0,
			Span:       v.Span,
			Origin:     OriginAuthored,
		}
		for _, el := range v.Elements {
			if el != nil && el.Present {
				appendComposedNodeToDoc(doc, sec, "", el)
			}
		}
		addItem(sec)
	}
}

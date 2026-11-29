package gogenconf

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// LayerPriority defines optional layer priorities for document composition.
// When all caller-supplied layers leave Priority and Order at zero, Composition
// preserves exact caller slice order without forced sorting.
type LayerPriority int

const (
	PriorityDefault LayerPriority = 100
	PrioritySystem  LayerPriority = 200
	PriorityUser    LayerPriority = 300
	PriorityCLI     LayerPriority = 400
)

// SourceLayer encapsulates an input document layer to be composed.
type SourceLayer struct {
	Name     string        // e.g. "00-defaults.conf", "10-system.conf", "99-user.conf"
	Layer    string        // optional logical layer identifier; defaults to Name
	Document *Document     // parsed native document AST
	Priority LayerPriority // optional sort priority; 0 preserves caller slice order
	Order    int           // optional sort order within a priority
	Trusted  bool          // whether this layer is caller-certified as trusted
}

func (l SourceLayer) logicalLayer() string {
	if l.Layer != "" {
		return l.Layer
	}
	return l.Name
}

// CompositionWarning describes a warning encountered during composition with lifecycle stage,
// target path, mutation operation, message, and source span.
type CompositionWarning struct {
	Stage     Stage
	Path      string
	Operation string
	Message   string
	Span      Span
}

func (w CompositionWarning) String() string {
	if w.Operation != "" {
		return fmt.Sprintf("[%s] %s %s: %s (at %v)", w.Stage, w.Operation, w.Path, w.Message, w.Span)
	}
	return fmt.Sprintf("[%s] %s: %s (at %v)", w.Stage, w.Path, w.Message, w.Span)
}

// CompositionOptions specifies compatibility constraints, diagnostic sinks,
// and redaction parameters for composition.
type CompositionOptions struct {
	ExpectedIdentity string
	MaxVersion       int
	SensitivePaths   map[string]bool
	Diagnostics      *[]Diagnostic
	OnDiagnostic     func(Diagnostic)
	WarnCollector    func(CompositionWarning)
}

// ComposeResult holds the effective composed document and any nonfatal
// structured diagnostics emitted during composition.
type ComposeResult struct {
	Document    *Document
	Diagnostics []Diagnostic
}

type composeTracker struct {
	opts        CompositionOptions
	diagnostics []Diagnostic
	lastLayer   map[string]string
	lastSpan    map[string]Span
}

func newComposeTracker(opts CompositionOptions) *composeTracker {
	return &composeTracker{
		opts:      opts,
		lastLayer: map[string]string{},
		lastSpan:  map[string]Span{},
	}
}

func (t *composeTracker) emitDiagnostic(d Diagnostic) {
	t.diagnostics = append(t.diagnostics, d)
	if t.opts.Diagnostics != nil {
		*t.opts.Diagnostics = append(*t.opts.Diagnostics, d)
	}
	if t.opts.OnDiagnostic != nil {
		t.opts.OnDiagnostic(d)
	}
}

func (t *composeTracker) record(path, layer string, span Span, completeOverwrite bool) {
	if completeOverwrite && layer != "" {
		if prevLayer, ok := t.lastLayer[path]; ok && prevLayer == layer {
			var superseded []Span
			if prevSpan, hasSpan := t.lastSpan[path]; hasSpan && !prevSpan.IsZero() {
				superseded = []Span{prevSpan}
			}
			msg := fmt.Sprintf("declaration at %s completely supersedes an earlier contribution in layer %q", path, layer)
			t.emitDiagnostic(Diagnostic{
				Severity:        SeverityWarning,
				Code:            CodeSameLayerOverwrite,
				Stage:           StageCompose,
				Path:            path,
				Layer:           layer,
				Span:            span,
				SupersededSpans: superseded,
				Message:         msg,
			})
			if t.opts.WarnCollector != nil {
				t.opts.WarnCollector(CompositionWarning{
					Stage:   StageCompose,
					Path:    path,
					Message: msg,
					Span:    span,
				})
			}
		}
	}
	t.lastLayer[path] = layer
	t.lastSpan[path] = span
}

func (t *composeTracker) clearPrefix(prefix string) {
	dotPrefix := prefix + "."
	for k := range t.lastLayer {
		if k == prefix || strings.HasPrefix(k, dotPrefix) {
			delete(t.lastLayer, k)
			delete(t.lastSpan, k)
		}
	}
}

// Compose combines caller-ordered source layers into an effective document.
// Input source documents are never mutated. Provenance (Span and Source) is
// preserved on effective AST nodes.
func Compose(layers []SourceLayer, opts CompositionOptions) (*Document, error) {
	res, err := ComposeDetailed(layers, opts)
	if err != nil {
		return nil, err
	}
	return res.Document, nil
}

// ComposeDetailed combines source layers into an effective document and also
// returns nonfatal structured diagnostics (such as same-layer overwrites).
func ComposeDetailed(layers []SourceLayer, opts CompositionOptions) (*ComposeResult, error) {
	if len(layers) == 0 {
		return &ComposeResult{
			Document: &Document{
				Identity:   opts.ExpectedIdentity,
				Version:    opts.MaxVersion,
				HasVersion: opts.MaxVersion > 0,
			},
		}, nil
	}

	ordered := orderSourceLayers(layers)

	for _, l := range ordered {
		if l.Document == nil {
			return nil, &ConfigError{
				Stage: StageCompose,
				Err:   fmt.Errorf("layer %q has nil document", l.Name),
			}
		}
		if opts.ExpectedIdentity != "" || opts.MaxVersion > 0 {
			if err := l.Document.CheckCompatibility(opts.ExpectedIdentity, opts.MaxVersion); err != nil {
				return nil, &ConfigError{
					Stage: StageCompose,
					Err:   fmt.Errorf("layer %q compatibility error: %w", l.Name, err),
				}
			}
		}
	}

	first := ordered[0].Document
	effective := &Document{
		Identity:   first.Identity,
		Version:    first.Version,
		HasVersion: first.HasVersion,
		HeaderSpan: first.HeaderSpan,
	}
	tracker := newComposeTracker(opts)

	for _, layer := range ordered {
		if err := applyDocLayer(effective, layer.Document, layer.logicalLayer(), tracker); err != nil {
			return nil, err
		}
	}

	return &ComposeResult{
		Document:    effective,
		Diagnostics: tracker.diagnostics,
	}, nil
}

func orderSourceLayers(layers []SourceLayer) []SourceLayer {
	out := make([]SourceLayer, len(layers))
	copy(out, layers)
	hasPriorityOrOrder := false
	for _, l := range out {
		if l.Priority != 0 || l.Order != 0 {
			hasPriorityOrOrder = true
			break
		}
	}
	if !hasPriorityOrOrder {
		return out
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Priority != out[j].Priority {
			return out[i].Priority < out[j].Priority
		}
		return out[i].Order < out[j].Order
	})
	return out
}

func applyDocLayer(target, source *Document, layerName string, tracker *composeTracker) error {
	if target == nil || source == nil {
		return nil
	}
	if !target.HasVersion && source.HasVersion {
		target.Identity = source.Identity
		target.Version = source.Version
		target.HasVersion = true
		target.HeaderSpan = source.HeaderSpan
	}

	for _, item := range source.Items {
		switch v := item.(type) {
		case Entry:
			if err := applyDocEntryToDoc(target, v, layerName, tracker); err != nil {
				return err
			}
		case *Section:
			if err := applySectionToDoc(target, v, "", layerName, tracker); err != nil {
				return err
			}
		}
	}
	return nil
}

type docContainer struct {
	items       *[]Item
	sections    *[]*Section
	deleteEntry func(string) bool
	deleteSec   func(string) bool
	addSec      func(*Section)
}

func docRootContainer(d *Document) docContainer {
	return docContainer{
		items:       &d.Items,
		sections:    &d.Sections,
		deleteEntry: d.Delete,
		deleteSec:   d.DeleteSection,
		addSec:      d.AddSection,
	}
}

func sectionSubContainer(s *Section) docContainer {
	return docContainer{
		items:       &s.Items,
		sections:    &s.Sections,
		deleteEntry: s.Delete,
		deleteSec:   s.DeleteSection,
		addSec:      s.AddSection,
	}
}

func applyDocEntryToDoc(d *Document, e Entry, layerName string, tracker *composeTracker) error {
	// Anonymous list/map item directly on a container.
	if e.Anonymous {
		return &ConfigError{
			Stage:  StageCompose,
			Source: e.Span,
			Err:    fmt.Errorf("anonymous entry cannot be applied at document root"),
		}
	}
	return applyPathEntry(docRootContainer(d), e, "", layerName, tracker)
}

func applyPathEntry(root docContainer, e Entry, basePath, layerName string, tracker *composeTracker) error {
	pathSegs := e.Path
	if len(pathSegs) == 0 {
		ps := PathSegment{
			TypeQualifier: e.TypeQualifier,
			Name:          e.Key,
			Predicates:    e.Predicates,
			Mutation:      e.Mutation,
			Span:          e.Span,
		}
		pathSegs = []PathSegment{ps}
	}

	curr := root
	currPath := basePath
	for i := 0; i < len(pathSegs)-1; i++ {
		seg := pathSegs[i]
		currPath = joinComposePath(currPath, seg.Name)
		sub := findSectionByName(*curr.sections, seg.Name)
		if sub == nil {
			leaf := pathSegs[len(pathSegs)-1]
			if leaf.Mutation.IsStarred() {
				return nil
			}
			if leaf.Mutation == MutationReplace || leaf.Mutation == MutationMutate || leaf.Mutation.IsDelete() || (leaf.Mutation.IsUpsert() && len(leaf.Predicates) > 0) {
				return &ConfigError{
					Stage:  StageCompose,
					Path:   currPath,
					Source: e.Span,
					Err:    fmt.Errorf("target path %q does not exist for %s", currPath, leaf.Mutation),
				}
			}
			sub = &Section{
				Name:          seg.Name,
				TypeQualifier: seg.TypeQualifier,
				Brace:         true,
				Span:          seg.Span,
				Origin:        OriginAuthored,
			}
			curr.addSec(sub)
			tracker.record(currPath, layerName, seg.Span, false)
		} else if seg.TypeQualifier != "" && sub.TypeQualifier != "" && sub.TypeQualifier != seg.TypeQualifier {
			return &ConfigError{
				Stage:  StageCompose,
				Path:   currPath,
				Source: seg.Span,
				Err:    fmt.Errorf("type qualifier %q conflicts with existing implementation %q", seg.TypeQualifier, sub.TypeQualifier),
			}
		} else if seg.TypeQualifier != "" && sub.TypeQualifier == "" {
			sub.TypeQualifier = seg.TypeQualifier
		}
		curr = sectionSubContainer(sub)
	}

	leaf := pathSegs[len(pathSegs)-1]
	leafPath := joinComposePath(currPath, leaf.Name)
	leafEntry := Entry{
		Key:           leaf.Name,
		TypeQualifier: leaf.TypeQualifier,
		Predicates:    leaf.Predicates,
		Mutation:      leaf.Mutation,
		Value:         e.Value,
		Bodyless:      e.Bodyless,
		Span:          e.Span,
		Origin:        OriginAuthored,
	}
	return applyTerminalEntry(curr, leafEntry, leafPath, layerName, tracker)
}

func applyTerminalEntry(curr docContainer, e Entry, path, layerName string, tracker *composeTracker) error {
	// Keyed guard & query predicate evaluation on matching sections/entries in curr.
	if len(e.Predicates) > 0 {
		return applyGuardedTerminalEntry(curr, e, path, layerName, tracker)
	}

	switch e.Mutation {
	case MutationDelete:
		delE := curr.deleteEntry(e.Key)
		delS := curr.deleteSec(e.Key)
		if !delE && !delS {
			return &ConfigError{
				Stage:  StageCompose,
				Path:   path,
				Source: e.Span,
				Err:    fmt.Errorf("deletion target %q does not exist", path),
			}
		}
		tracker.record(path, layerName, e.Span, true)
		tracker.clearPrefix(path)
		return nil

	case MutationDeleteAll:
		if curr.deleteEntry(e.Key) || curr.deleteSec(e.Key) {
			tracker.record(path, layerName, e.Span, true)
			tracker.clearPrefix(path)
		}
		return nil

	case MutationReplace:
		idx := findEntryIndex(*curr.items, e.Key)
		sec := findSectionByName(*curr.sections, e.Key)
		if idx < 0 && sec == nil {
			return &ConfigError{
				Stage:  StageCompose,
				Path:   path,
				Source: e.Span,
				Err:    fmt.Errorf("replacement target %q does not exist", path),
			}
		}
		if sec != nil {
			curr.deleteSec(e.Key)
		}
		setOrReplaceComposeItem(curr.items, Entry{
			Key:           e.Key,
			TypeQualifier: e.TypeQualifier,
			Value:         CloneExpr(e.Value),
			Span:          e.Span,
			Origin:        OriginAuthored,
		})
		tracker.record(path, layerName, e.Span, true)
		return nil

	case MutationReplaceAll:
		idx := findEntryIndex(*curr.items, e.Key)
		sec := findSectionByName(*curr.sections, e.Key)
		if idx < 0 && sec == nil {
			return nil
		}
		if sec != nil {
			curr.deleteSec(e.Key)
		}
		setOrReplaceComposeItem(curr.items, Entry{
			Key:           e.Key,
			TypeQualifier: e.TypeQualifier,
			Value:         CloneExpr(e.Value),
			Span:          e.Span,
			Origin:        OriginAuthored,
		})
		tracker.record(path, layerName, e.Span, true)
		return nil

	case MutationUpsertReplace:
		if findSectionByName(*curr.sections, e.Key) != nil {
			curr.deleteSec(e.Key)
		}
		existed := findEntryIndex(*curr.items, e.Key) >= 0
		setOrReplaceComposeItem(curr.items, Entry{
			Key:           e.Key,
			TypeQualifier: e.TypeQualifier,
			Value:         CloneExpr(e.Value),
			Span:          e.Span,
			Origin:        OriginAuthored,
		})
		tracker.record(path, layerName, e.Span, existed)
		return nil

	case MutationMutate:
		idx := findEntryIndex(*curr.items, e.Key)
		if idx < 0 {
			return &ConfigError{
				Stage:  StageCompose,
				Path:   path,
				Source: e.Span,
				Err:    fmt.Errorf("modification target %q does not exist", path),
			}
		}
		oldEntry := (*curr.items)[idx].(Entry)
		mutated := mutateEntryExpr(oldEntry.Value, e.Value, e.Span)
		(*curr.items)[idx] = Entry{
			Key:    e.Key,
			Value:  mutated,
			Span:   e.Span,
			Origin: OriginAuthored,
		}
		_, isMap := mutated.(Map)
		tracker.record(path, layerName, e.Span, !isMap)
		return nil

	case MutationMutateAll:
		idx := findEntryIndex(*curr.items, e.Key)
		if idx < 0 {
			return nil
		}
		oldEntry := (*curr.items)[idx].(Entry)
		mutated := mutateEntryExpr(oldEntry.Value, e.Value, e.Span)
		(*curr.items)[idx] = Entry{
			Key:    e.Key,
			Value:  mutated,
			Span:   e.Span,
			Origin: OriginAuthored,
		}
		_, isMap := mutated.(Map)
		tracker.record(path, layerName, e.Span, !isMap)
		return nil

	case MutationUpsertMutate:
		idx := findEntryIndex(*curr.items, e.Key)
		if idx >= 0 {
			oldEntry := (*curr.items)[idx].(Entry)
			mutated := mutateEntryExpr(oldEntry.Value, e.Value, e.Span)
			(*curr.items)[idx] = Entry{
				Key:    e.Key,
				Value:  mutated,
				Span:   e.Span,
				Origin: OriginAuthored,
			}
			_, isMap := mutated.(Map)
			tracker.record(path, layerName, e.Span, !isMap)
			return nil
		}
		*curr.items = append(*curr.items, Entry{
			Key:           e.Key,
			TypeQualifier: e.TypeQualifier,
			Value:         CloneExpr(e.Value),
			Span:          e.Span,
			Origin:        OriginAuthored,
		})
		tracker.record(path, layerName, e.Span, false)
		return nil

	case MutationAdd:
		if idx := findEntryIndex(*curr.items, e.Key); idx >= 0 {
			oldEntry := (*curr.items)[idx].(Entry)
			oldList, isList := oldEntry.Value.(List)
			if !isList {
				return &ConfigError{
					Stage:  StageCompose,
					Path:   path,
					Source: e.Span,
					Err:    fmt.Errorf("cannot insert duplicate key %q with [+]", path),
				}
			}
			if _, isBatch := e.Value.(List); isBatch {
				return &ConfigError{
					Stage:  StageCompose,
					Path:   path,
					Source: e.Span,
					Err:    fmt.Errorf("batch insertion is not supported for [+]; insert one element per operation"),
				}
			}
			out := List{
				Items:  make([]Expr, 0, len(oldList.Items)+1),
				Span:   e.Span,
				Origin: OriginAuthored,
			}
			for _, it := range oldList.Items {
				out.Items = append(out.Items, CloneExpr(it))
			}
			out.Items = append(out.Items, CloneExpr(e.Value))
			(*curr.items)[idx] = Entry{
				Key:    e.Key,
				Value:  out,
				Span:   e.Span,
				Origin: OriginAuthored,
			}
			tracker.record(path, layerName, e.Span, false)
			return nil
		}
		if findSectionByName(*curr.sections, e.Key) != nil {
			return &ConfigError{
				Stage:  StageCompose,
				Path:   path,
				Source: e.Span,
				Err:    fmt.Errorf("cannot insert duplicate section %q with [+]", path),
			}
		}
		*curr.items = append(*curr.items, Entry{
			Key:           e.Key,
			TypeQualifier: e.TypeQualifier,
			Value:         CloneExpr(e.Value),
			Span:          e.Span,
			Origin:        OriginAuthored,
		})
		tracker.record(path, layerName, e.Span, false)
		return nil

	case MutationNone:
		if e.Value == nil && e.Bodyless {
			return applyTerminalEntry(curr, Entry{Key: e.Key, Mutation: MutationDelete, Bodyless: true, Span: e.Span}, path, layerName, tracker)
		}
		if idx := findEntryIndex(*curr.items, e.Key); idx >= 0 {
			oldEntry := (*curr.items)[idx].(Entry)
			oldMap, oldIsMap := oldEntry.Value.(Map)
			newMap, newIsMap := e.Value.(Map)
			if oldIsMap && newIsMap {
				merged, overwrittenKeys := mergeComposeMaps(oldMap, newMap)
				(*curr.items)[idx] = Entry{
					Key:    e.Key,
					Value:  merged,
					Span:   e.Span,
					Origin: OriginAuthored,
				}
				for _, k := range overwrittenKeys {
					tracker.record(joinComposePath(path, k), layerName, e.Span, true)
				}
				tracker.record(path, layerName, e.Span, false)
				return nil
			}
			(*curr.items)[idx] = Entry{
				Key:    e.Key,
				Value:  CloneExpr(e.Value),
				Span:   e.Span,
				Origin: OriginAuthored,
			}
			tracker.record(path, layerName, e.Span, true)
			return nil
		}
		if sec := findSectionByName(*curr.sections, e.Key); sec != nil {
			curr.deleteSec(e.Key)
			*curr.items = append(*curr.items, Entry{
				Key:    e.Key,
				Value:  CloneExpr(e.Value),
				Span:   e.Span,
				Origin: OriginAuthored,
			})
			tracker.record(path, layerName, e.Span, true)
			return nil
		}
		*curr.items = append(*curr.items, Entry{
			Key:           e.Key,
			TypeQualifier: e.TypeQualifier,
			Value:         CloneExpr(e.Value),
			Span:          e.Span,
			Origin:        OriginAuthored,
		})
		tracker.record(path, layerName, e.Span, false)
		return nil
	}
	return nil
}

func applyGuardedTerminalEntry(curr docContainer, e Entry, path, layerName string, tracker *composeTracker) error {
	if e.Mutation == MutationAdd {
		return &ConfigError{
			Stage:  StageCompose,
			Path:   path,
			Source: e.Span,
			Err:    fmt.Errorf("insertion operator [+] does not accept query predicates"),
		}
	}
	if sec := findSectionByName(*curr.sections, e.Key); sec != nil {
		if !matchASTSectionPredicates(sec, e.Predicates) {
			return &ConfigError{
				Stage:  StageCompose,
				Path:   path,
				Source: e.Span,
				Err:    fmt.Errorf("keyed guard predicate failed on existing target %q", path),
			}
		}
		switch e.Mutation {
		case MutationDelete, MutationDeleteAll:
			curr.deleteSec(e.Key)
			tracker.record(path, layerName, e.Span, true)
			tracker.clearPrefix(path)
			return nil
		case MutationReplace, MutationReplaceAll, MutationUpsertReplace:
			curr.deleteSec(e.Key)
			setOrReplaceComposeItem(curr.items, Entry{
				Key:    e.Key,
				Value:  CloneExpr(e.Value),
				Span:   e.Span,
				Origin: OriginAuthored,
			})
			tracker.record(path, layerName, e.Span, true)
			return nil
		}
	}
	if idx := findEntryIndex(*curr.items, e.Key); idx >= 0 {
		oldEntry := (*curr.items)[idx].(Entry)
		if list, ok := oldEntry.Value.(List); ok {
			var matchedIdx []int
			for i, item := range list.Items {
				if matchASTExprPredicates(item, e.Predicates) {
					matchedIdx = append(matchedIdx, i)
				}
			}
			if len(matchedIdx) == 0 {
				if e.Mutation.IsStarred() {
					return nil
				}
				return &ConfigError{
					Stage:  StageCompose,
					Path:   path,
					Source: e.Span,
					Err:    fmt.Errorf("query on %q matched 0 elements for %s", path, e.Mutation),
				}
			}
			if !e.Mutation.IsStarred() && len(matchedIdx) > 1 {
				return &ConfigError{
					Stage:  StageCompose,
					Path:   path,
					Source: e.Span,
					Err:    fmt.Errorf("query on %q matched %d elements; strict %s requires exactly 1 match", path, len(matchedIdx), e.Mutation),
				}
			}
			if e.Mutation.IsDelete() {
				keep := make([]Expr, 0, len(list.Items)-len(matchedIdx))
				matchSet := map[int]bool{}
				for _, mi := range matchedIdx {
					matchSet[mi] = true
				}
				for i, item := range list.Items {
					if !matchSet[i] {
						keep = append(keep, item)
					}
				}
				list.Items = keep
				(*curr.items)[idx] = Entry{Key: e.Key, Value: list, Span: e.Span, Origin: OriginAuthored}
				tracker.record(path, layerName, e.Span, true)
				return nil
			}
			for _, mi := range matchedIdx {
				list.Items[mi] = CloneExpr(e.Value)
			}
			(*curr.items)[idx] = Entry{Key: e.Key, Value: list, Span: e.Span, Origin: OriginAuthored}
			tracker.record(path, layerName, e.Span, true)
			return nil
		}
	}
	// Keyed guard where named key is absent.
	if e.Mutation.IsStarred() {
		return nil
	}
	if e.Mutation.IsUpsert() {
		return &ConfigError{
			Stage:  StageCompose,
			Path:   path,
			Source: e.Span,
			Err:    fmt.Errorf("guarded creation for absent target %q is not defined", path),
		}
	}
	return &ConfigError{
		Stage:  StageCompose,
		Path:   path,
		Source: e.Span,
		Err:    fmt.Errorf("target %q does not exist for %s", path, e.Mutation),
	}
}

func applySectionToDoc(d *Document, sec *Section, basePath, layerName string, tracker *composeTracker) error {
	return applySectionToContainer(docRootContainer(d), sec, basePath, layerName, tracker)
}

func applySectionToContainer(curr docContainer, sec *Section, basePath, layerName string, tracker *composeTracker) error {
	// Anonymous element inside a slice block (no Name).
	if sec.Name == "" {
		sub := sec.Clone()
		*curr.sections = append(*curr.sections, sub)
		*curr.items = append(*curr.items, sub)
		return nil
	}

	path := joinComposePath(basePath, sec.Name)

	// Guarded / queried section operation.
	if len(sec.Predicates) > 0 {
		existing := findSectionByName(*curr.sections, sec.Name)
		if existing != nil {
			// Check whether existing section holds anonymous slice children vs named key.
			if isASTSliceSection(existing) {
				return applyASTSliceSectionQuery(existing, sec, path, layerName, tracker)
			}
			if !matchASTSectionPredicates(existing, sec.Predicates) {
				return &ConfigError{
					Stage:  StageCompose,
					Path:   path,
					Source: sec.Span,
					Err:    fmt.Errorf("keyed guard predicate failed on existing target %q", path),
				}
			}
			return mutateMatchedSection(curr, existing, sec, path, layerName, tracker)
		}
		if sec.Mutation.IsStarred() {
			return nil
		}
		if sec.Mutation.IsUpsert() {
			return &ConfigError{
				Stage:  StageCompose,
				Path:   path,
				Source: sec.Span,
				Err:    fmt.Errorf("guarded creation for absent target %q is not defined", path),
			}
		}
		return &ConfigError{
			Stage:  StageCompose,
			Path:   path,
			Source: sec.Span,
			Err:    fmt.Errorf("target section %q does not exist for %s", path, sec.Mutation),
		}
	}

	existing := findSectionByName(*curr.sections, sec.Name)
	switch sec.Mutation {
	case MutationDelete:
		if existing == nil {
			return &ConfigError{
				Stage:  StageCompose,
				Path:   path,
				Source: sec.Span,
				Err:    fmt.Errorf("deletion target section %q does not exist", path),
			}
		}
		curr.deleteSec(sec.Name)
		tracker.record(path, layerName, sec.Span, true)
		tracker.clearPrefix(path)
		return nil

	case MutationDeleteAll:
		if existing != nil {
			curr.deleteSec(sec.Name)
			tracker.record(path, layerName, sec.Span, true)
			tracker.clearPrefix(path)
		}
		return nil

	case MutationReplace:
		if existing == nil {
			return &ConfigError{
				Stage:  StageCompose,
				Path:   path,
				Source: sec.Span,
				Err:    fmt.Errorf("replacement target section %q does not exist", path),
			}
		}
		return mutateMatchedSection(curr, existing, sec, path, layerName, tracker)

	case MutationReplaceAll:
		if existing == nil {
			return nil
		}
		return mutateMatchedSection(curr, existing, sec, path, layerName, tracker)

	case MutationMutate:
		if existing == nil {
			return &ConfigError{
				Stage:  StageCompose,
				Path:   path,
				Source: sec.Span,
				Err:    fmt.Errorf("modification target section %q does not exist", path),
			}
		}
		return mutateMatchedSection(curr, existing, sec, path, layerName, tracker)

	case MutationMutateAll:
		if existing == nil {
			return nil
		}
		return mutateMatchedSection(curr, existing, sec, path, layerName, tracker)

	case MutationAdd:
		if existing != nil {
			// Single anonymous block item appended to an existing slice block (jobs[+] { ... }).
			if isASTSliceSection(existing) {
				if isASTSliceSection(sec) {
					return &ConfigError{
						Stage:  StageCompose,
						Path:   path,
						Source: sec.Span,
						Err:    fmt.Errorf("batch insertion is not supported for [+]; insert one element per operation"),
					}
				}
				elem := sec.Clone()
				elem.Name = ""
				elem.Mutation = MutationNone
				existing.AddSection(elem)
				tracker.record(path, layerName, sec.Span, false)
				return nil
			}
			return &ConfigError{
				Stage:  StageCompose,
				Path:   path,
				Source: sec.Span,
				Err:    fmt.Errorf("cannot insert duplicate section %q with [+]", path),
			}
		}
		cloned := sec.Clone()
		cloned.Mutation = MutationNone
		curr.addSec(cloned)
		tracker.record(path, layerName, sec.Span, false)
		return nil

	case MutationUpsertReplace:
		if existing != nil {
			return mutateMatchedSection(curr, existing, sec, path, layerName, tracker)
		}
		cloned := sec.Clone()
		cloned.Mutation = MutationNone
		curr.addSec(cloned)
		tracker.record(path, layerName, sec.Span, false)
		return nil

	case MutationUpsertMutate:
		if existing != nil {
			return mutateMatchedSection(curr, existing, sec, path, layerName, tracker)
		}
		cloned := sec.Clone()
		cloned.Mutation = MutationNone
		curr.addSec(cloned)
		tracker.record(path, layerName, sec.Span, false)
		return nil

	case MutationNone:
		if existing == nil {
			if isASTSliceSection(sec) || sec.EmptyBrace {
				cloned := sec.Clone()
				curr.addSec(cloned)
				tracker.record(path, layerName, sec.Span, false)
				return nil
			}
			shell := &Section{
				Name:          sec.Name,
				TypeQualifier: sec.TypeQualifier,
				Quoted:        sec.Quoted,
				Brace:         sec.Brace,
				EmptyBrace:    sec.EmptyBrace,
				Span:          sec.Span,
				Origin:        sec.Origin,
			}
			curr.addSec(shell)
			tracker.record(path, layerName, sec.Span, false)
			for _, item := range sec.Items {
				switch v := item.(type) {
				case Entry:
					if err := applyPathEntry(sectionSubContainer(shell), v, path, layerName, tracker); err != nil {
						return err
					}
				case *Section:
					if err := applySectionToContainer(sectionSubContainer(shell), v, path, layerName, tracker); err != nil {
						return err
					}
				default:
					shell.Items = append(shell.Items, item)
				}
			}
			return nil
		}
		if existing.TypeQualifier != "" && sec.TypeQualifier != "" && existing.TypeQualifier != sec.TypeQualifier {
			return &ConfigError{
				Stage:  StageCompose,
				Path:   path,
				Source: sec.Span,
				Err:    fmt.Errorf("cannot implicitly switch implementation from %q to %q; use [=] replacement", existing.TypeQualifier, sec.TypeQualifier),
			}
		}
		if sec.TypeQualifier != "" {
			existing.TypeQualifier = sec.TypeQualifier
		}
		// Slice section with anonymous children replaces the entire slice cleanly.
		if isASTSliceSection(sec) || sec.EmptyBrace {
			if isASTSliceSection(existing) || existing.EmptyBrace {
				existing.Items = nil
				existing.Sections = nil
				existing.EmptyBrace = sec.EmptyBrace
				for _, item := range sec.Items {
					if childSec, ok := item.(*Section); ok {
						existing.AddSection(childSec.Clone())
					} else if childEnt, ok := item.(Entry); ok {
						existing.Items = append(existing.Items, cloneEntry(childEnt))
					}
				}
				tracker.record(path, layerName, sec.Span, true)
				return nil
			}
		}
		for _, item := range sec.Items {
			switch v := item.(type) {
			case Entry:
				if err := applyPathEntry(sectionSubContainer(existing), v, path, layerName, tracker); err != nil {
					return err
				}
			case *Section:
				if err := applySectionToContainer(sectionSubContainer(existing), v, path, layerName, tracker); err != nil {
					return err
				}
			}
		}
		return nil
	}
	return nil
}

func mutateMatchedSection(curr docContainer, existing, sec *Section, path, layerName string, tracker *composeTracker) error {
	if sec.Mutation.IsDelete() {
		curr.deleteSec(sec.Name)
		tracker.record(path, layerName, sec.Span, true)
		tracker.clearPrefix(path)
		return nil
	}
	if sec.Mutation == MutationReplace || sec.Mutation == MutationReplaceAll || sec.Mutation == MutationUpsertReplace {
		curr.deleteSec(sec.Name)
		cloned := sec.Clone()
		cloned.Mutation = MutationNone
		curr.addSec(cloned)
		tracker.clearPrefix(path)
		tracker.record(path, layerName, sec.Span, true)
		return nil
	}
	if existing.TypeQualifier != "" && sec.TypeQualifier != "" && existing.TypeQualifier != sec.TypeQualifier {
		return &ConfigError{
			Stage:  StageCompose,
			Path:   path,
			Source: sec.Span,
			Err:    fmt.Errorf("type qualifier %q does not match existing %q", sec.TypeQualifier, existing.TypeQualifier),
		}
	}
	if sec.TypeQualifier != "" {
		existing.TypeQualifier = sec.TypeQualifier
	}
	for _, item := range sec.Items {
		switch v := item.(type) {
		case Entry:
			if err := applyPathEntry(sectionSubContainer(existing), v, path, layerName, tracker); err != nil {
				return err
			}
		case *Section:
			if err := applySectionToContainer(sectionSubContainer(existing), v, path, layerName, tracker); err != nil {
				return err
			}
		}
	}
	return nil
}

func isASTSliceSection(sec *Section) bool {
	if sec == nil {
		return false
	}
	for _, it := range sec.Items {
		switch v := it.(type) {
		case Entry:
			if v.Anonymous {
				return true
			}
		case *Section:
			if v.Name == "" {
				return true
			}
		}
	}
	return false
}

func applyASTSliceSectionQuery(targetSec, opSec *Section, path, layerName string, tracker *composeTracker) error {
	if opSec.Mutation == MutationAdd {
		return &ConfigError{
			Stage:  StageCompose,
			Path:   path,
			Source: opSec.Span,
			Err:    fmt.Errorf("insertion operator [+] does not accept query predicates"),
		}
	}
	var matchedIndices []int
	for i, it := range targetSec.Items {
		switch v := it.(type) {
		case *Section:
			if v.Name == "" && matchASTSectionPredicates(v, opSec.Predicates) {
				matchedIndices = append(matchedIndices, i)
			}
		case Entry:
			if v.Anonymous && matchASTExprPredicates(v.Value, opSec.Predicates) {
				matchedIndices = append(matchedIndices, i)
			}
		}
	}
	if len(matchedIndices) == 0 {
		if opSec.Mutation.IsStarred() {
			return nil
		}
		return &ConfigError{
			Stage:  StageCompose,
			Path:   path,
			Source: opSec.Span,
			Err:    fmt.Errorf("query on %q matched 0 elements for %s", path, opSec.Mutation),
		}
	}
	if !opSec.Mutation.IsStarred() && len(matchedIndices) > 1 {
		return &ConfigError{
			Stage:  StageCompose,
			Path:   path,
			Source: opSec.Span,
			Err:    fmt.Errorf("query on %q matched %d elements; strict %s requires 1 match", path, len(matchedIndices), opSec.Mutation),
		}
	}
	if opSec.Mutation.IsDelete() {
		matchSet := map[int]bool{}
		for _, idx := range matchedIndices {
			matchSet[idx] = true
		}
		var newItems []Item
		var newSecs []*Section
		for i, it := range targetSec.Items {
			if matchSet[i] {
				continue
			}
			newItems = append(newItems, it)
			if s, ok := it.(*Section); ok {
				newSecs = append(newSecs, s)
			}
		}
		targetSec.Items = newItems
		targetSec.Sections = newSecs
		tracker.record(path, layerName, opSec.Span, true)
		return nil
	}
	for _, idx := range matchedIndices {
		it := targetSec.Items[idx]
		if sub, ok := it.(*Section); ok {
			if opSec.Mutation == MutationReplace || opSec.Mutation == MutationReplaceAll {
				repl := opSec.Clone()
				repl.Name = ""
				repl.Mutation = MutationNone
				repl.Predicates = nil
				targetSec.Items[idx] = repl
			} else {
				for _, item := range opSec.Items {
					if ent, ok := item.(Entry); ok {
						if err := applyPathEntry(sectionSubContainer(sub), ent, path, layerName, tracker); err != nil {
							return err
						}
					} else if child, ok := item.(*Section); ok {
						if err := applySectionToContainer(sectionSubContainer(sub), child, path, layerName, tracker); err != nil {
							return err
						}
					}
				}
			}
		}
	}
	return nil
}

func matchASTSectionPredicates(sec *Section, preds []Predicate) bool {
	for _, p := range preds {
		if !matchASTSectionPredicate(sec, p) {
			return false
		}
	}
	return true
}

func matchASTSectionPredicate(sec *Section, p Predicate) bool {
	switch v := p.(type) {
	case AndPredicate:
		return matchASTSectionPredicates(sec, v.Items)
	case OrPredicate:
		for _, item := range v.Items {
			if matchASTSectionPredicate(sec, item) {
				return true
			}
		}
		return false
	case NotPredicate:
		return !matchASTSectionPredicate(sec, v.Inner)
	case FieldPredicate:
		return matchASTSectionSteps(sec, v.Steps, v.Value)
	default:
		return false
	}
}

func matchASTSectionSteps(sec *Section, steps []PredicateStep, want Expr) bool {
	if len(steps) == 0 || sec == nil {
		return false
	}
	step := steps[0]
	if len(steps) == 1 && len(step.Predicates) == 0 {
		val := sec.Value(step.Field)
		return exprValuesEqual(val, want)
	}
	// Descend into child section matching step.Field.
	if sub := sec.Section(step.Field); sub != nil {
		if len(step.Predicates) > 0 {
			if isASTSliceSection(sub) {
				for _, it := range sub.Items {
					if elem, ok := it.(*Section); ok && elem.Name == "" {
						if !matchASTSectionPredicates(elem, step.Predicates) {
							continue
						}
						if len(steps) == 1 {
							return true
						}
						if matchASTSectionSteps(elem, steps[1:], want) {
							return true
						}
					}
				}
				return false
			}
			if !matchASTSectionPredicates(sub, step.Predicates) {
				return false
			}
		}
		return matchASTSectionSteps(sub, steps[1:], want)
	}
	// Check inline list entry for slice element steps.
	if entVal := sec.Value(step.Field); entVal != nil {
		if list, ok := entVal.(List); ok && len(step.Predicates) > 0 {
			for _, item := range list.Items {
				if matchASTExprPredicates(item, step.Predicates) {
					if len(steps) == 1 {
						return true
					}
					if matchASTExprSteps(item, steps[1:], want) {
						return true
					}
				}
			}
		}
	}
	return false
}

func matchASTExprPredicates(e Expr, preds []Predicate) bool {
	for _, p := range preds {
		if !matchASTExprPredicate(e, p) {
			return false
		}
	}
	return true
}

func matchASTExprPredicate(e Expr, p Predicate) bool {
	switch v := p.(type) {
	case SelfValuePredicate:
		return exprValuesEqual(e, v.Value)
	case AndPredicate:
		return matchASTExprPredicates(e, v.Items)
	case OrPredicate:
		for _, item := range v.Items {
			if matchASTExprPredicate(e, item) {
				return true
			}
		}
		return false
	case NotPredicate:
		return !matchASTExprPredicate(e, v.Inner)
	case FieldPredicate:
		return matchASTExprSteps(e, v.Steps, v.Value)
	default:
		return false
	}
}

func matchASTExprSteps(e Expr, steps []PredicateStep, want Expr) bool {
	if len(steps) == 0 {
		return exprValuesEqual(e, want)
	}
	mp, ok := e.(Map)
	if !ok {
		return false
	}
	step := steps[0]
	for _, en := range mp.Entries {
		if en.Key == step.Field {
			if len(step.Predicates) > 0 && !matchASTExprPredicates(en.Value, step.Predicates) {
				continue
			}
			if len(steps) == 1 {
				return exprValuesEqual(en.Value, want)
			}
			return matchASTExprSteps(en.Value, steps[1:], want)
		}
	}
	return false
}

func exprValuesEqual(a, b Expr) bool {
	la, oka := a.(Literal)
	lb, okb := b.(Literal)
	if !oka || !okb {
		return false
	}
	if la.Value == lb.Value {
		return true
	}
	if ba, err1 := strconv.ParseBool(la.Value); err1 == nil {
		if bb, err2 := strconv.ParseBool(lb.Value); err2 == nil {
			return ba == bb
		}
	}
	if ia, err1 := strconv.ParseInt(la.Value, 10, 64); err1 == nil {
		if ib, err2 := strconv.ParseInt(lb.Value, 10, 64); err2 == nil {
			return ia == ib
		}
	}
	return false
}

func joinComposePath(parent, child string) string {
	if parent == "" {
		return child
	}
	if child == "" {
		return parent
	}
	return parent + "." + child
}

func findSectionByName(sections []*Section, name string) *Section {
	for _, s := range sections {
		if s.Name == name {
			return s
		}
	}
	return nil
}

func findEntryIndex(items []Item, key string) int {
	for i, it := range items {
		if e, ok := it.(Entry); ok && !e.Anonymous && e.Key == key {
			return i
		}
	}
	return -1
}

func setOrReplaceComposeItem(items *[]Item, entry Entry) {
	if idx := findEntryIndex(*items, entry.Key); idx >= 0 {
		(*items)[idx] = entry
	} else {
		*items = append(*items, entry)
	}
}

func mutateEntryExpr(base, override Expr, span Span) Expr {
	if base == nil {
		return CloneExpr(override)
	}
	if override == nil {
		return CloneExpr(base)
	}
	baseMap, baseIsMap := base.(Map)
	overrideMap, overrideIsMap := override.(Map)
	if baseIsMap && overrideIsMap {
		merged, _ := mergeComposeMaps(baseMap, overrideMap)
		return merged
	}
	return CloneExpr(override)
}

func mergeComposeMaps(base, override Map) (Map, []string) {
	out := Map{
		Span:   override.Span,
		Origin: OriginAuthored,
	}
	keyIdx := map[string]int{}
	var overwritten []string

	for _, en := range base.Entries {
		out.Entries = append(out.Entries, MapEntry{
			Key:     en.Key,
			Value:   CloneExpr(en.Value),
			KeySpan: en.KeySpan,
			Span:    en.Span,
			Origin:  en.Origin,
		})
		keyIdx[en.Key] = len(out.Entries) - 1
	}

	for _, en := range override.Entries {
		if idx, exists := keyIdx[en.Key]; exists {
			overwritten = append(overwritten, en.Key)
			out.Entries[idx] = MapEntry{
				Key:     en.Key,
				Value:   CloneExpr(en.Value),
				KeySpan: en.KeySpan,
				Span:    en.Span,
				Origin:  en.Origin,
			}
		} else {
			out.Entries = append(out.Entries, MapEntry{
				Key:     en.Key,
				Value:   CloneExpr(en.Value),
				KeySpan: en.KeySpan,
				Span:    en.Span,
				Origin:  en.Origin,
			})
			keyIdx[en.Key] = len(out.Entries) - 1
		}
	}

	return out, overwritten
}

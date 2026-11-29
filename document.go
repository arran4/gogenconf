package gogenconf

import (
	"fmt"
	"strings"
)

// CommentKind records ownership rather than inferring it from prose.
type CommentKind uint8

const (
	UserComment CommentKind = iota
	DocumentationComment
)

// Origin distinguishes where a configuration node or value originated.
type Origin uint8

const (
	OriginAuthored Origin = iota
	OriginDefaulted
	OriginEnriched
	OriginMigrated
)

func (o Origin) String() string {
	switch o {
	case OriginAuthored:
		return "authored"
	case OriginDefaulted:
		return "defaulted"
	case OriginEnriched:
		return "enriched"
	case OriginMigrated:
		return "migrated"
	default:
		return "unknown"
	}
}

// Span records source text position.
type Span struct {
	Source string // file path, fragment name, or input descriptor
	Line   int    // 1-indexed line
	Column int    // 1-indexed column
	Offset int    // byte offset from start
}

func (s Span) String() string {
	if s.Source != "" {
		if s.Line > 0 && s.Column > 0 {
			return fmt.Sprintf("%s:%d:%d", s.Source, s.Line, s.Column)
		}
		if s.Line > 0 {
			return fmt.Sprintf("%s:%d", s.Source, s.Line)
		}
		return s.Source
	}
	if s.Line > 0 && s.Column > 0 {
		return fmt.Sprintf("line %d:%d", s.Line, s.Column)
	}
	if s.Line > 0 {
		return fmt.Sprintf("line %d", s.Line)
	}
	return ""
}

func (s Span) IsZero() bool {
	return s.Source == "" && s.Line == 0 && s.Column == 0 && s.Offset == 0
}

type Stage string

const (
	StageParse    Stage = "parse"
	StageCompose  Stage = "compose"
	StageMigrate  Stage = "migrate"
	StageResolve  Stage = "resolve"
	StageConvert  Stage = "convert"
	StageSanitize Stage = "sanitize"
	StageValidate Stage = "validate"
	StageBind     Stage = "bind"
)

// DiagnosticSeverity classifies nonfatal configuration diagnostics.
type DiagnosticSeverity string

const (
	SeverityWarning DiagnosticSeverity = "warning"
	SeverityInfo    DiagnosticSeverity = "info"
)

// DiagnosticCode identifies machine-inspectable nonfatal diagnostics.
type DiagnosticCode string

const (
	CodeSameLayerOverwrite DiagnosticCode = "same_layer_overwrite"
)

// Diagnostic represents a structured, nonfatal configuration diagnostic
// (such as a same-layer complete overwrite warning), kept separate from fatal
// *ConfigError results. Sensitive values must never be included in Message.
type Diagnostic struct {
	Severity        DiagnosticSeverity
	Code            DiagnosticCode
	Stage           Stage
	Path            string
	Layer           string
	Span            Span   // primary (superseding) source span
	SupersededSpans []Span // earlier superseded source span(s)
	Message         string
}

func (d Diagnostic) String() string {
	var parts []string
	if d.Severity != "" {
		parts = append(parts, string(d.Severity))
	}
	if d.Code != "" {
		parts = append(parts, string(d.Code))
	}
	if d.Stage != "" {
		parts = append(parts, string(d.Stage))
	}
	if d.Layer != "" {
		parts = append(parts, "layer="+d.Layer)
	}
	if d.Path != "" {
		parts = append(parts, d.Path)
	}
	if !d.Span.IsZero() {
		parts = append(parts, d.Span.String())
	}
	header := strings.Join(parts, " ")
	if header == "" {
		header = "diagnostic"
	}
	var sup []string
	for _, s := range d.SupersededSpans {
		if !s.IsZero() {
			sup = append(sup, s.String())
		}
	}
	msg := d.Message
	if len(sup) > 0 {
		if msg != "" {
			msg = fmt.Sprintf("%s (superseded: %s)", msg, strings.Join(sup, ", "))
		} else {
			msg = fmt.Sprintf("superseded: %s", strings.Join(sup, ", "))
		}
	}
	if msg != "" {
		return fmt.Sprintf("%s: %s", header, msg)
	}
	return header
}

// ConfigError wraps a configuration failure with lifecycle stage, field path,
// and source span/provenance without leaking sensitive values.
type ConfigError struct {
	Stage  Stage
	Path   string
	Source Span
	Err    error
}

func (e *ConfigError) Error() string {
	var parts []string
	if e.Stage != "" {
		parts = append(parts, string(e.Stage))
	}
	if e.Path != "" {
		parts = append(parts, e.Path)
	}
	if !e.Source.IsZero() {
		parts = append(parts, e.Source.String())
	}
	prefix := "configuration error"
	if len(parts) > 0 {
		prefix = fmt.Sprintf("configuration %s", strings.Join(parts, " "))
	}
	if e.Err != nil {
		return fmt.Sprintf("%s: %v", prefix, e.Err)
	}
	return prefix
}

func (e *ConfigError) Unwrap() error {
	return e.Err
}

// Item preserves ordered document structure. Adapters may add Raw items for
// syntax they intentionally do not interpret.
type Item interface{ item() }

type Comment struct {
	Kind CommentKind
	Text string
}

func (Comment) item() {}

type Blank struct{}

func (Blank) item() {}

// MutationKind indicates an explicit layer mutation modifier attached to a declaration.
type MutationKind uint8

const (
	MutationNone          MutationKind = iota
	MutationAdd                        // [+] insert
	MutationReplace                    // [=] replace whole object/value
	MutationMutate                     // [~] patch/modify fields
	MutationDelete                     // [-] delete existing entry
	MutationUpsertReplace              // [+=] upsert by whole replacement
	MutationUpsertMutate               // [+~] upsert by partial modification
	MutationReplaceAll                 // [=*] replace each selected target (0-or-more)
	MutationMutateAll                  // [~*] modify each selected target (0-or-more)
	MutationDeleteAll                  // [-*] delete every matching target (0-or-more)
)

func (m MutationKind) String() string {
	switch m {
	case MutationAdd:
		return "[+]"
	case MutationReplace:
		return "[=]"
	case MutationMutate:
		return "[~]"
	case MutationDelete:
		return "[-]"
	case MutationUpsertReplace:
		return "[+=]"
	case MutationUpsertMutate:
		return "[+~]"
	case MutationReplaceAll:
		return "[=*]"
	case MutationMutateAll:
		return "[~*]"
	case MutationDeleteAll:
		return "[-*]"
	default:
		return ""
	}
}

// IsStarred reports whether m has zero-or-more (*) cardinality.
func (m MutationKind) IsStarred() bool {
	return m == MutationReplaceAll || m == MutationMutateAll || m == MutationDeleteAll
}

// IsUpsert reports whether m is an upsert operator ([+=] or [+~]).
func (m MutationKind) IsUpsert() bool {
	return m == MutationUpsertReplace || m == MutationUpsertMutate
}

// IsDelete reports whether m is a deletion operator ([-] or [-*]).
func (m MutationKind) IsDelete() bool {
	return m == MutationDelete || m == MutationDeleteAll
}

// PathSegment records one segment of a whitespace-separated declaration path.
type PathSegment struct {
	TypeQualifier string
	Name          string
	Quoted        bool
	Predicates    []Predicate
	Mutation      MutationKind
	Span          Span
}

// RawToken preserves an authored token and its literal/quote metadata for
// schema-directed path-vs-scalar splitting.
type RawToken struct {
	Raw    string
	Value  string
	Quote  QuoteStyle
	Indent string
	Span   Span
}

type Entry struct {
	Key           string
	TypeQualifier string
	Path          []PathSegment
	Predicates    []Predicate
	Mutation      MutationKind
	Value         Expr
	Bodyless      bool
	Anonymous     bool
	Tokens        []RawToken
	Span          Span
	Origin        Origin
	// Defaulted is transient provenance for runtime precedence, never serialized.
	Defaulted bool
}

func (Entry) item() {}

type Raw struct{ Text string }

func (Raw) item() {}

type Section struct {
	Name          string
	TypeQualifier string
	Quoted        bool
	Predicates    []Predicate
	Mutation      MutationKind
	Brace         bool
	EmptyBrace    bool
	Span          Span
	Origin        Origin
	Items         []Item
	Sections      []*Section
}

func (*Section) item() {}

func (s *Section) Entries(key string) []Entry {
	if s == nil {
		return nil
	}
	var res []Entry
	for _, item := range s.Items {
		if e, ok := item.(Entry); ok && e.Key == key {
			res = append(res, e)
		}
	}
	return res
}

func (s *Section) SectionsNamed(name string) []*Section {
	if s == nil {
		return nil
	}
	var res []*Section
	for _, sub := range s.Sections {
		if sub.Name == name {
			res = append(res, sub)
		}
	}
	return res
}

func (s *Section) Section(name string) *Section {
	if s == nil {
		return nil
	}
	for _, sub := range s.Sections {
		if sub.Name == name {
			return sub
		}
	}
	return nil
}

func (s *Section) AddSection(sub *Section) {
	if s == nil {
		return
	}
	seen := map[*Section]bool{}
	for _, item := range s.Items {
		if sec, ok := item.(*Section); ok {
			seen[sec] = true
		}
	}
	for _, sec := range s.Sections {
		if !seen[sec] {
			s.Items = append(s.Items, sec)
		}
	}
	s.Sections = append(s.Sections, sub)
	s.Items = append(s.Items, sub)
}

func (s *Section) Value(key string) Expr {
	if s == nil {
		return nil
	}
	e, _, ok := s.Entry(key)
	if !ok {
		return nil
	}
	return e.Value
}

func (s *Section) SectionPath(path ...string) *Section {
	if s == nil || len(path) == 0 {
		return nil
	}
	curr := s.Section(path[0])
	for _, name := range path[1:] {
		if curr == nil {
			return nil
		}
		curr = curr.Section(name)
	}
	return curr
}

type Version struct{}

func (Version) item() {}

// Header records the self-describing configuration identity and version.
type Header struct {
	Identity string
	Version  int
	Span     Span
}

func (Header) item() {}

type Document struct {
	Identity   string
	Version    int
	HasVersion bool
	HeaderSpan Span
	Items      []Item
	Sections   []*Section
}

func (d *Document) Section(name string) *Section {
	for _, s := range d.Sections {
		if s.Name == name {
			return s
		}
	}
	return nil
}

func (d *Document) Entry(key string) (Entry, int, bool) {
	if d == nil {
		return Entry{}, -1, false
	}
	for i, item := range d.Items {
		if e, ok := item.(Entry); ok && e.Key == key {
			return e, i, true
		}
	}
	return Entry{}, -1, false
}

func (d *Document) Entries(key string) []Entry {
	if d == nil {
		return nil
	}
	var res []Entry
	for _, item := range d.Items {
		if e, ok := item.(Entry); ok && e.Key == key {
			res = append(res, e)
		}
	}
	return res
}

func (d *Document) SectionsNamed(name string) []*Section {
	if d == nil {
		return nil
	}
	var res []*Section
	for _, s := range d.Sections {
		if s.Name == name {
			res = append(res, s)
		}
	}
	return res
}

func (s *Section) Entry(key string) (Entry, int, bool) {
	if s == nil {
		return Entry{}, -1, false
	}
	for i, item := range s.Items {
		if e, ok := item.(Entry); ok && e.Key == key {
			return e, i, true
		}
	}
	return Entry{}, -1, false
}

func (d *Document) AddSection(s *Section) {
	seen := map[*Section]bool{}
	for _, item := range d.Items {
		if section, ok := item.(*Section); ok {
			seen[section] = true
		}
	}
	for _, section := range d.Sections {
		if !seen[section] {
			d.Items = append(d.Items, section)
		}
	}
	d.Sections = append(d.Sections, s)
	d.Items = append(d.Items, s)
}

func (d *Document) Value(section, key string) Expr {
	if section == "" {
		e, _, ok := d.Entry(key)
		if !ok {
			return nil
		}
		return e.Value
	}
	s := d.Section(section)
	if s == nil && strings.Contains(section, ".") {
		s = d.SectionPath(strings.Split(section, ".")...)
	}
	if s == nil {
		return nil
	}
	e, _, ok := s.Entry(key)
	if !ok {
		return nil
	}
	return e.Value
}

func (d *Document) Set(key string, value Expr) {
	if old, i, ok := d.Entry(key); ok {
		d.Items[i] = Entry{Key: key, Value: value, Span: old.Span, Origin: OriginMigrated}
		return
	}
	d.Items = append(d.Items, Entry{Key: key, Value: value, Origin: OriginMigrated})
}

func (d *Document) Delete(key string) bool {
	if _, i, ok := d.Entry(key); ok {
		d.Items = append(d.Items[:i], d.Items[i+1:]...)
		return true
	}
	return false
}

func (d *Document) DeleteSection(name string) bool {
	deleted := false
	for i, s := range d.Sections {
		if s.Name == name {
			d.Sections = append(d.Sections[:i], d.Sections[i+1:]...)
			deleted = true
			break
		}
	}
	for i, it := range d.Items {
		if s, ok := it.(*Section); ok && s.Name == name {
			d.Items = append(d.Items[:i], d.Items[i+1:]...)
			deleted = true
			break
		}
	}
	return deleted
}

// CheckCompatibility asserts that the document has the expected identity
// and satisfies the specified maximum version constraint.
func (d *Document) CheckCompatibility(expectedIdentity string, maxVersion int) error {
	if d.Identity != expectedIdentity {
		var actual string
		if d.Identity == "" {
			if !d.HasVersion {
				actual = "unversioned document"
			} else {
				actual = fmt.Sprintf("legacy config_version %d", d.Version)
			}
		} else {
			actual = fmt.Sprintf("config for %s version %d", d.Identity, d.Version)
		}
		return &ConfigError{
			Stage:  StageValidate,
			Source: d.HeaderSpan,
			Err:    fmt.Errorf("expected config for %s version <= %d; got %s", expectedIdentity, maxVersion, actual),
		}
	}
	if d.Version > maxVersion {
		return &ConfigError{
			Stage:  StageValidate,
			Source: d.HeaderSpan,
			Err:    fmt.Errorf("expected config for %s version <= %d; got version %d", expectedIdentity, maxVersion, d.Version),
		}
	}
	if d.Version < 0 {
		return &ConfigError{
			Stage:  StageValidate,
			Source: d.HeaderSpan,
			Err:    fmt.Errorf("invalid version %d", d.Version),
		}
	}
	return nil
}

func CloneExpr(e Expr) Expr {
	switch e := e.(type) {
	case nil:
		return nil
	case Literal:
		return e
	case *Literal:
		if e == nil {
			return nil
		}
		c := *e
		return &c
	case Call:
		args := make([]Expr, len(e.Args))
		for i, a := range e.Args {
			args[i] = CloneExpr(a)
		}
		return Call{Name: e.Name, Args: args, Span: e.Span, Origin: e.Origin}
	case *Call:
		if e == nil {
			return nil
		}
		args := make([]Expr, len(e.Args))
		for i, a := range e.Args {
			args[i] = CloneExpr(a)
		}
		return &Call{Name: e.Name, Args: args, Span: e.Span, Origin: e.Origin}
	case List:
		items := make([]Expr, len(e.Items))
		for i, it := range e.Items {
			items[i] = CloneExpr(it)
		}
		return List{Items: items, Span: e.Span, Origin: e.Origin}
	case *List:
		if e == nil {
			return nil
		}
		items := make([]Expr, len(e.Items))
		for i, it := range e.Items {
			items[i] = CloneExpr(it)
		}
		return &List{Items: items, Span: e.Span, Origin: e.Origin}
	case Map:
		entries := make([]MapEntry, len(e.Entries))
		for i, en := range e.Entries {
			entries[i] = MapEntry{
				Key:     en.Key,
				Value:   CloneExpr(en.Value),
				KeySpan: en.KeySpan,
				Span:    en.Span,
				Origin:  en.Origin,
			}
		}
		return Map{Entries: entries, Span: e.Span, Origin: e.Origin}
	case *Map:
		if e == nil {
			return nil
		}
		entries := make([]MapEntry, len(e.Entries))
		for i, en := range e.Entries {
			entries[i] = MapEntry{
				Key:     en.Key,
				Value:   CloneExpr(en.Value),
				KeySpan: en.KeySpan,
				Span:    en.Span,
				Origin:  en.Origin,
			}
		}
		return &Map{Entries: entries, Span: e.Span, Origin: e.Origin}
	default:
		return nil
	}
}

func (d *Document) SectionPath(path ...string) *Section {
	if d == nil || len(path) == 0 {
		return nil
	}
	curr := d.Section(path[0])
	for _, name := range path[1:] {
		if curr == nil {
			return nil
		}
		curr = curr.Section(name)
	}
	return curr
}

func (d *Document) PathValue(path ...string) Expr {
	if d == nil || len(path) == 0 {
		return nil
	}
	if len(path) == 1 {
		return d.Value("", path[0])
	}
	sec := d.SectionPath(path[:len(path)-1]...)
	if sec != nil {
		if v := sec.Value(path[len(path)-1]); v != nil {
			return v
		}
	}
	// Fallback: match flattened single-line path entries at root or matching section prefixes.
	for _, item := range d.Items {
		if e, ok := item.(Entry); ok && len(e.Path) == len(path) {
			match := true
			for i, seg := range e.Path {
				if seg.Name != path[i] {
					match = false
					break
				}
			}
			if match {
				return e.Value
			}
		}
	}
	return nil
}

// Clone owns all slices and expression nodes, so migrations and providers do
// not share mutable declarations with the editing document.
func (d *Document) Clone() *Document {
	out := &Document{
		Identity:   d.Identity,
		Version:    d.Version,
		HasVersion: d.HasVersion,
		HeaderSpan: d.HeaderSpan,
	}
	sections := map[*Section]*Section{}
	for _, s := range d.Sections {
		out.Sections = append(out.Sections, cloneSectionWithMap(s, sections))
	}
	out.Items = cloneItemsWithMap(d.Items, sections)
	return out
}

func cloneEntry(e Entry) Entry {
	e.Value = CloneExpr(e.Value)
	if len(e.Predicates) > 0 {
		e.Predicates = ClonePredicates(e.Predicates)
	}
	if len(e.Path) > 0 {
		path := make([]PathSegment, len(e.Path))
		for i, seg := range e.Path {
			seg.Predicates = ClonePredicates(seg.Predicates)
			path[i] = seg
		}
		e.Path = path
	}
	if len(e.Tokens) > 0 {
		toks := make([]RawToken, len(e.Tokens))
		copy(toks, e.Tokens)
		e.Tokens = toks
	}
	return e
}

func cloneItemsWithMap(items []Item, sections map[*Section]*Section) []Item {
	result := make([]Item, 0, len(items))
	for _, item := range items {
		switch v := item.(type) {
		case Entry:
			result = append(result, cloneEntry(v))
		case *Section:
			result = append(result, cloneSectionWithMap(v, sections))
		default:
			result = append(result, item)
		}
	}
	return result
}

func cloneSectionWithMap(s *Section, sections map[*Section]*Section) *Section {
	if s == nil {
		return nil
	}
	if c, ok := sections[s]; ok {
		return c
	}
	c := &Section{
		Name:          s.Name,
		TypeQualifier: s.TypeQualifier,
		Quoted:        s.Quoted,
		Predicates:    ClonePredicates(s.Predicates),
		Mutation:      s.Mutation,
		Brace:         s.Brace,
		EmptyBrace:    s.EmptyBrace,
		Span:          s.Span,
		Origin:        s.Origin,
	}
	sections[s] = c
	c.Items = cloneItemsWithMap(s.Items, sections)
	for _, sub := range s.Sections {
		c.Sections = append(c.Sections, cloneSectionWithMap(sub, sections))
	}
	return c
}

// Clone returns a deep copy of the section.
func (s *Section) Clone() *Section {
	if s == nil {
		return nil
	}
	return cloneSectionWithMap(s, map[*Section]*Section{})
}

func (s *Section) Set(key string, value Expr) {
	if old, i, ok := s.Entry(key); ok {
		s.Items[i] = Entry{Key: key, Value: value, Span: old.Span, Origin: OriginMigrated}
		return
	}
	s.Items = append(s.Items, Entry{Key: key, Value: value, Origin: OriginMigrated})
}

func (s *Section) Delete(key string) bool {
	if _, i, ok := s.Entry(key); ok {
		s.Items = append(s.Items[:i], s.Items[i+1:]...)
		return true
	}
	return false
}

func (s *Section) DeleteSection(name string) bool {
	deleted := false
	for i, sub := range s.Sections {
		if sub.Name == name {
			s.Sections = append(s.Sections[:i], s.Sections[i+1:]...)
			deleted = true
			break
		}
	}
	for i, it := range s.Items {
		if sub, ok := it.(*Section); ok && sub.Name == name {
			s.Items = append(s.Items[:i], s.Items[i+1:]...)
			deleted = true
			break
		}
	}
	return deleted
}

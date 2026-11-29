package codegen

import (
	"bytes"
	"fmt"
	m "github.com/arran4/gogenconf"
	"strings"
)

// GenerateAppAPI emits a complete schema-specialized application configuration API,
// including ordered multi-source loading, lower-level parse/compose/resolve stages,
// saving, validation, enrichment, safe inspection, schema metadata, and migration scaffolding.
func GenerateAppAPI(s m.Schema, o Options) ([]byte, error) {
	o.EmitAppAPI = true
	model := o.ConfigImport == ""
	return generate(s, o, model, true)
}

func emitAppAPI(b *bytes.Buffer, s m.Schema, o Options, qual, rtAlias string) error {
	p := func(f string, a ...any) { fmt.Fprintf(b, f, a...) }
	repl := strings.NewReplacer("__RT__", rtAlias, "__QUAL__", qual)

	p("// SchemaVersion is the current supported configuration version for this schema.\n")
	p("const SchemaVersion = %d\n\n", s.Version)

	b.WriteString(repl.Replace(`type loadSourceKind uint8

const (
	sourceDefaults loadSourceKind = iota
	sourceFile
	sourceString
	sourceBytes
	sourceReader
	sourceDocument
	sourceLayer
)

type loadSourceSpec struct {
	kind     loadSourceKind
	name     string
	layer    string
	optional bool
	trusted  bool
	text     string
	data     []byte
	reader   io.Reader
	doc      *__RT__.Document
	rawLayer *__RT__.SourceLayer
}

// LoadOptions configures ordered loading, migration, validation, composition,
// warnings, and trusted constraint enforcement.
type LoadOptions struct {
	Registry       *__RT__.Registry
	LookupEnv      __RT__.LookupEnv
	Migrations     *Migrations
	Strict         bool
	SkipEnrich     bool
	Policy         *__RT__.PolicyEnvelope
	Warnings       *[]__RT__.Diagnostic
	WarningHandler func(__RT__.Diagnostic)
	sources        []loadSourceSpec
}

// LoadOption configures a configuration source or loading option passed to Load / LoadDetailed.
type LoadOption func(*LoadOptions)

// DefaultSource appends the schema's explicit built-in defaults document (Seed()) as a trusted layer.
func DefaultSource() LoadOption {
	return func(o *LoadOptions) {
		o.sources = append(o.sources, loadSourceSpec{
			kind:    sourceDefaults,
			name:    "<defaults>",
			layer:   "defaults",
			trusted: true,
		})
	}
}

// WithDefaults appends the schema's explicit built-in defaults document (Seed()) as a trusted layer.
func WithDefaults() LoadOption {
	return DefaultSource()
}

// File appends an untrusted configuration file source at path in caller order.
func File(path string) LoadOption {
	return func(o *LoadOptions) {
		o.sources = append(o.sources, loadSourceSpec{
			kind:  sourceFile,
			name:  path,
			layer: path,
		})
	}
}

// OptionalFile appends an untrusted configuration file source at path that is
// skipped cleanly when the file does not exist.
func OptionalFile(path string) LoadOption {
	return func(o *LoadOptions) {
		o.sources = append(o.sources, loadSourceSpec{
			kind:     sourceFile,
			name:     path,
			layer:    path,
			optional: true,
		})
	}
}

// TrustedFile appends a caller-certified trusted configuration file source at path.
func TrustedFile(path string) LoadOption {
	return func(o *LoadOptions) {
		o.sources = append(o.sources, loadSourceSpec{
			kind:    sourceFile,
			name:    path,
			layer:   path,
			trusted: true,
		})
	}
}

// OptionalTrustedFile appends a caller-certified trusted configuration file source at path
// that is skipped cleanly when the file does not exist.
func OptionalTrustedFile(path string) LoadOption {
	return func(o *LoadOptions) {
		o.sources = append(o.sources, loadSourceSpec{
			kind:     sourceFile,
			name:     path,
			layer:    path,
			optional: true,
			trusted:  true,
		})
	}
}

// String appends a programmatic native configuration source parsed from raw text.
func String(src string) LoadOption {
	return NamedString("<string>", src)
}

// NamedString appends a named programmatic native configuration source parsed from raw text.
func NamedString(name, src string) LoadOption {
	return func(o *LoadOptions) {
		o.sources = append(o.sources, loadSourceSpec{
			kind:  sourceString,
			name:  name,
			layer: name,
			text:  src,
		})
	}
}

// Bytes appends a named in-memory native configuration source parsed from data.
func Bytes(name string, data []byte) LoadOption {
	copied := append([]byte(nil), data...)
	return func(o *LoadOptions) {
		o.sources = append(o.sources, loadSourceSpec{
			kind:  sourceBytes,
			name:  name,
			layer: name,
			data:  copied,
		})
	}
}

// Reader appends a named configuration source read from r.
func Reader(name string, r io.Reader) LoadOption {
	return func(o *LoadOptions) {
		o.sources = append(o.sources, loadSourceSpec{
			kind:   sourceReader,
			name:   name,
			layer:  name,
			reader: r,
		})
	}
}

// DocumentSource appends a pre-parsed Document layer (cloned so caller input is never mutated).
func DocumentSource(name string, doc *__RT__.Document) LoadOption {
	return func(o *LoadOptions) {
		o.sources = append(o.sources, loadSourceSpec{
			kind:  sourceDocument,
			name:  name,
			layer: name,
			doc:   doc,
		})
	}
}

// TrustedDocumentSource appends a caller-certified trusted Document layer.
func TrustedDocumentSource(name string, doc *__RT__.Document) LoadOption {
	return func(o *LoadOptions) {
		o.sources = append(o.sources, loadSourceSpec{
			kind:    sourceDocument,
			name:    name,
			layer:   name,
			doc:     doc,
			trusted: true,
		})
	}
}

// Layer appends an explicit caller-constructed SourceLayer.
func Layer(layer __RT__.SourceLayer) LoadOption {
	return func(o *LoadOptions) {
		copied := layer
		o.sources = append(o.sources, loadSourceSpec{
			kind:     sourceLayer,
			name:     layer.Name,
			layer:    layer.Layer,
			trusted:  layer.Trusted,
			rawLayer: &copied,
		})
	}
}

// WithRegistry overrides the declarer registry used during resolution.
func WithRegistry(r *__RT__.Registry) LoadOption {
	return func(o *LoadOptions) { o.Registry = r }
}

// WithLookupEnv overrides the environment lookup function used during resolution.
func WithLookupEnv(lookup __RT__.LookupEnv) LoadOption {
	return func(o *LoadOptions) { o.LookupEnv = lookup }
}

// WithMigrations supplies application migrations applied before composition, validation, and binding.
func WithMigrations(m *Migrations) LoadOption {
	return func(o *LoadOptions) { o.Migrations = m }
}

// WithStrict enables strict schema checking, rejecting unknown sections or fields.
func WithStrict(strict bool) LoadOption {
	return func(o *LoadOptions) { o.Strict = strict }
}

// WithSkipEnrich bypasses schema default enrichment during loading.
func WithSkipEnrich(skip bool) LoadOption {
	return func(o *LoadOptions) { o.SkipEnrich = skip }
}

// WithPolicy enforces trusted cross-layer policy constraints during loading.
func WithPolicy(policy *__RT__.PolicyEnvelope) LoadOption {
	return func(o *LoadOptions) { o.Policy = policy }
}

// WithWarnings appends nonfatal structured composition diagnostics into dst.
func WithWarnings(dst *[]__RT__.Diagnostic) LoadOption {
	return func(o *LoadOptions) { o.Warnings = dst }
}

// WithWarningHandler invokes fn for every nonfatal diagnostic emitted during loading.
func WithWarningHandler(fn func(__RT__.Diagnostic)) LoadOption {
	return func(o *LoadOptions) { o.WarningHandler = fn }
}

// LoadResult holds the resolved typed Config alongside the effective document,
// unmutated source documents, and nonfatal diagnostics.
type LoadResult struct {
	Config          __QUAL__Config
	Document        *__RT__.Document
	SourceDocuments []*__RT__.Document
	Warnings        []__RT__.Diagnostic
}

// Parse reads a native configuration document from r.
func Parse(r io.Reader) (*__RT__.Document, error) {
	return __RT__.Parse(r)
}

// ParseNamed reads a native configuration document from r with source provenance.
func ParseNamed(r io.Reader, sourceName string) (*__RT__.Document, error) {
	return __RT__.ParseNamed(r, sourceName)
}

// Compose combines caller-ordered source layers into an effective document.
func Compose(layers []__RT__.SourceLayer, opts __RT__.CompositionOptions) (*__RT__.Document, error) {
	return __RT__.Compose(layers, opts)
}

// ComposeDetailed combines caller-ordered source layers into an effective document
// and returns nonfatal diagnostics separately from fatal errors.
func ComposeDetailed(layers []__RT__.SourceLayer, opts __RT__.CompositionOptions) (*__RT__.ComposeResult, error) {
	return __RT__.ComposeDetailed(layers, opts)
}

func docHasComposeMutations(doc *__RT__.Document) bool {
	if doc == nil {
		return false
	}
	var walkItems func(items []__RT__.Item) bool
	walkItems = func(items []__RT__.Item) bool {
		for _, it := range items {
			switch v := it.(type) {
			case __RT__.Entry:
				if v.Mutation != __RT__.MutationNone || len(v.Predicates) > 0 || v.Bodyless {
					return true
				}
				for _, seg := range v.Path {
					if seg.Mutation != __RT__.MutationNone || len(seg.Predicates) > 0 {
						return true
					}
				}
			case *__RT__.Section:
				if v.Mutation != __RT__.MutationNone || len(v.Predicates) > 0 {
					return true
				}
				if walkItems(v.Items) {
					return true
				}
			}
		}
		return false
	}
	return walkItems(doc.Items)
}

// Load resolves ordered configuration sources into typed application Config.
func Load(ctx context.Context, opts ...LoadOption) (__QUAL__Config, error) {
	res, err := LoadDetailed(ctx, opts...)
	return res.Config, err
}

// LoadDetailed resolves ordered configuration sources and returns Config, the effective Document,
// source documents, and nonfatal diagnostics separately from fatal errors.
func LoadDetailed(ctx context.Context, opts ...LoadOption) (LoadResult, error) {
	var res LoadResult
	var options LoadOptions
	for _, opt := range opts {
		if opt != nil {
			opt(&options)
		}
	}
	if len(options.sources) == 0 {
		return res, fmt.Errorf("no configuration sources provided")
	}

	var layers []__RT__.SourceLayer
	for _, src := range options.sources {
		var doc *__RT__.Document
		switch src.kind {
		case sourceDefaults:
			doc = Seed()
		case sourceFile:
			data, err := os.ReadFile(src.name)
			if err != nil {
				if src.optional && errors.Is(err, os.ErrNotExist) {
					continue
				}
				return res, err
			}
			parsed, err := __RT__.ParseNamed(bytes.NewReader(data), src.name)
			if err != nil {
				return res, err
			}
			doc = parsed
		case sourceString:
			parsed, err := __RT__.ParseNamed(strings.NewReader(src.text), src.name)
			if err != nil {
				return res, err
			}
			doc = parsed
		case sourceBytes:
			parsed, err := __RT__.ParseNamed(bytes.NewReader(src.data), src.name)
			if err != nil {
				return res, err
			}
			doc = parsed
		case sourceReader:
			if src.reader == nil {
				return res, fmt.Errorf("nil reader for source %q", src.name)
			}
			parsed, err := __RT__.ParseNamed(src.reader, src.name)
			if err != nil {
				return res, err
			}
			doc = parsed
		case sourceDocument:
			if src.doc == nil {
				return res, fmt.Errorf("nil document for source %q", src.name)
			}
			doc = src.doc.Clone()
		case sourceLayer:
			if src.rawLayer == nil || src.rawLayer.Document == nil {
				return res, fmt.Errorf("nil document for layer %q", src.name)
			}
			cloned := src.rawLayer.Document.Clone()
			if options.Migrations != nil {
				if err := options.Migrations.Apply(cloned, SchemaVersion); err != nil {
					return res, fmt.Errorf("migration failed for layer %q: %w", src.name, err)
				}
			}
			res.SourceDocuments = append(res.SourceDocuments, cloned.Clone())
			layerCopy := *src.rawLayer
			layerCopy.Document = cloned
			layers = append(layers, layerCopy)
			continue
		}

		if options.Migrations != nil {
			if err := options.Migrations.Apply(doc, SchemaVersion); err != nil {
				return res, fmt.Errorf("migration failed for source %q: %w", src.name, err)
			}
		}
		res.SourceDocuments = append(res.SourceDocuments, doc.Clone())
		layers = append(layers, __RT__.SourceLayer{
			Name:     src.name,
			Layer:    src.layer,
			Document: doc,
			Trusted:  src.trusted,
		})
	}

	if len(layers) == 0 {
		return res, fmt.Errorf("all optional configuration sources were absent")
	}

	var sensitivePaths map[string]bool
`))

	// Emit sensitive path registry derived from schema metadata for Compose/Policy diagnostics
	p("\tsensitivePaths = map[string]bool{\n")
	for _, sec := range s.Sections {
		for _, f := range sec.Fields {
			if f.Sensitive {
				p("\t\t%q: true,\n", sec.Name+"."+f.Key)
			}
		}
	}
	p("\t}\n")

	b.WriteString(repl.Replace(`	var warnings []__RT__.Diagnostic
	composeOpts := __RT__.CompositionOptions{
		MaxVersion:     SchemaVersion,
		SensitivePaths: sensitivePaths,
		Diagnostics:    &warnings,
	}
	composed, err := __RT__.ComposeWithPolicyDetailed(layers, composeOpts, options.Policy)
	res.Warnings = warnings
	if options.Warnings != nil && len(warnings) > 0 {
		*options.Warnings = append(*options.Warnings, warnings...)
	}
	if options.WarningHandler != nil {
		for _, w := range warnings {
			options.WarningHandler(w)
		}
	}
	if err != nil {
		return res, err
	}

	effective := composed.Document
	if len(layers) == 1 && !docHasComposeMutations(layers[0].Document) {
		effective = layers[0].Document.Clone()
	}
	res.Document = effective

	if !options.SkipEnrich {
		if err := Enrich(effective); err != nil {
			return res, fmt.Errorf("enrichment failed: %w", err)
		}
	}
	if err := Validate(effective, options.Strict); err != nil {
		return res, fmt.Errorf("validation failed: %w", err)
	}
	r := options.Registry
	if r == nil {
		r, err = __RT__.NewStandardRegistry()
		if err != nil {
			return res, fmt.Errorf("standard registry: %w", err)
		}
	}
	lookup := options.LookupEnv
	if lookup == nil {
		lookup = os.LookupEnv
	}
	cfg, err := Resolve(ctx, effective, r, lookup)
	if err != nil {
		return res, err
	}
	res.Config = cfg
	return res, nil
}

// LoadDocument migrates, enriches, validates, and resolves a pre-parsed Document into typed application Config.
func LoadDocument(ctx context.Context, d *__RT__.Document, opts ...LoadOption) (__QUAL__Config, error) {
	if d == nil {
		return __QUAL__Config{}, fmt.Errorf("nil document")
	}
	allOpts := make([]LoadOption, 0, len(opts)+1)
	allOpts = append(allOpts, DocumentSource(d.HeaderSpan.Source, d))
	allOpts = append(allOpts, opts...)
	return Load(ctx, allOpts...)
}

// LoadReader parses native configuration from r and loads it into typed Config.
func LoadReader(ctx context.Context, r io.Reader, opts ...LoadOption) (__QUAL__Config, *__RT__.Document, error) {
	allOpts := make([]LoadOption, 0, len(opts)+1)
	allOpts = append(allOpts, Reader("<reader>", r))
	allOpts = append(allOpts, opts...)
	res, err := LoadDetailed(ctx, allOpts...)
	return res.Config, res.Document, err
}

// LoadFile reads and parses a native configuration file and loads it into typed Config.
func LoadFile(ctx context.Context, path string, opts ...LoadOption) (__QUAL__Config, *__RT__.Document, error) {
	allOpts := make([]LoadOption, 0, len(opts)+1)
	allOpts = append(allOpts, File(path))
	allOpts = append(allOpts, opts...)
	res, err := LoadDetailed(ctx, allOpts...)
	return res.Config, res.Document, err
}

// LoadBytes parses native configuration bytes and loads it into typed Config.
func LoadBytes(ctx context.Context, data []byte, opts ...LoadOption) (__QUAL__Config, *__RT__.Document, error) {
	allOpts := make([]LoadOption, 0, len(opts)+1)
	allOpts = append(allOpts, Bytes("<bytes>", data))
	allOpts = append(allOpts, opts...)
	res, err := LoadDetailed(ctx, allOpts...)
	return res.Config, res.Document, err
}

// Save formats an unresolved Document and writes it to w.
func Save(w io.Writer, d *__RT__.Document) error {
	if d == nil {
		return fmt.Errorf("nil document")
	}
	_, err := io.WriteString(w, __RT__.Format(d))
	return err
}

// SaveFile formats an unresolved Document and atomically writes it to path.
func SaveFile(path string, d *__RT__.Document) error {
	if d == nil {
		return fmt.Errorf("nil document")
	}
	content := __RT__.Format(d)
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(content), 0644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// Seed returns an initial Document populated with schema defaults and version metadata.
func Seed() *__RT__.Document {
	d := &__RT__.Document{
		Version:    SchemaVersion,
		HasVersion: true,
		Items:      []__RT__.Item{__RT__.Version{}, __RT__.Blank{}},
	}
	_ = Enrich(d)
	return d
}
`))

	// Enrich function
	p(`// Enrich idempotently adds missing default fields and sections to d,
// preserving existing values, user comments, and unknown content.
func Enrich(d *%s.Document) error {
	if d == nil {
		return fmt.Errorf("nil document")
	}
	if !d.HasVersion || d.Version != SchemaVersion {
		return fmt.Errorf("configuration must be migrated to version %%d before enrichment", SchemaVersion)
	}
`, rtAlias)

	for _, sec := range s.Sections {
		if sec.Repeated {
			p(`	for _, s := range d.Sections {
		if !strings.HasPrefix(s.Name, %q) {
			continue
		}
`, sec.Name+" ")
			for _, f := range sec.Fields {
				if f.InputOnly || f.RuntimeOnly || f.Default == nil {
					continue
				}
				ex, err := expressionWithPkg(f.Default, rtAlias)
				if err != nil {
					return err
				}
				p(`		if _, _, ok := s.Entry(%q); !ok {
			s.Items = append(s.Items, %s.Entry{Key: %q, Value: %s, Defaulted: true})
		}
`, f.Key, rtAlias, f.Key, ex)
			}
			p(`	}
`)
		} else {
			p(`	{
		s := d.Section(%q)
		if s == nil {
			s = &%s.Section{Name: %q}
			if len(d.Sections) > 0 {
				d.Items = append(d.Items, %s.Blank{})
			}
			d.AddSection(s)
		}
`, sec.Name, rtAlias, sec.Name, rtAlias)
			for _, f := range sec.Fields {
				if f.InputOnly || f.RuntimeOnly || f.Default == nil {
					continue
				}
				ex, err := expressionWithPkg(f.Default, rtAlias)
				if err != nil {
					return err
				}
				p(`		if _, _, ok := s.Entry(%q); !ok {
			s.Items = append(s.Items, %s.Entry{Key: %q, Value: %s, Defaulted: true})
		}
`, f.Key, rtAlias, f.Key, ex)
			}
			p(`	}
`)
		}
	}
	p(`	return nil
}
`)

	// Validate function
	p(`// Validate checks that d conforms to the schema version and required fields.
// When strict is true, unknown sections and fields are rejected.
func Validate(d *%s.Document, strict bool) error {
	if d == nil {
		return fmt.Errorf("nil document")
	}
	if d.Version > SchemaVersion {
		return fmt.Errorf("configuration version %%d is newer than supported version %%d", d.Version, SchemaVersion)
	}
`, rtAlias)

	for _, sec := range s.Sections {
		hasRequired := false
		for _, f := range sec.Fields {
			if f.Required {
				hasRequired = true
				break
			}
		}
		if !hasRequired {
			continue
		}
		if sec.Repeated {
			p(`	for _, s := range d.Sections {
		if !strings.HasPrefix(s.Name, %q) {
			continue
		}
`, sec.Name+" ")
			for _, f := range sec.Fields {
				if f.Required {
					p(`		if e, _, ok := s.Entry(%q); !ok || e.Value == nil {
			return fmt.Errorf("missing required field %%s.%%s", s.Name, %q)
		}
`, f.Key, f.Key)
				}
			}
			p(`	}
`)
		} else {
			p(`	{
		s := d.Section(%q)
		if s == nil {
			return fmt.Errorf("missing required section %%q", %q)
		}
`, sec.Name, sec.Name)
			for _, f := range sec.Fields {
				if f.Required {
					p(`		if e, _, ok := s.Entry(%q); !ok || e.Value == nil {
			return fmt.Errorf("missing required field %%s.%%s", %q, %q)
		}
`, f.Key, sec.Name, f.Key)
				}
			}
			p(`	}
`)
		}
	}

	p(`	if strict {
		for _, s := range d.Sections {
			switch {
`)
	for _, sec := range s.Sections {
		if sec.Repeated {
			p(`			case strings.HasPrefix(s.Name, %q):
`, sec.Name+" ")
		} else {
			p(`			case s.Name == %q:
`, sec.Name)
		}
	}
	p(`			default:
				return fmt.Errorf("unknown section %%q", s.Name)
			}
			for _, item := range s.Items {
				if entry, ok := item.(%s.Entry); ok {
					if _, ok := Field(s.Name, entry.Key); !ok {
						return fmt.Errorf("unknown field %%q in section %%q", entry.Key, s.Name)
					}
				}
			}
		}
	}
	return nil
}
`, rtAlias)

	// Inspect functions
	p(`// Inspect returns a redacted copy of d where sensitive literals and calls are redacted.
func Inspect(d *%s.Document) *%s.Document {
	if d == nil {
		return nil
	}
	cloned := d.Clone()
	for _, s := range cloned.Sections {
		for i, item := range s.Items {
			if entry, ok := item.(%s.Entry); ok {
				if IsSensitive(s.Name, entry.Key) {
					entry.Value = %s.Literal{Value: "[REDACTED]"}
					s.Items[i] = entry
				}
			}
		}
	}
	return cloned
}

// InspectString formats the redacted document as a string suitable for logging.
func InspectString(d *%s.Document) string {
	if d == nil {
		return ""
	}
	return %s.Format(Inspect(d))
}
`, rtAlias, rtAlias, rtAlias, rtAlias, rtAlias, rtAlias)

	// FieldMeta and metadata queries
	p(`// FieldMeta describes runtime schema metadata for a configuration field.
type FieldMeta struct {
	Key        string
	Section    string
	Required   bool
	Sensitive  bool
	InputOnly  bool
	Writable   bool
	Deprecated bool
}

// Field looks up field metadata for section and key.
func Field(section, key string) (FieldMeta, bool) {
	baseSection := section
`)
	for _, sec := range s.Sections {
		if sec.Repeated {
			p(`	if strings.HasPrefix(section, %q) {
		baseSection = %q
	}
`, sec.Name+" ", sec.Name)
		}
	}
	p(`	switch baseSection {
`)
	for _, sec := range s.Sections {
		p(`	case %q:
		switch key {
`, sec.Name)
		for _, f := range sec.Fields {
			p(`		case %q:
			return FieldMeta{
				Key: %q,
				Section: %q,
				Required: %t,
				Sensitive: %t,
				InputOnly: %t,
				Writable: %t,
				Deprecated: %t,
			}, true
`, f.Key, f.Key, sec.Name, f.Required, f.Sensitive, f.InputOnly, !f.InputOnly && !f.RuntimeOnly, f.Deprecated)
		}
		p(`		}
`)
	}
	p(`	}
	return FieldMeta{}, false
}

func IsSensitive(section, key string) bool {
	f, ok := Field(section, key)
	return ok && f.Sensitive
}

func IsRequired(section, key string) bool {
	f, ok := Field(section, key)
	return ok && f.Required
}

func IsInputOnly(section, key string) bool {
	f, ok := Field(section, key)
	return ok && f.InputOnly
}

func IsWritable(section, key string) bool {
	f, ok := Field(section, key)
	return ok && f.Writable
}
`)

	// Migrations
	p(`// MigrationFunc executes an explicit, transactional migration step on an unresolved Document.
type MigrationFunc func(d *%s.Document) error

// Migrations provides typed, versioned migration dispatch.
type Migrations struct {
	steps map[int]MigrationFunc
}

func NewMigrations() *Migrations {
	return &Migrations{steps: make(map[int]MigrationFunc)}
}

func (m *Migrations) Register(fromVersion int, fn MigrationFunc) {
	m.steps[fromVersion] = fn
}

func (m *Migrations) Apply(d *%s.Document, targetVersion int) error {
	if d == nil {
		return fmt.Errorf("nil document")
	}
	if !d.HasVersion {
		d.Version = 0
		d.HasVersion = true
	}
	for d.Version < targetVersion {
		fn, ok := m.steps[d.Version]
		if !ok {
			return fmt.Errorf("no migration registered from version %%d to %%d", d.Version, d.Version+1)
		}
		cloned := d.Clone()
		if err := fn(cloned); err != nil {
			return fmt.Errorf("migration step %%d -> %%d failed: %%w", d.Version, d.Version+1, err)
		}
		cloned.Version = d.Version + 1
		*d = *cloned
	}
	return nil
}
`, rtAlias, rtAlias)

	// Sample function
	b.WriteString(repl.Replace(`// Sample returns a sample Document illustrating defaults as active entries
// and examples as documentation comments.
func Sample() *__RT__.Document {
	d := &__RT__.Document{
		Version: SchemaVersion,
		HasVersion: true,
		Items: []__RT__.Item{
			__RT__.Version{},
			__RT__.Blank{},
			__RT__.Comment{Kind: __RT__.UserComment, Text: "Single # comments belong to you; ## documentation is schema-managed."},
			__RT__.Comment{Kind: __RT__.DocumentationComment, Text: "Examples below are comments, not active values or defaults."},
			__RT__.Blank{},
		},
	}
`))

	for _, sec := range s.Sections {
		names := []string{sec.Name}
		if sec.Repeated {
			names = nil
			for _, exName := range sec.ExampleNames {
				names = append(names, sec.Name+" "+exName)
			}
			if len(names) == 0 {
				names = append(names, sec.Name+" default")
			}
		}
		for _, name := range names {
			p(`	{
		sec := &%s.Section{Name: %q}
`, rtAlias, name)
			for _, doc := range sec.Documentation {
				p(`		sec.Items = append(sec.Items, %s.Comment{Kind: %s.DocumentationComment, Text: %q})
`, rtAlias, rtAlias, doc)
			}
			if len(sec.Documentation) > 0 {
				p(`		sec.Items = append(sec.Items, %s.Blank{})
`, rtAlias)
			}
			for _, f := range sec.Fields {
				if f.InputOnly || f.RuntimeOnly || f.Deprecated {
					continue
				}
				for _, doc := range f.Documentation {
					p(`		sec.Items = append(sec.Items, %s.Comment{Kind: %s.DocumentationComment, Text: %q})
`, rtAlias, rtAlias, doc)
				}
				if len(f.Examples) > 0 {
					p(`		sec.Items = append(sec.Items, %s.Comment{Kind: %s.DocumentationComment, Text: "Examples (inactive):"})
`, rtAlias, rtAlias)
					for _, ex := range f.Examples {
						formatted := m.FormatExpr(ex)
						p(`		sec.Items = append(sec.Items, %s.Comment{Kind: %s.DocumentationComment, Text: "  " + %q + " " + %q})
`, rtAlias, rtAlias, f.Key, formatted)
					}
				}
				if f.Default != nil {
					ex, err := expressionWithPkg(f.Default, rtAlias)
					if err != nil {
						return err
					}
					p(`		sec.Set(%q, %s)
`, f.Key, ex)
				}
				p(`		sec.Items = append(sec.Items, %s.Blank{})
`, rtAlias)
			}
			if sec.Repeated {
				p(`		tmp := &%s.Document{}
		tmp.AddSection(sec)
		for _, line := range strings.Split(strings.TrimSuffix(%s.Format(tmp), "\n"), "\n") {
			text := ""
			if line != "" {
				text = "  " + line
			}
			d.Items = append(d.Items, %s.Comment{Kind: %s.DocumentationComment, Text: text})
		}
		d.Items = append(d.Items, %s.Blank{})
	}
`, rtAlias, rtAlias, rtAlias, rtAlias, rtAlias)
			} else {
				p(`		d.AddSection(sec)
		d.Items = append(d.Items, %s.Blank{})
	}
`, rtAlias)
			}
		}
	}
	p(`	return d
}
`)

	return nil
}

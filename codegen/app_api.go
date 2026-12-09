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
	parsers, err := parserDefinitions(s)
	if err != nil {
		return err
	}
	repl := strings.NewReplacer(
		"__RT__", rtAlias,
		"__QUAL__", qual,
		"__SCHEMA_ID__", fmt.Sprintf("%q", strings.TrimSuffix(s.Identity, "-schema")),
		"__RAW_SCHEMA_ID__", fmt.Sprintf("%q", s.Identity),
	)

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
	decoderOptions
	Registry       *__RT__.Registry
	LookupEnv      __RT__.LookupEnv
	Migrations     *Migrations
	Strict         bool
	SkipEnrich     bool
	Policy         *__RT__.PolicyEnvelope
	Warnings       *[]__RT__.Diagnostic
	WarningHandler func(__RT__.Diagnostic)
	sources        []loadSourceSpec
	optionErr      error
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
		if opt == nil {
			return res, fmt.Errorf("nil load option")
		}
		opt(&options)
	}
	if options.optionErr != nil {
		return res, options.optionErr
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
	var emitSensPaths func(fields []m.Field, secs []m.SectionDefinition, prefix string)
	emitSensPaths = func(fields []m.Field, secs []m.SectionDefinition, prefix string) {
		for _, f := range fields {
			if !f.Sensitive {
				continue
			}
			fp := f.Key
			if prefix != "" {
				fp = prefix + "." + f.Key
			}
			p("\t\t%q: true,\n", fp)
		}
		for _, sec := range secs {
			sp := sec.Name
			if prefix != "" {
				sp = prefix + "." + sec.Name
			}
			emitSensPaths(sec.Fields, sec.Children, sp)
		}
	}
	emitSensPaths(s.RootFields, s.Sections, "")
	p("\t}\n")

	b.WriteString(repl.Replace(`	schemaID := __SCHEMA_ID__
	rawSchemaID := __RAW_SCHEMA_ID__
	for _, l := range layers {
		if l.Document == nil {
			continue
		}
		if l.Document.Version > SchemaVersion || l.Document.Version < 0 {
			return res, &__RT__.ConfigError{
				Stage:  __RT__.StageValidate,
				Source: l.Document.HeaderSpan,
				Err:    fmt.Errorf("configuration version %d is newer than supported version %d", l.Document.Version, SchemaVersion),
			}
		}
		if rawSchemaID != "" && l.Document.Identity != schemaID && l.Document.Identity != rawSchemaID {
			return res, &__RT__.ConfigError{
				Stage:  __RT__.StageValidate,
				Source: l.Document.HeaderSpan,
				Err:    fmt.Errorf("expected config identity %q, got %q", schemaID, l.Document.Identity),
			}
		}
	}
	var warnings []__RT__.Diagnostic
	composeOpts := __RT__.CompositionOptions{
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
	if len(layers) == 1 && len(warnings) == 0 && !docHasComposeMutations(layers[0].Document) {
		effective = layers[0].Document.Clone()
	}
	res.Document = effective

	if !options.SkipEnrich {
		if err := Enrich(effective); err != nil {
			return res, fmt.Errorf("enrichment failed: %w", err)
		}
	}
	if err := Validate(effective, options.Strict); err != nil {
		return res, err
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
	cfg, err := resolveWithOptions(ctx, effective, r, lookup, options.decoderOptions)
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

	for _, parser := range parsers {
		field := strings.ToLower(parser.Symbol[:1]) + parser.Symbol[1:]
		p("// With%s supplies the application-approved implementation for schema parser %q.\n", parser.Symbol, parser.Name)
		p("func With%s(parse %sFunc) LoadOption { return func(o *LoadOptions) { if parse==nil { o.optionErr=fmt.Errorf(%q); return }; if o.%sSet { o.optionErr=fmt.Errorf(%q); return }; o.%s=parse; o.%sSet=true } }\n", parser.Symbol, parser.Symbol, "nil parser "+parser.Name, field, "duplicate parser "+parser.Name, parser.Symbol, field)
	}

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

	for _, f := range s.RootFields {
		if f.InputOnly || f.RuntimeOnly || f.Default == nil {
			continue
		}
		ex, err := expressionWithPkg(f.Default, rtAlias)
		if err != nil {
			return err
		}
		p(`	if _, _, ok := d.Entry(%q); !ok {
		d.Items = append(d.Items, %s.Entry{Key: %q, Value: %s, Defaulted: true})
	}
`, f.Key, rtAlias, f.Key, ex)
	}

	for _, sec := range s.Sections {
		if sec.Repeated {
			p(`	for _, s := range d.Sections {
		if strings.HasPrefix(s.Name, %q) {
			enrichSection_%s(s)
		}
	}
	for _, group := range d.Sections {
		if group.Name == %q && group.Brace {
			for _, s := range group.Sections {
				enrichSection_%s(s)
			}
		}
	}
`, sec.Name+" ", sec.GoName, sec.Name, sec.GoName)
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
		enrichSection_%s(s)
	}
`, sec.Name, rtAlias, sec.Name, rtAlias, sec.GoName)
		}
	}
	p(`	return nil
}

`)
	for _, sec := range s.Sections {
		if err := emitSectionEnricher(b, sec, sec.GoName, rtAlias); err != nil {
			return err
		}
	}

	p(`func validateRepeatedIdentity(rawName, prefix, pathPrefix string, span %s.Span) (string, error) {
	ident := strings.TrimSpace(strings.TrimPrefix(rawName, prefix+" "))
	if ident == "" || strings.ContainsAny(ident, " \t") {
		return "", &%s.ConfigError{Stage: %s.StageValidate, Path: pathPrefix, Source: span, Err: fmt.Errorf("malformed repeated section identity in %%q", rawName)}
	}
	return ident, nil
}

`, rtAlias, rtAlias, rtAlias)

	for _, sec := range s.Sections {
		if err := emitSectionValidator(b, sec, sec.GoName, rtAlias); err != nil {
			return err
		}
	}

	// Validate function
	p(`// Validate checks that d conforms to the schema version and required fields.
// When strict is true, unknown sections and fields are rejected.
func Validate(d *%s.Document, strict bool) error {
	if d == nil {
		return fmt.Errorf("nil document")
	}
	if d.Version < 0 {
		return &%s.ConfigError{Stage: %s.StageValidate, Source: d.HeaderSpan, Err: fmt.Errorf("invalid configuration version")}
	}
	if d.Version > SchemaVersion {
		return &%s.ConfigError{Stage: %s.StageValidate, Source: d.HeaderSpan, Err: fmt.Errorf("configuration version %%d is newer than supported version %%d", d.Version, SchemaVersion)}
	}
`, rtAlias, rtAlias, rtAlias, rtAlias, rtAlias)

	if s.Identity != "" {
		schemaID := strings.TrimSuffix(s.Identity, "-schema")
		p(`	if d.Identity != %q && d.Identity != %q {
		return &%s.ConfigError{Stage: %s.StageValidate, Source: d.HeaderSpan, Err: fmt.Errorf("expected config identity %%q, got %%q", %q, d.Identity)}
	}
`, schemaID, s.Identity, rtAlias, rtAlias, schemaID)
	}

	p(`	for _, item := range d.Items {
		entry, ok := item.(%s.Entry)
		if !ok {
			continue
		}
		if entry.Anonymous {
			if strict {
				return &%s.ConfigError{Stage: %s.StageValidate, Source: entry.Span, Err: fmt.Errorf("unexpected anonymous entry at root")}
			}
			continue
		}
		switch entry.Key {
`, rtAlias, rtAlias, rtAlias)
	for _, f := range s.RootFields {
		if f.RuntimeOnly {
			p("\t\tcase %q:\n\t\t\treturn &%s.ConfigError{Stage: %s.StageValidate, Path: entry.Key, Source: entry.Span, Err: fmt.Errorf(\"field %%q is runtime-only and cannot be set in configuration\", entry.Key)}\n", f.Key, rtAlias, rtAlias)
		}
	}
	p(`		}
		if strict {
			switch entry.Key {
`)
	for _, f := range s.RootFields {
		if !f.RuntimeOnly {
			p("\t\t\tcase %q:\n", f.Key)
		}
	}
	p(`			default:
				return &%s.ConfigError{Stage: %s.StageValidate, Path: entry.Key, Source: entry.Span, Err: fmt.Errorf("unknown root field %%q", entry.Key)}
			}
		}
	}
`, rtAlias, rtAlias)

	for _, f := range s.RootFields {
		if f.Required {
			p(`	if e, _, ok := d.Entry(%q); !ok || e.Value == nil {
		return &%s.ConfigError{Stage: %s.StageValidate, Path: %q, Source: d.HeaderSpan, Err: fmt.Errorf("missing required root field %%q", %q)}
	}
`, f.Key, rtAlias, rtAlias, f.Key, f.Key)
		}
	}

	for _, sec := range s.Sections {
		if !sec.Repeated {
			p("\tfound_%s := false\n\t_ = found_%s\n", sec.GoName, sec.GoName)
		}
	}

	p(`	for _, sNode := range d.Sections {
		switch {
`)
	for _, sec := range s.Sections {
		if sec.Repeated {
			p("\t\tcase strings.HasPrefix(sNode.Name, %q):\n", sec.Name+" ")
			p("\t\t\tident, err := validateRepeatedIdentity(sNode.Name, %q, %q, sNode.Span)\n\t\t\tif err != nil { return err }\n", sec.Name, sec.Name)
			p("\t\t\tsecPath := %q + \".\" + ident\n", sec.Name)
			p("\t\t\tif err := validateSection_%s(sNode, secPath, strict); err != nil { return err }\n", sec.GoName)

			p("\t\tcase sNode.Name == %q:\n", sec.Name)
			p("\t\t\tif !sNode.Brace {\n\t\t\t\treturn &%s.ConfigError{Stage: %s.StageValidate, Path: %q, Source: sNode.Span, Err: fmt.Errorf(\"repeated section %%q requires a named instance\", %q)}\n\t\t\t}\n", rtAlias, rtAlias, sec.Name, sec.Name)
			p("\t\t\tfor _, item := range sNode.Items {\n\t\t\t\tif entry, ok := item.(%s.Entry); ok {\n\t\t\t\t\treturn &%s.ConfigError{Stage: %s.StageValidate, Path: %q + \".\" + entry.Key, Source: entry.Span, Err: fmt.Errorf(\"repeated section %%q requires a named instance before field %%q\", %q, entry.Key)}\n\t\t\t\t}\n\t\t\t}\n", rtAlias, rtAlias, rtAlias, sec.Name, sec.Name)
			p("\t\t\tif len(sNode.Sections) == 0 {\n\t\t\t\treturn &%s.ConfigError{Stage: %s.StageValidate, Path: %q, Source: sNode.Span, Err: fmt.Errorf(\"repeated section %%q requires a named instance\", %q)}\n\t\t\t}\n", rtAlias, rtAlias, sec.Name, sec.Name)
			p("\t\t\tfor _, inst := range sNode.Sections {\n")
			p("\t\t\t\tif inst.Name == \"\" || strings.ContainsAny(inst.Name, \" \\t\") {\n\t\t\t\t\treturn &%s.ConfigError{Stage: %s.StageValidate, Path: %q, Source: inst.Span, Err: fmt.Errorf(\"malformed repeated section identity %%q for %%q\", inst.Name, %q)}\n\t\t\t\t}\n", rtAlias, rtAlias, sec.Name, sec.Name)
			p("\t\t\t\tsecPath := %q + \".\" + inst.Name\n", sec.Name)
			p("\t\t\t\tif err := validateSection_%s(inst, secPath, strict); err != nil { return err }\n", sec.GoName)
			p("\t\t\t}\n")
		} else {
			p("\t\tcase sNode.Name == %q:\n", sec.Name)
			p("\t\t\tfound_%s = true\n", sec.GoName)
			p("\t\t\tif err := validateSection_%s(sNode, %q, strict); err != nil { return err }\n", sec.GoName, sec.Name)
			p("\t\tcase strings.HasPrefix(sNode.Name, %q):\n", sec.Name+" ")
			p("\t\t\treturn &%s.ConfigError{Stage: %s.StageValidate, Path: %q, Source: sNode.Span, Err: fmt.Errorf(\"section %%q does not accept a named identity\", %q)}\n", rtAlias, rtAlias, sec.Name, sec.Name)
		}
	}
	p(`		default:
			if strict {
				return &%s.ConfigError{Stage: %s.StageValidate, Path: sNode.Name, Source: sNode.Span, Err: fmt.Errorf("unknown section %%q", sNode.Name)}
			}
		}
	}
`, rtAlias, rtAlias)

	for _, sec := range s.Sections {
		if !sec.Repeated {
			if reqRelPath, isReq := sectionRequiresPresence(sec); isReq {
				p(`	if !found_%s {
		return &%s.ConfigError{Stage: %s.StageValidate, Path: %q + "." + %q, Source: d.HeaderSpan, Err: fmt.Errorf("missing required section %%q", %q)}
	}
`, sec.GoName, rtAlias, rtAlias, sec.Name, reqRelPath, sec.Name)
			}
		}
	}
	p("\treturn nil\n}\n\n")

	// Inspect functions
	p(`// Inspect returns a redacted copy of d where sensitive literals and calls are redacted.
func Inspect(d *%s.Document) *%s.Document {
	if d == nil {
		return nil
	}
	cloned := d.Clone()
	for i, item := range cloned.Items {
		if entry, ok := item.(%s.Entry); ok {
			if IsSensitive("", entry.Key) {
				entry.Value = %s.Literal{Value: "[REDACTED]"}
				cloned.Items[i] = entry
			}
		}
	}
`, rtAlias, rtAlias, rtAlias, rtAlias)
	for _, sec := range s.Sections {
		if sec.Repeated {
			p(`	for _, s := range cloned.Sections {
		if strings.HasPrefix(s.Name, %q) {
			inspectSection_%s(s)
		}
		if s.Name == %q && s.Brace {
			for _, inst := range s.Sections {
				inspectSection_%s(inst)
			}
		}
	}
`, sec.Name+" ", sec.GoName, sec.Name, sec.GoName)
		} else {
			p(`	for _, s := range cloned.Sections {
		if s.Name == %q {
			inspectSection_%s(s)
		}
	}
`, sec.Name, sec.GoName)
		}
	}
	p(`	return cloned
}

// InspectString formats the redacted document as a string suitable for logging.
func InspectString(d *%s.Document) string {
	if d == nil {
		return ""
	}
	return %s.Format(Inspect(d))
}

`, rtAlias, rtAlias)
	for _, sec := range s.Sections {
		if err := emitSectionInspector(b, sec, sec.GoName, rtAlias); err != nil {
			return err
		}
	}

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
	if section == "" || section == "." {
		switch key {
`)
	for _, f := range s.RootFields {
		p(`		case %q:
			return FieldMeta{
				Key: %q,
				Section: "",
				Required: %t,
				Sensitive: %t,
				InputOnly: %t,
				Writable: %t,
				Deprecated: %t,
			}, true
`, f.Key, f.Key, f.Required, f.Sensitive, f.InputOnly, !f.InputOnly && !f.RuntimeOnly, f.Deprecated)
	}
	p(`		}
		return FieldMeta{}, false
	}
	baseSection := normalizeSectionMetaPath(section)
	switch baseSection {
`)
	for _, sec := range s.Sections {
		emitFieldMetaSwitchCases(p, sec, "")
	}
	p(`	}
	return FieldMeta{}, false
}

func normalizeSectionMetaPath(section string) string {
	var tokens []string
	for _, part := range strings.Split(section, ".") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		tokens = append(tokens, strings.Fields(part)...)
	}
	if len(tokens) == 0 {
		return section
	}
	canonical := strings.Join(tokens, ".")
	if isDeclaredSectionPath(canonical) {
		return canonical
	}
`)
	for _, sec := range s.Sections {
		if sec.Repeated {
			p(`	if tokens[0] == %q && len(tokens) >= 2 {
		if len(tokens) == 2 {
			return %q
		}
		return %q + "." + strings.Join(tokens[2:], ".")
	}
`, sec.Name, sec.Name, sec.Name)
		}
	}
	p(`	return canonical
}

func isDeclaredSectionPath(sectionPath string) bool {
	switch sectionPath {
`)
	var emitDeclaredCases func(secs []m.SectionDefinition, parent string)
	emitDeclaredCases = func(secs []m.SectionDefinition, parent string) {
		for _, sec := range secs {
			full := sec.Name
			if parent != "" {
				full = parent + "." + sec.Name
			}
			p("\tcase %q:\n\t\treturn true\n", full)
			emitDeclaredCases(sec.Children, full)
		}
	}
	emitDeclaredCases(s.Sections, "")
	p(`	default:
		return false
	}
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

	for _, f := range s.RootFields {
		if f.InputOnly || f.RuntimeOnly || f.Deprecated {
			continue
		}
		for _, doc := range f.Documentation {
			p(`	d.Items = append(d.Items, %s.Comment{Kind: %s.DocumentationComment, Text: %q})
`, rtAlias, rtAlias, doc)
		}
		if len(f.Examples) > 0 && !f.Sensitive {
			p(`	d.Items = append(d.Items, %s.Comment{Kind: %s.DocumentationComment, Text: "Examples (inactive):"})
`, rtAlias, rtAlias)
			for _, ex := range f.Examples {
				p(`	d.Items = append(d.Items, %s.Comment{Kind: %s.DocumentationComment, Text: %q})
`, rtAlias, rtAlias, "  "+f.Key+" "+m.FormatExpr(ex))
			}
		}
		if f.Default != nil && !f.Sensitive {
			ex, err := expressionWithPkg(f.Default, rtAlias)
			if err != nil {
				return err
			}
			p(`	d.Set(%q, %s)
`, f.Key, ex)
		}
		p(`	d.Items = append(d.Items, %s.Blank{})
`, rtAlias)
	}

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
			if err := emitSampleSection(p, sec, "sec", rtAlias); err != nil {
				return err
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

func sectionRequiresPresence(sec m.SectionDefinition) (string, bool) {
	for _, f := range sec.Fields {
		if f.Required {
			return f.Key, true
		}
	}
	for _, ch := range sec.Children {
		if !ch.Repeated {
			if sub, ok := sectionRequiresPresence(ch); ok {
				return ch.Name + "." + sub, true
			}
		}
	}
	return "", false
}

func emitSectionEnricher(b *bytes.Buffer, sec m.SectionDefinition, prefix, rtAlias string) error {
	p := func(f string, a ...any) { fmt.Fprintf(b, f, a...) }
	p("func enrichSection_%s(s *%s.Section) {\n", prefix, rtAlias)
	for _, f := range sec.Fields {
		if f.InputOnly || f.RuntimeOnly || f.Default == nil {
			continue
		}
		ex, err := expressionWithPkg(f.Default, rtAlias)
		if err != nil {
			return err
		}
		p("\tif _, _, ok := s.Entry(%q); !ok {\n\t\ts.Items = append(s.Items, %s.Entry{Key: %q, Value: %s, Defaulted: true})\n\t}\n", f.Key, rtAlias, f.Key, ex)
	}
	for _, child := range sec.Children {
		childPrefix := prefix + child.GoName
		if child.Repeated {
			p("\tfor _, ch := range s.Sections {\n\t\tif strings.HasPrefix(ch.Name, %q) {\n\t\t\tenrichSection_%s(ch)\n\t\t}\n\t}\n", child.Name+" ", childPrefix)
			p("\tfor _, group := range s.Sections {\n\t\tif group.Name == %q && group.Brace {\n\t\t\tfor _, ch := range group.Sections {\n\t\t\t\tenrichSection_%s(ch)\n\t\t\t}\n\t\t}\n\t}\n", child.Name, childPrefix)
		} else {
			p("\tif ch := s.Section(%q); ch != nil {\n\t\tenrichSection_%s(ch)\n\t}\n", child.Name, childPrefix)
		}
	}
	p("}\n\n")
	for _, child := range sec.Children {
		if err := emitSectionEnricher(b, child, prefix+child.GoName, rtAlias); err != nil {
			return err
		}
	}
	return nil
}

func emitSectionValidator(b *bytes.Buffer, sec m.SectionDefinition, prefix, rtAlias string) error {
	p := func(f string, a ...any) { fmt.Fprintf(b, f, a...) }
	for _, child := range sec.Children {
		if err := emitSectionValidator(b, child, prefix+child.GoName, rtAlias); err != nil {
			return err
		}
	}
	p("func validateSection_%s(sNode *%s.Section, path string, strict bool) error {\n", prefix, rtAlias)
	p("\tif sNode == nil {\n\t\treturn nil\n\t}\n")
	p("\tfor _, item := range sNode.Items {\n")
	p("\t\tentry, ok := item.(%s.Entry)\n", rtAlias)
	p("\t\tif !ok {\n\t\t\tcontinue\n\t\t}\n")
	p("\t\tif entry.Anonymous {\n")
	p("\t\t\tif strict {\n\t\t\t\treturn &%s.ConfigError{Stage: %s.StageValidate, Path: path, Source: entry.Span, Err: fmt.Errorf(\"unexpected anonymous entry in section %%q\", path)}\n\t\t\t}\n\t\t\tcontinue\n", rtAlias, rtAlias)
	p("\t\t}\n")
	p("\t\tswitch entry.Key {\n")
	for _, f := range sec.Fields {
		if f.RuntimeOnly {
			p("\t\tcase %q:\n\t\t\treturn &%s.ConfigError{Stage: %s.StageValidate, Path: path + \".\" + entry.Key, Source: entry.Span, Err: fmt.Errorf(\"field %%q is runtime-only and cannot be set in configuration\", entry.Key)}\n", f.Key, rtAlias, rtAlias)
		}
	}
	p("\t\t}\n")
	p("\t\tif strict {\n\t\t\tswitch entry.Key {\n")
	for _, f := range sec.Fields {
		if !f.RuntimeOnly {
			p("\t\t\tcase %q:\n", f.Key)
		}
	}
	p("\t\t\tdefault:\n\t\t\t\treturn &%s.ConfigError{Stage: %s.StageValidate, Path: path + \".\" + entry.Key, Source: entry.Span, Err: fmt.Errorf(\"unknown field %%q in section %%q\", entry.Key, path)}\n\t\t\t}\n\t\t}\n", rtAlias, rtAlias)
	p("\t}\n")

	for _, f := range sec.Fields {
		if f.Required {
			p("\tif e, _, ok := sNode.Entry(%q); !ok || e.Value == nil {\n\t\treturn &%s.ConfigError{Stage: %s.StageValidate, Path: path + \".\" + %q, Source: sNode.Span, Err: fmt.Errorf(\"missing required field %%q\", path + \".\" + %q)}\n\t}\n",
				f.Key, rtAlias, rtAlias, f.Key, f.Key)
		}
	}

	for _, child := range sec.Children {
		if !child.Repeated {
			p("\tfound_%s := false\n\t_ = found_%s\n", prefix+child.GoName, prefix+child.GoName)
		}
	}

	p("\tfor _, childSec := range sNode.Sections {\n\t\tswitch {\n")
	for _, child := range sec.Children {
		childPrefix := prefix + child.GoName
		if child.Repeated {
			p("\t\tcase strings.HasPrefix(childSec.Name, %q):\n", child.Name+" ")
			p("\t\t\tident, err := validateRepeatedIdentity(childSec.Name, %q, path+\".\"+%q, childSec.Span)\n\t\t\tif err != nil { return err }\n", child.Name, child.Name)
			p("\t\t\tchildPath := path + \".\" + %q + \".\" + ident\n", child.Name)
			p("\t\t\tif err := validateSection_%s(childSec, childPath, strict); err != nil { return err }\n", childPrefix)

			p("\t\tcase childSec.Name == %q:\n", child.Name)
			p("\t\t\tif !childSec.Brace {\n\t\t\t\treturn &%s.ConfigError{Stage: %s.StageValidate, Path: path+\".\"+%q, Source: childSec.Span, Err: fmt.Errorf(\"repeated section %%q requires a named instance\", %q)}\n\t\t\t}\n", rtAlias, rtAlias, child.Name, child.Name)
			p("\t\t\tfor _, item := range childSec.Items {\n\t\t\t\tif entry, ok := item.(%s.Entry); ok {\n\t\t\t\t\treturn &%s.ConfigError{Stage: %s.StageValidate, Path: path + \".\" + %q + \".\" + entry.Key, Source: entry.Span, Err: fmt.Errorf(\"repeated section %%q requires a named instance before field %%q\", %q, entry.Key)}\n\t\t\t\t}\n\t\t\t}\n", rtAlias, rtAlias, rtAlias, child.Name, child.Name)
			p("\t\t\tif len(childSec.Sections) == 0 {\n\t\t\t\treturn &%s.ConfigError{Stage: %s.StageValidate, Path: path+\".\"+%q, Source: childSec.Span, Err: fmt.Errorf(\"repeated section %%q requires a named instance\", %q)}\n\t\t\t}\n", rtAlias, rtAlias, child.Name, child.Name)
			p("\t\t\tfor _, inst := range childSec.Sections {\n")
			p("\t\t\t\tif inst.Name == \"\" || strings.ContainsAny(inst.Name, \" \\t\") {\n\t\t\t\t\treturn &%s.ConfigError{Stage: %s.StageValidate, Path: path+\".\"+%q, Source: inst.Span, Err: fmt.Errorf(\"malformed repeated section identity %%q for %%q\", inst.Name, %q)}\n\t\t\t\t}\n", rtAlias, rtAlias, child.Name, child.Name)
			p("\t\t\t\tchildPath := path + \".\" + %q + \".\" + inst.Name\n", child.Name)
			p("\t\t\t\tif err := validateSection_%s(inst, childPath, strict); err != nil { return err }\n", childPrefix)
			p("\t\t\t}\n")
		} else {
			p("\t\tcase childSec.Name == %q:\n", child.Name)
			p("\t\t\tfound_%s = true\n", childPrefix)
			p("\t\t\tif err := validateSection_%s(childSec, path+\".\"+%q, strict); err != nil { return err }\n", childPrefix, child.Name)
			p("\t\tcase strings.HasPrefix(childSec.Name, %q):\n", child.Name+" ")
			p("\t\t\treturn &%s.ConfigError{Stage: %s.StageValidate, Path: path+\".\"+%q, Source: childSec.Span, Err: fmt.Errorf(\"section %%q does not accept a named identity\", %q)}\n", rtAlias, rtAlias, child.Name, child.Name)
		}
	}
	p("\t\tdefault:\n\t\t\tif strict {\n\t\t\t\tunknownPath := path + \".\" + childSec.Name\n\t\t\t\tif childSec.Name == \"\" { unknownPath = path }\n\t\t\t\treturn &%s.ConfigError{Stage: %s.StageValidate, Path: unknownPath, Source: childSec.Span, Err: fmt.Errorf(\"unknown section %%q in %%q\", childSec.Name, path)}\n\t\t\t}\n\t\t}\n\t}\n", rtAlias, rtAlias)

	for _, child := range sec.Children {
		if !child.Repeated {
			if reqRelPath, isReq := sectionRequiresPresence(child); isReq {
				childPrefix := prefix + child.GoName
				p("\tif !found_%s {\n\t\treturn &%s.ConfigError{Stage: %s.StageValidate, Path: path + \".\" + %q + \".\" + %q, Source: sNode.Span, Err: fmt.Errorf(\"missing required section %%q\", %q)}\n\t}\n",
					childPrefix, rtAlias, rtAlias, child.Name, reqRelPath, child.Name)
			}
		}
	}
	p("\treturn nil\n}\n\n")
	return nil
}

func emitFieldMetaSwitchCases(p func(string, ...any), sec m.SectionDefinition, parent string) {
	full := sec.Name
	if parent != "" {
		full = parent + "." + sec.Name
	}
	p("\tcase %q:\n\t\tswitch key {\n", full)
	for _, f := range sec.Fields {
		p("\t\tcase %q:\n\t\t\treturn FieldMeta{Key: %q, Section: %q, Required: %t, Sensitive: %t, InputOnly: %t, Writable: %t, Deprecated: %t}, true\n",
			f.Key, f.Key, full, f.Required, f.Sensitive, f.InputOnly, !f.InputOnly && !f.RuntimeOnly, f.Deprecated)
	}
	p("\t\t}\n")
	for _, ch := range sec.Children {
		emitFieldMetaSwitchCases(p, ch, full)
	}
}

func emitSectionInspector(b *bytes.Buffer, sec m.SectionDefinition, prefix, rtAlias string) error {
	p := func(f string, a ...any) { fmt.Fprintf(b, f, a...) }
	p("func inspectSection_%s(s *%s.Section) {\n", prefix, rtAlias)
	p("\tif s == nil {\n\t\treturn\n\t}\n")
	for _, f := range sec.Fields {
		if f.Sensitive {
			p("\tfor i, item := range s.Items {\n")
			p("\t\tif entry, ok := item.(%s.Entry); ok && entry.Key == %q {\n", rtAlias, f.Key)
			p("\t\t\tentry.Value = %s.Literal{Value: \"[REDACTED]\"}\n", rtAlias)
			p("\t\t\ts.Items[i] = entry\n")
			p("\t\t}\n\t}\n")
		}
	}
	for _, child := range sec.Children {
		childPrefix := prefix + child.GoName
		if child.Repeated {
			p("\tfor _, ch := range s.Sections {\n\t\tif strings.HasPrefix(ch.Name, %q) {\n\t\t\tinspectSection_%s(ch)\n\t\t}\n\t}\n", child.Name+" ", childPrefix)
			p("\tfor _, group := range s.Sections {\n\t\tif group.Name == %q && group.Brace {\n\t\t\tfor _, ch := range group.Sections {\n\t\t\t\tinspectSection_%s(ch)\n\t\t\t}\n\t\t}\n\t}\n", child.Name, childPrefix)
		} else {
			p("\tfor _, ch := range s.Sections {\n\t\tif ch.Name == %q {\n\t\t\tinspectSection_%s(ch)\n\t\t}\n\t}\n", child.Name, childPrefix)
		}
	}
	p("}\n\n")
	for _, child := range sec.Children {
		if err := emitSectionInspector(b, child, prefix+child.GoName, rtAlias); err != nil {
			return err
		}
	}
	return nil
}

func emitSampleSection(p func(string, ...any), sec m.SectionDefinition, secVar, rtAlias string) error {
	for _, doc := range sec.Documentation {
		p("\t\t%s.Items = append(%s.Items, %s.Comment{Kind: %s.DocumentationComment, Text: %q})\n", secVar, secVar, rtAlias, rtAlias, doc)
	}
	if len(sec.Documentation) > 0 {
		p("\t\t%s.Items = append(%s.Items, %s.Blank{})\n", secVar, secVar, rtAlias)
	}
	for _, f := range sec.Fields {
		if f.InputOnly || f.RuntimeOnly || f.Deprecated {
			continue
		}
		for _, doc := range f.Documentation {
			p("\t\t%s.Items = append(%s.Items, %s.Comment{Kind: %s.DocumentationComment, Text: %q})\n", secVar, secVar, rtAlias, rtAlias, doc)
		}
		if len(f.Examples) > 0 && !f.Sensitive {
			p("\t\t%s.Items = append(%s.Items, %s.Comment{Kind: %s.DocumentationComment, Text: \"Examples (inactive):\"})\n", secVar, secVar, rtAlias, rtAlias)
			for _, ex := range f.Examples {
				formatted := m.FormatExpr(ex)
				p("\t\t%s.Items = append(%s.Items, %s.Comment{Kind: %s.DocumentationComment, Text: \"  \" + %q + \" \" + %q})\n", secVar, secVar, rtAlias, rtAlias, f.Key, formatted)
			}
		}
		if f.Default != nil && !f.Sensitive {
			ex, err := expressionWithPkg(f.Default, rtAlias)
			if err != nil {
				return err
			}
			p("\t\t%s.Set(%q, %s)\n", secVar, f.Key, ex)
		}
		p("\t\t%s.Items = append(%s.Items, %s.Blank{})\n", secVar, secVar, rtAlias)
	}
	for _, child := range sec.Children {
		names := []string{child.Name}
		if child.Repeated {
			names = nil
			for _, exName := range child.ExampleNames {
				names = append(names, child.Name+" "+exName)
			}
			if len(names) == 0 {
				names = append(names, child.Name+" default")
			}
		}
		for _, name := range names {
			childVar := "ch_" + child.GoName
			p("\t\t{\n\t\t\t%s := &%s.Section{Name: %q}\n", childVar, rtAlias, name)
			if err := emitSampleSection(p, child, childVar, rtAlias); err != nil {
				return err
			}
			p("\t\t\t%s.AddSection(%s)\n\t\t\t%s.Items = append(%s.Items, %s.Blank{})\n\t\t}\n", secVar, childVar, secVar, secVar, rtAlias)
		}
	}
	return nil
}

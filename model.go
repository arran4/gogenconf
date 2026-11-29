package gogenconf

import (
	"fmt"
	"strings"
)

// TypeKind classifies a node in the canonical recursive configuration IR.
type TypeKind string

const (
	KindScalar    TypeKind = "scalar"
	KindStruct    TypeKind = "struct"
	KindMap       TypeKind = "map"
	KindSlice     TypeKind = "slice"
	KindPointer   TypeKind = "pointer"
	KindInterface TypeKind = "interface"
)

// ParserSpec describes a statically validated scalar/custom parser function
// matching func(string) T or func(string) (T, error).
type ParserSpec struct {
	FuncRef      string
	ImportPath   string
	FuncName     string
	ReturnsError bool
	Delimiter    string
	Span         Span
}

// FormatterSpec describes a statically validated reverse formatter function
// matching func(T) string or func(T) (string, error).
type FormatterSpec struct {
	FuncRef      string
	ImportPath   string
	FuncName     string
	ReturnsError bool
	Span         Span
}

// InitializerSpec describes a statically validated value initializer function
// matching func() T or func() (T, error).
type InitializerSpec struct {
	FuncRef      string
	ImportPath   string
	FuncName     string
	ReturnsError bool
	Span         Span
}

// InterfaceImpl associates a concrete Go implementation and native qualifier name
// with a KindInterface TypeModel.
type InterfaceImpl struct {
	Name   string
	GoType string
	Type   *TypeModel
	Span   Span
}

// FieldModel describes one configured or runtime-only field on a KindStruct TypeModel.
type FieldModel struct {
	Key                 string
	Aliases             []string
	GoName              string
	Type                *TypeModel
	Default             Expr
	Examples            []Expr
	Documentation       []string
	Required            bool
	Sensitive           bool
	RuntimeOnly         bool
	InputOnly           bool
	Deprecated          bool
	Policy              ResolutionPolicy
	Environment         string
	EnvironmentNonEmpty bool
	Parser              *ParserSpec
	KeyParser           *ParserSpec
	Formatter           *FormatterSpec
	Initializer         *InitializerSpec
	Span                Span
}

// TypeModel recursively describes the expected Go configuration shape for a value.
type TypeModel struct {
	Kind            TypeKind
	GoType          string
	GoName          string
	ImportPath      string
	Documentation   []string
	Fields          []FieldModel
	KeyType         *TypeModel
	ElemType        *TypeModel
	Implementations []InterfaceImpl
	Parser          *ParserSpec
	Formatter       *FormatterSpec
	Initializer     *InitializerSpec
	Repeated        bool
	ExampleNames    []string
	Span            Span
}

// Model is the canonical intermediate generation model consumed by grammar,
// parser, codegen, docs, and schema inspection commands.
type Model struct {
	Identity         string
	Version          int
	Package          string
	Source           string
	Root             *TypeModel
	TypeParsers      map[string]*ParserSpec
	TypeFormatters   map[string]*FormatterSpec
	TypeInitializers map[string]*InitializerSpec
	Imports          map[string]string
}

// EffectiveParser returns the highest-precedence parser for field f / type t:
// field-level > type-level (t.Parser) > model registry (m.TypeParsers[t.GoType]).
func (m *Model) EffectiveParser(f *FieldModel, t *TypeModel) *ParserSpec {
	if f != nil && f.Parser != nil {
		return f.Parser
	}
	if t != nil && t.Parser != nil {
		return t.Parser
	}
	if m != nil && t != nil && t.GoType != "" && m.TypeParsers != nil {
		if p := m.TypeParsers[t.GoType]; p != nil {
			return p
		}
	}
	return nil
}

// EffectiveFormatter returns the highest-precedence formatter for field f / type t:
// field-level > type-level (t.Formatter) > model registry (m.TypeFormatters[t.GoType]).
func (m *Model) EffectiveFormatter(f *FieldModel, t *TypeModel) *FormatterSpec {
	if f != nil && f.Formatter != nil {
		return f.Formatter
	}
	if t != nil && t.Formatter != nil {
		return t.Formatter
	}
	if m != nil && t != nil && t.GoType != "" && m.TypeFormatters != nil {
		if fm := m.TypeFormatters[t.GoType]; fm != nil {
			return fm
		}
	}
	return nil
}

// EffectiveInitializer returns the highest-precedence initializer for field f / type t:
// field-level > type-level (t.Initializer) > model registry (m.TypeInitializers[t.GoType]).
func (m *Model) EffectiveInitializer(f *FieldModel, t *TypeModel) *InitializerSpec {
	if f != nil && f.Initializer != nil {
		return f.Initializer
	}
	if t != nil && t.Initializer != nil {
		return t.Initializer
	}
	if m != nil && t != nil && t.GoType != "" && m.TypeInitializers != nil {
		if initSpec := m.TypeInitializers[t.GoType]; initSpec != nil {
			return initSpec
		}
	}
	return nil
}

// LookupField resolves a field by its canonical Key first, then by Aliases,
// automatically unwrapping KindPointer wrappers.
func (t *TypeModel) LookupField(name string) *FieldModel {
	if t == nil {
		return nil
	}
	if t.Kind == KindPointer && t.ElemType != nil {
		return t.ElemType.LookupField(name)
	}
	for i := range t.Fields {
		if t.Fields[i].Key != "" && t.Fields[i].Key == name {
			return &t.Fields[i]
		}
	}
	for i := range t.Fields {
		for _, alias := range t.Fields[i].Aliases {
			if alias == name {
				return &t.Fields[i]
			}
		}
	}
	return nil
}

// LookupImpl resolves a concrete interface implementation by its qualifier Name,
// falling back to exact GoType match.
func (t *TypeModel) LookupImpl(name string) *InterfaceImpl {
	if t == nil || name == "" {
		return nil
	}
	for i := range t.Implementations {
		if t.Implementations[i].Name == name {
			return &t.Implementations[i]
		}
	}
	for i := range t.Implementations {
		if t.Implementations[i].GoType == name {
			return &t.Implementations[i]
		}
	}
	return nil
}

// Validate checks structural invariants across the canonical recursive Model.
func (m *Model) Validate() error {
	if m == nil {
		return fmt.Errorf("nil configuration model")
	}
	if m.Version < 1 {
		return fmt.Errorf("configuration model requires positive version, got %d", m.Version)
	}
	if m.Root == nil {
		return fmt.Errorf("configuration model missing Root type")
	}
	if m.Root.Kind != KindStruct {
		return fmt.Errorf("configuration model Root must have KindStruct, got %q", m.Root.Kind)
	}
	for goType, p := range m.TypeParsers {
		if err := validateParserSpec(p, "type parser "+goType); err != nil {
			return err
		}
	}
	for goType, f := range m.TypeFormatters {
		if err := validateFormatterSpec(f, "type formatter "+goType); err != nil {
			return err
		}
	}
	for goType, in := range m.TypeInitializers {
		if err := validateInitializerSpec(in, "type initializer "+goType); err != nil {
			return err
		}
	}
	visited := map[*TypeModel]bool{}
	return validateTypeModel(m.Root, "root", visited)
}

func validateParserSpec(p *ParserSpec, ctx string) error {
	if p == nil {
		return nil
	}
	if strings.TrimSpace(p.FuncName) == "" {
		return &ConfigError{
			Stage:  StageValidate,
			Source: p.Span,
			Err:    fmt.Errorf("%s: parser spec missing FuncName", ctx),
		}
	}
	return nil
}

func validateFormatterSpec(f *FormatterSpec, ctx string) error {
	if f == nil {
		return nil
	}
	if strings.TrimSpace(f.FuncName) == "" {
		return &ConfigError{
			Stage:  StageValidate,
			Source: f.Span,
			Err:    fmt.Errorf("%s: formatter spec missing FuncName", ctx),
		}
	}
	return nil
}

func validateInitializerSpec(in *InitializerSpec, ctx string) error {
	if in == nil {
		return nil
	}
	if strings.TrimSpace(in.FuncName) == "" {
		return &ConfigError{
			Stage:  StageValidate,
			Source: in.Span,
			Err:    fmt.Errorf("%s: initializer spec missing FuncName", ctx),
		}
	}
	return nil
}

func validateTypeModel(t *TypeModel, path string, visited map[*TypeModel]bool) error {
	if t == nil {
		return fmt.Errorf("%s: nil TypeModel", path)
	}
	if visited[t] {
		return nil
	}
	visited[t] = true

	if err := validateParserSpec(t.Parser, path); err != nil {
		return err
	}
	if err := validateFormatterSpec(t.Formatter, path); err != nil {
		return err
	}
	if err := validateInitializerSpec(t.Initializer, path); err != nil {
		return err
	}

	switch t.Kind {
	case KindScalar:
		if strings.TrimSpace(t.GoType) == "" {
			return &ConfigError{
				Stage:  StageValidate,
				Path:   path,
				Source: t.Span,
				Err:    fmt.Errorf("scalar type missing GoType"),
			}
		}
	case KindStruct:
		names := map[string]string{}
		for i := range t.Fields {
			f := &t.Fields[i]
			fieldPath := path + "." + f.Key
			if f.Key == "" {
				fieldPath = fmt.Sprintf("%s.%s", path, f.GoName)
			}
			if f.Type == nil {
				if f.InputOnly {
					// InputOnly schema fields intentionally omit runtime Go types.
					goto validateSpecs
				}
				return &ConfigError{
					Stage:  StageValidate,
					Path:   fieldPath,
					Source: f.Span,
					Err:    fmt.Errorf("field missing Type"),
				}
			}
			if !f.RuntimeOnly && f.Key == "" {
				return &ConfigError{
					Stage:  StageValidate,
					Path:   fieldPath,
					Source: f.Span,
					Err:    fmt.Errorf("configured field missing Key"),
				}
			}
			if f.Key != "" {
				if prev, dup := names[f.Key]; dup {
					return &ConfigError{
						Stage:  StageValidate,
						Path:   fieldPath,
						Source: f.Span,
						Err:    fmt.Errorf("duplicate field key or colliding alias %q (conflicts with %s)", f.Key, prev),
					}
				}
				names[f.Key] = f.Key
			}
			for _, alias := range f.Aliases {
				if alias == "" {
					return &ConfigError{
						Stage:  StageValidate,
						Path:   fieldPath,
						Source: f.Span,
						Err:    fmt.Errorf("empty field alias"),
					}
				}
				if prev, dup := names[alias]; dup {
					return &ConfigError{
						Stage:  StageValidate,
						Path:   fieldPath,
						Source: f.Span,
						Err:    fmt.Errorf("duplicate or colliding alias %q (conflicts with %s)", alias, prev),
					}
				}
				names[alias] = f.Key
			}
			if err := validateTypeModel(f.Type, fieldPath, visited); err != nil {
				return err
			}
		validateSpecs:
			if err := validateParserSpec(f.Parser, fieldPath); err != nil {
				return err
			}
			if err := validateParserSpec(f.KeyParser, fieldPath+" key"); err != nil {
				return err
			}
			if err := validateFormatterSpec(f.Formatter, fieldPath); err != nil {
				return err
			}
			if err := validateInitializerSpec(f.Initializer, fieldPath); err != nil {
				return err
			}
		}
	case KindMap:
		if t.KeyType == nil {
			return &ConfigError{
				Stage:  StageValidate,
				Path:   path,
				Source: t.Span,
				Err:    fmt.Errorf("map type missing KeyType"),
			}
		}
		if t.ElemType == nil {
			return &ConfigError{
				Stage:  StageValidate,
				Path:   path,
				Source: t.Span,
				Err:    fmt.Errorf("map type missing ElemType"),
			}
		}
		if err := validateTypeModel(t.KeyType, path+"<key>", visited); err != nil {
			return err
		}
		if err := validateTypeModel(t.ElemType, path+"<val>", visited); err != nil {
			return err
		}
	case KindSlice:
		if t.ElemType == nil {
			return &ConfigError{
				Stage:  StageValidate,
				Path:   path,
				Source: t.Span,
				Err:    fmt.Errorf("slice type missing ElemType"),
			}
		}
		if err := validateTypeModel(t.ElemType, path+"[]", visited); err != nil {
			return err
		}
	case KindPointer:
		if t.ElemType == nil {
			return &ConfigError{
				Stage:  StageValidate,
				Path:   path,
				Source: t.Span,
				Err:    fmt.Errorf("pointer type missing ElemType"),
			}
		}
		if err := validateTypeModel(t.ElemType, "*"+path, visited); err != nil {
			return err
		}
	case KindInterface:
		seenImpls := map[string]bool{}
		if len(t.Implementations) == 0 {
			return &ConfigError{
				Stage:  StageValidate,
				Path:   path,
				Source: t.Span,
				Err:    fmt.Errorf("interface type %q requires at least one registered concrete implementation", t.GoType),
			}
		}
		for _, impl := range t.Implementations {
			if strings.TrimSpace(impl.Name) == "" {
				return &ConfigError{
					Stage:  StageValidate,
					Path:   path,
					Source: impl.Span,
					Err:    fmt.Errorf("interface implementation missing Name"),
				}
			}
			if seenImpls[impl.Name] {
				return &ConfigError{
					Stage:  StageValidate,
					Path:   path,
					Source: impl.Span,
					Err:    fmt.Errorf("duplicate interface implementation name %q", impl.Name),
				}
			}
			seenImpls[impl.Name] = true
			if impl.Type == nil {
				return &ConfigError{
					Stage:  StageValidate,
					Path:   impl.Name + ":" + path,
					Source: impl.Span,
					Err:    fmt.Errorf("interface implementation %q missing Type", impl.Name),
				}
			}
			if err := validateTypeModel(impl.Type, impl.Name+":"+path, visited); err != nil {
				return err
			}
		}
	default:
		return &ConfigError{
			Stage:  StageValidate,
			Path:   path,
			Source: t.Span,
			Err:    fmt.Errorf("unsupported TypeKind %q", t.Kind),
		}
	}
	return nil
}

// ToModel converts a Schema into the canonical recursive intermediate Model.
func (s Schema) ToModel() (*Model, error) {
	version := s.Version
	if version <= 0 {
		version = 1
	}
	root := &TypeModel{
		Kind:   KindStruct,
		GoName: "Config",
		GoType: "Config",
		Fields: make([]FieldModel, 0, len(s.RootFields)+len(s.Sections)),
	}
	fieldToModel := func(f Field) FieldModel {
		var tm *TypeModel
		if f.GoType != "" {
			tm = schemaTypeToModel(f.GoType)
		} else if !f.InputOnly {
			tm = &TypeModel{Kind: KindScalar, GoType: "string"}
		}
		return FieldModel{
			Key:                 f.Key,
			GoName:              f.GoName,
			Type:                tm,
			Default:             CloneExpr(f.Default),
			Examples:            cloneExprs(f.Examples),
			Documentation:       append([]string(nil), f.Documentation...),
			Required:            f.Required,
			Sensitive:           f.Sensitive,
			RuntimeOnly:         f.RuntimeOnly,
			InputOnly:           f.InputOnly,
			Deprecated:          f.Deprecated,
			Policy:              f.Policy,
			Environment:         f.Environment,
			EnvironmentNonEmpty: f.EnvironmentNonEmpty,
		}
	}
	var secToField func(sec SectionDefinition) FieldModel
	secToField = func(sec SectionDefinition) FieldModel {
		fields := make([]FieldModel, 0, len(sec.Fields)+len(sec.Children))
		for _, f := range sec.Fields {
			fields = append(fields, fieldToModel(f))
		}
		for _, ch := range sec.Children {
			fields = append(fields, secToField(ch))
		}
		goName := sec.GoName
		if goName == "" {
			goName = exportIdentifier(sec.Name)
		}
		goType := sec.GoType
		if goType == "" {
			goType = goName + "Config"
		}
		structType := &TypeModel{
			Kind:          KindStruct,
			GoType:        goType,
			GoName:        goName,
			Documentation: append([]string(nil), sec.Documentation...),
			Fields:        fields,
			Repeated:      sec.Repeated,
			ExampleNames:  append([]string(nil), sec.ExampleNames...),
		}
		fieldType := structType
		if sec.Repeated {
			fieldType = &TypeModel{
				Kind:          KindMap,
				GoType:        "map[string]" + goType,
				KeyType:       &TypeModel{Kind: KindScalar, GoType: "string"},
				ElemType:      structType,
				Repeated:      true,
				Documentation: append([]string(nil), sec.Documentation...),
				ExampleNames:  append([]string(nil), sec.ExampleNames...),
			}
		}
		return FieldModel{
			Key:           sec.Name,
			GoName:        goName,
			Type:          fieldType,
			Documentation: append([]string(nil), sec.Documentation...),
		}
	}
	for _, f := range s.RootFields {
		root.Fields = append(root.Fields, fieldToModel(f))
	}
	for _, sec := range s.Sections {
		root.Fields = append(root.Fields, secToField(sec))
	}

	m := &Model{
		Identity:         s.Identity,
		Version:          version,
		Root:             root,
		TypeParsers:      map[string]*ParserSpec{},
		TypeFormatters:   map[string]*FormatterSpec{},
		TypeInitializers: map[string]*InitializerSpec{},
		Imports:          map[string]string{},
	}
	if err := m.Validate(); err != nil {
		return nil, err
	}
	return m, nil
}

func cloneExprs(exprs []Expr) []Expr {
	if len(exprs) == 0 {
		return nil
	}
	out := make([]Expr, len(exprs))
	for i, e := range exprs {
		out[i] = CloneExpr(e)
	}
	return out
}

func schemaTypeToModel(goType string) *TypeModel {
	trimmed := strings.TrimSpace(goType)
	if keyType, elemType, ok := ParseMapType(trimmed); ok {
		resolved := "map[" + keyType + "]" + elemType
		return &TypeModel{
			Kind:     KindMap,
			GoType:   resolved,
			KeyType:  schemaTypeToModel(keyType),
			ElemType: schemaTypeToModel(elemType),
		}
	}
	if strings.HasPrefix(trimmed, "[]") && !strings.HasPrefix(trimmed, "[]byte") {
		elem := strings.TrimSpace(trimmed[2:])
		return &TypeModel{
			Kind:     KindSlice,
			GoType:   "[]" + elem,
			ElemType: schemaTypeToModel(elem),
		}
	}
	if strings.HasPrefix(trimmed, "*") && len(trimmed) > 1 {
		elem := strings.TrimSpace(trimmed[1:])
		return &TypeModel{
			Kind:     KindPointer,
			GoType:   "*" + elem,
			ElemType: schemaTypeToModel(elem),
		}
	}
	return &TypeModel{
		Kind:   KindScalar,
		GoType: trimmed,
	}
}

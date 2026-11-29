package codegen

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"strings"

	m "github.com/arran4/gogenconf"
)

// SchemaFieldInfo describes a single configuration field within an inspected schema section.
type SchemaFieldInfo struct {
	Key           string   `json:"key"`
	GoName        string   `json:"go_name"`
	GoType        string   `json:"go_type"`
	Default       string   `json:"default,omitempty"`
	Examples      []string `json:"examples,omitempty"`
	Required      bool     `json:"required,omitempty"`
	Sensitive     bool     `json:"sensitive,omitempty"`
	InputOnly     bool     `json:"input_only,omitempty"`
	RuntimeOnly   bool     `json:"runtime_only,omitempty"`
	Deprecated    bool     `json:"deprecated,omitempty"`
	Policy        string   `json:"policy,omitempty"`
	Environment   string   `json:"environment,omitempty"`
	Documentation []string `json:"documentation,omitempty"`
}

// SchemaSectionInfo describes an inspected configuration section.
type SchemaSectionInfo struct {
	Name          string              `json:"name"`
	GoName        string              `json:"go_name"`
	GoType        string              `json:"go_type"`
	Repeated      bool                `json:"repeated,omitempty"`
	ExampleNames  []string            `json:"example_names,omitempty"`
	Documentation []string            `json:"documentation,omitempty"`
	Fields        []SchemaFieldInfo   `json:"fields"`
	Children      []SchemaSectionInfo `json:"children,omitempty"`
}

// SchemaInfo captures the full inspected schema metadata in a structured model.
type SchemaInfo struct {
	Identity   string              `json:"identity"`
	Version    int                 `json:"version"`
	RootFields []SchemaFieldInfo   `json:"root_fields,omitempty"`
	Sections   []SchemaSectionInfo `json:"sections"`
}

func inspectFieldInfo(f m.Field) SchemaFieldInfo {
	defStr := ""
	if f.Default != nil {
		defStr = m.FormatExpr(f.Default)
	}
	var exStrs []string
	for _, ex := range f.Examples {
		if ex != nil {
			exStrs = append(exStrs, m.FormatExpr(ex))
		}
	}
	return SchemaFieldInfo{
		Key:           f.Key,
		GoName:        f.GoName,
		GoType:        f.ResolvedGoType(),
		Default:       defStr,
		Examples:      exStrs,
		Required:      f.Required,
		Sensitive:     f.Sensitive,
		InputOnly:     f.InputOnly,
		RuntimeOnly:   f.RuntimeOnly,
		Deprecated:    f.Deprecated,
		Policy:        string(f.Policy),
		Environment:   f.Environment,
		Documentation: f.Documentation,
	}
}

func inspectSectionInfo(sec m.SectionDefinition) SchemaSectionInfo {
	secInfo := SchemaSectionInfo{
		Name:          sec.Name,
		GoName:        sec.GoName,
		GoType:        sec.GoType,
		Repeated:      sec.Repeated,
		ExampleNames:  sec.ExampleNames,
		Documentation: sec.Documentation,
	}
	for _, f := range sec.Fields {
		secInfo.Fields = append(secInfo.Fields, inspectFieldInfo(f))
	}
	for _, ch := range sec.Children {
		secInfo.Children = append(secInfo.Children, inspectSectionInfo(ch))
	}
	return secInfo
}

// InspectSchema extracts structured introspection metadata from a parsed Schema.
func InspectSchema(s *m.Schema) *SchemaInfo {
	if s == nil {
		return nil
	}

	info := &SchemaInfo{
		Identity: s.Identity,
		Version:  s.Version,
	}

	for _, f := range s.RootFields {
		info.RootFields = append(info.RootFields, inspectFieldInfo(f))
	}
	for _, sec := range s.Sections {
		info.Sections = append(info.Sections, inspectSectionInfo(sec))
	}

	return info
}

// InspectSchemaFile parses and validates a schema document, returning its inspection metadata.
func InspectSchemaFile(path string) (*SchemaInfo, error) {
	s, err := LoadAndValidateSchema(path)
	if err != nil {
		return nil, err
	}
	return InspectSchema(s), nil
}

// LoadAndValidateSchema loads a declarative schema document and verifies generator constraints.
func LoadAndValidateSchema(path string) (*m.Schema, error) {
	if path == "" {
		return nil, fmt.Errorf("schema file path required")
	}

	var s *m.Schema
	var err error
	if path == "-" {
		s, err = m.ParseSchemaNamed(os.Stdin, "stdin")
		if err != nil {
			return nil, fmt.Errorf("parse schema from stdin: %w", err)
		}
	} else {
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("read schema file %s: %w", path, err)
		}
		s, err = m.ParseSchemaNamed(bytes.NewReader(data), path)
		if err != nil {
			return nil, fmt.Errorf("parse schema %s: %w", path, err)
		}
	}

	if err := Validate(*s); err != nil {
		return nil, fmt.Errorf("validate schema: %w", err)
	}

	return s, nil
}

func writeFieldInfoText(b *strings.Builder, indent string, f SchemaFieldInfo) {
	var flags []string
	if f.Required {
		flags = append(flags, "required")
	}
	if f.Sensitive {
		flags = append(flags, "sensitive")
	}
	if f.RuntimeOnly {
		flags = append(flags, "runtime_only")
	}
	if f.InputOnly {
		flags = append(flags, "input_only")
	}
	if f.Deprecated {
		flags = append(flags, "deprecated")
	}
	if f.Policy != "" {
		flags = append(flags, "policy="+f.Policy)
	}
	if f.Environment != "" {
		flags = append(flags, "env="+f.Environment)
	}

	flagStr := ""
	if len(flags) > 0 {
		flagStr = " [" + strings.Join(flags, ", ") + "]"
	}

	defStr := ""
	if f.Default != "" {
		defStr = fmt.Sprintf(" (default: %s)", f.Default)
	}

	fmt.Fprintf(b, "%s  • %s -> %s: %s%s%s\n", indent, f.Key, f.GoName, f.GoType, defStr, flagStr)

	for _, doc := range f.Documentation {
		fmt.Fprintf(b, "%s      ## %s\n", indent, doc)
	}
	for _, ex := range f.Examples {
		fmt.Fprintf(b, "%s      example: %s\n", indent, ex)
	}
}

func writeSectionInfoText(b *strings.Builder, indent string, sec SchemaSectionInfo) {
	rep := ""
	if sec.Repeated {
		rep = " [repeated]"
	}
	fmt.Fprintf(b, "%sSection: %s (Go: %s %s)%s\n", indent, sec.Name, sec.GoName, sec.GoType, rep)
	for _, doc := range sec.Documentation {
		fmt.Fprintf(b, "%s  ## %s\n", indent, doc)
	}
	for _, f := range sec.Fields {
		writeFieldInfoText(b, indent, f)
	}
	for _, ch := range sec.Children {
		writeSectionInfoText(b, indent+"  ", ch)
	}
}

// FormatText formats the schema metadata into a concise, readable textual outline.
func (info *SchemaInfo) FormatText() string {
	if info == nil {
		return ""
	}

	var b strings.Builder
	id := info.Identity
	if id == "" {
		id = "(anonymous)"
	}
	fmt.Fprintf(&b, "Schema: %s (version %d)\n\n", id, info.Version)

	if len(info.RootFields) > 0 {
		fmt.Fprintf(&b, "Root Fields:\n")
		for _, f := range info.RootFields {
			writeFieldInfoText(&b, "", f)
		}
		fmt.Fprintln(&b)
	}

	for _, sec := range info.Sections {
		writeSectionInfoText(&b, "", sec)
		fmt.Fprintln(&b)
	}

	return b.String()
}

// JSON returns an indented JSON representation of the schema metadata.
func (info *SchemaInfo) JSON() ([]byte, error) {
	return json.MarshalIndent(info, "", "  ")
}

// ModelImplInfo describes a registered concrete interface implementation.
type ModelImplInfo struct {
	Name   string `json:"name"`
	GoType string `json:"go_type"`
}

// ModelFieldInfo describes a field on a canonical Model struct node.
type ModelFieldInfo struct {
	Key           string   `json:"key"`
	Aliases       []string `json:"aliases,omitempty"`
	GoName        string   `json:"go_name"`
	GoType        string   `json:"go_type"`
	Kind          string   `json:"kind"`
	KeyType       string   `json:"key_type,omitempty"`
	ElemType      string   `json:"elem_type,omitempty"`
	Default       string   `json:"default,omitempty"`
	Examples      []string `json:"examples,omitempty"`
	Required      bool     `json:"required,omitempty"`
	Sensitive     bool     `json:"sensitive,omitempty"`
	InputOnly     bool     `json:"input_only,omitempty"`
	RuntimeOnly   bool     `json:"runtime_only,omitempty"`
	Deprecated    bool     `json:"deprecated,omitempty"`
	Policy        string   `json:"policy,omitempty"`
	Environment   string   `json:"environment,omitempty"`
	Parser        string   `json:"parser,omitempty"`
	Formatter     string   `json:"formatter,omitempty"`
	Initializer   string   `json:"initializer,omitempty"`
	Documentation []string `json:"documentation,omitempty"`
}

// ModelTypeInfo describes a named struct or interface type in a canonical Model.
type ModelTypeInfo struct {
	GoType          string           `json:"go_type"`
	Kind            string           `json:"kind"`
	Package         string           `json:"package,omitempty"`
	Initializer     string           `json:"initializer,omitempty"`
	Implementations []ModelImplInfo  `json:"implementations,omitempty"`
	Documentation   []string         `json:"documentation,omitempty"`
	Fields          []ModelFieldInfo `json:"fields,omitempty"`
}

// ModelInfo captures structured introspection metadata for a canonical *m.Model.
type ModelInfo struct {
	Identity string          `json:"identity"`
	Version  int             `json:"version"`
	Package  string          `json:"package,omitempty"`
	RootType string          `json:"root_type"`
	Types    []ModelTypeInfo `json:"types"`
}

// LoadAndValidateModel discovers a canonical *m.Model from Go source (--go or
// auto-detected .go/dir) or loads/validates a standalone schema document.
func LoadAndValidateModel(goSource, rootType, schemaPath string) (*m.Model, error) {
	if goSource != "" || isGoInputPath(schemaPath) {
		src := goSource
		if src == "" {
			src = schemaPath
		}
		model, err := discoverProjectGoModel(src, rootType)
		if err != nil {
			return nil, err
		}
		if err := model.Validate(); err != nil {
			return nil, fmt.Errorf("validate model: %w", err)
		}
		return model, nil
	}

	s, err := LoadAndValidateSchema(schemaPath)
	if err != nil {
		return nil, err
	}
	model, err := s.ToModel()
	if err != nil {
		return nil, fmt.Errorf("convert schema to model: %w", err)
	}
	if err := model.Validate(); err != nil {
		return nil, fmt.Errorf("validate model: %w", err)
	}
	return model, nil
}

// InspectModelSource loads and inspects either a Go-first or standalone schema source.
func InspectModelSource(goSource, rootType, schemaPath string) (*ModelInfo, error) {
	model, err := LoadAndValidateModel(goSource, rootType, schemaPath)
	if err != nil {
		return nil, err
	}
	return InspectModel(model), nil
}

// InspectModel extracts cycle-safe structured metadata from a canonical *m.Model.
func InspectModel(model *m.Model) *ModelInfo {
	if model == nil || model.Root == nil {
		return nil
	}
	info := &ModelInfo{
		Identity: model.Identity,
		Version:  model.Version,
		Package:  model.Package,
		RootType: model.Root.GoType,
	}

	visited := map[*m.TypeModel]bool{}
	var walk func(tm *m.TypeModel)
	walk = func(tm *m.TypeModel) {
		if tm == nil || visited[tm] {
			return
		}
		visited[tm] = true

		switch tm.Kind {
		case m.KindPointer, m.KindSlice:
			walk(tm.ElemType)
			return
		case m.KindMap:
			walk(tm.KeyType)
			walk(tm.ElemType)
			return
		case m.KindInterface:
			ti := ModelTypeInfo{
				GoType:        tm.GoType,
				Kind:          "interface",
				Package:       tm.ImportPath,
				Documentation: tm.Documentation,
			}
			for _, impl := range tm.Implementations {
				ti.Implementations = append(ti.Implementations, ModelImplInfo{
					Name:   impl.Name,
					GoType: impl.GoType,
				})
			}
			info.Types = append(info.Types, ti)
			for _, impl := range tm.Implementations {
				walk(impl.Type)
			}
			return
		case m.KindStruct:
			ti := ModelTypeInfo{
				GoType:        tm.GoType,
				Kind:          "struct",
				Package:       tm.ImportPath,
				Documentation: tm.Documentation,
			}
			if initSpec := model.EffectiveInitializer(nil, tm); initSpec != nil {
				ti.Initializer = initSpec.FuncName
			}
			for _, f := range tm.Fields {
				fi := modelFieldInfo(model, f)
				ti.Fields = append(ti.Fields, fi)
			}
			info.Types = append(info.Types, ti)
			for _, f := range tm.Fields {
				walk(f.Type)
			}
		}
	}

	walk(model.Root)
	return info
}

func modelFieldInfo(model *m.Model, f m.FieldModel) ModelFieldInfo {
	fi := ModelFieldInfo{
		Key:           f.Key,
		Aliases:       f.Aliases,
		GoName:        f.GoName,
		Kind:          modelTypeKindName(f.Type),
		Required:      f.Required,
		Sensitive:     f.Sensitive,
		InputOnly:     f.InputOnly,
		RuntimeOnly:   f.RuntimeOnly,
		Deprecated:    f.Deprecated,
		Policy:        string(f.Policy),
		Environment:   f.Environment,
		Documentation: f.Documentation,
	}
	if f.Type != nil {
		fi.GoType = modelTypeExpr(f.Type)
		if f.Type.Kind == m.KindMap {
			fi.KeyType = modelTypeExpr(f.Type.KeyType)
			fi.ElemType = modelTypeExpr(f.Type.ElemType)
		} else if f.Type.Kind == m.KindSlice || f.Type.Kind == m.KindPointer {
			fi.ElemType = modelTypeExpr(f.Type.ElemType)
		}
	}
	if f.Default != nil && !f.Sensitive {
		fi.Default = m.FormatExpr(f.Default)
	}
	for _, ex := range f.Examples {
		if ex != nil && !f.Sensitive {
			fi.Examples = append(fi.Examples, m.FormatExpr(ex))
		}
	}
	if ps := model.EffectiveParser(&f, f.Type); ps != nil {
		fi.Parser = ps.FuncRef
	}
	if fs := model.EffectiveFormatter(&f, f.Type); fs != nil {
		fi.Formatter = fs.FuncRef
	}
	if is := model.EffectiveInitializer(&f, f.Type); is != nil {
		fi.Initializer = is.FuncRef
	}
	return fi
}

func modelTypeKindName(tm *m.TypeModel) string {
	if tm == nil {
		return "unknown"
	}
	switch tm.Kind {
	case m.KindScalar:
		return "scalar"
	case m.KindStruct:
		return "struct"
	case m.KindMap:
		return "map"
	case m.KindSlice:
		return "slice"
	case m.KindPointer:
		return "pointer"
	case m.KindInterface:
		return "interface"
	default:
		return fmt.Sprintf("kind(%s)", string(tm.Kind))
	}
}

func modelTypeExpr(tm *m.TypeModel) string {
	if tm == nil {
		return ""
	}
	switch tm.Kind {
	case m.KindPointer:
		return "*" + modelTypeExpr(tm.ElemType)
	case m.KindSlice:
		return "[]" + modelTypeExpr(tm.ElemType)
	case m.KindMap:
		return "map[" + modelTypeExpr(tm.KeyType) + "]" + modelTypeExpr(tm.ElemType)
	default:
		return tm.GoType
	}
}

// FormatText formats canonical *m.Model inspection metadata as readable outline text.
func (info *ModelInfo) FormatText() string {
	if info == nil {
		return ""
	}
	var b strings.Builder
	id := info.Identity
	if id == "" {
		id = "(anonymous)"
	}
	fmt.Fprintf(&b, "Model: %s (version %d, root %s)\n\n", id, info.Version, info.RootType)
	for _, t := range info.Types {
		fmt.Fprintf(&b, "Type: %s [%s]\n", t.GoType, t.Kind)
		for _, doc := range t.Documentation {
			fmt.Fprintf(&b, "  ## %s\n", doc)
		}
		for _, impl := range t.Implementations {
			fmt.Fprintf(&b, "  impl %s -> %s\n", impl.Name, impl.GoType)
		}
		for _, f := range t.Fields {
			var flags []string
			if len(f.Aliases) > 0 {
				flags = append(flags, "aliases="+strings.Join(f.Aliases, ","))
			}
			if f.Required {
				flags = append(flags, "required")
			}
			if f.Sensitive {
				flags = append(flags, "sensitive")
			}
			if f.RuntimeOnly {
				flags = append(flags, "runtime_only")
			}
			if f.InputOnly {
				flags = append(flags, "input_only")
			}
			if f.Deprecated {
				flags = append(flags, "deprecated")
			}
			if f.Parser != "" {
				flags = append(flags, "parser="+f.Parser)
			}
			if f.Formatter != "" {
				flags = append(flags, "formatter="+f.Formatter)
			}
			if f.Initializer != "" {
				flags = append(flags, "initializer="+f.Initializer)
			}
			flagStr := ""
			if len(flags) > 0 {
				flagStr = " [" + strings.Join(flags, ", ") + "]"
			}
			defStr := ""
			if f.Default != "" {
				defStr = fmt.Sprintf(" (default: %s)", f.Default)
			}
			fmt.Fprintf(&b, "  • %s -> %s: %s%s%s\n", f.Key, f.GoName, f.GoType, defStr, flagStr)
		}
		fmt.Fprintln(&b)
	}
	return b.String()
}

// JSON returns an indented JSON representation of canonical Model metadata.
func (info *ModelInfo) JSON() ([]byte, error) {
	return json.MarshalIndent(info, "", "  ")
}

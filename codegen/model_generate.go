package codegen

import (
	"bytes"
	"fmt"
	"go/format"
	"go/token"
	"sort"
	"strconv"
	"strings"

	m "github.com/arran4/gogenconf"
)

// GenerateFromModel generates a standalone, reflection-free Go configuration model
// and/or typed static binder directly from a canonical recursive *m.Model.
// External non-builtin types require explicitly registered parsers; no implicit
// external parser inference or gogenconf runtime imports are emitted when
// RuntimeImport is specified.
func GenerateFromModel(model *m.Model, opts Options) ([]byte, error) {
	if err := model.Validate(); err != nil {
		return nil, fmt.Errorf("invalid model: %w", err)
	}
	if !token.IsIdentifier(opts.Package) || opts.Package == "_" {
		return nil, fmt.Errorf("invalid package name %q", opts.Package)
	}
	if opts.LibraryImport == "" {
		opts.LibraryImport = "github.com/arran4/gogenconf"
	}
	rtImport := opts.LibraryImport
	rtAlias := "gogenconf"
	rtQual := "gogenconf."
	if opts.SamePackageRuntime {
		rtImport = ""
		rtAlias = ""
		rtQual = ""
	} else if opts.RuntimeImport != "" {
		rtImport = opts.RuntimeImport
		rtAlias = "nativeconfig"
		rtQual = "nativeconfig."
	}

	usedAlias := map[string]bool{"context": true, "errors": true, "fmt": true, "os": true, "reflect": true, "strconv": true, "strings": true, "time": true}
	if rtAlias != "" {
		usedAlias[rtAlias] = true
	}

	mg := &modelGenerator{
		model:     model,
		opts:      opts,
		rtAlias:   rtAlias,
		rtQual:    rtQual,
		rtImport:  rtImport,
		imports:   map[string]string{}, // importPath -> alias
		usedAlias: usedAlias,
		structIDs: map[*m.TypeModel]string{},
		ifaceIDs:  map[*m.TypeModel]string{},
	}
	if opts.ConfigImport != "" {
		mg.qual = "runtimeconfig."
		mg.usedAlias["runtimeconfig"] = true
	}

	if err := mg.collectAndValidate(model.Root, nil, "root", map[*m.TypeModel]bool{}); err != nil {
		return nil, err
	}

	return mg.render()
}

type modelGenerator struct {
	model     *m.Model
	opts      Options
	rtAlias   string
	rtQual    string
	rtImport  string
	qual      string
	imports   map[string]string
	usedAlias map[string]bool

	structOrder []*m.TypeModel
	structIDs   map[*m.TypeModel]string
	ifaceOrder  []*m.TypeModel
	ifaceIDs    map[*m.TypeModel]string
	ifaceImpls  map[string][]string // concrete GoType -> interface names implemented

	formatters []modelFormatterEntry
}

type modelFormatterEntry struct {
	funcName string
	goType   string
	spec     *m.FormatterSpec
}

func (mg *modelGenerator) registerImport(importPath string) string {
	if importPath == "" || (mg.model.Package != "" && importPath == mg.model.Package) {
		return ""
	}
	if alias, ok := mg.imports[importPath]; ok {
		return alias
	}
	base := importPath
	if idx := strings.LastIndexByte(importPath, '/'); idx >= 0 {
		base = importPath[idx+1:]
	}
	base = strings.ReplaceAll(base, "-", "_")
	if !token.IsIdentifier(base) {
		base = "pkg"
	}
	alias := base
	for n := 2; mg.usedAlias[alias]; n++ {
		alias = fmt.Sprintf("%s%d", base, n)
	}
	mg.usedAlias[alias] = true
	mg.imports[importPath] = alias
	return alias
}

func (mg *modelGenerator) qualifyFuncRef(importPath, funcName, fallbackRef string) string {
	if importPath == "" || (mg.model.Package != "" && importPath == mg.model.Package) {
		if mg.qual != "" {
			return mg.qual + funcName
		}
		return funcName
	}
	alias := mg.registerImport(importPath)
	if alias == "" {
		if fallbackRef != "" {
			return fallbackRef
		}
		return funcName
	}
	return alias + "." + funcName
}

func (mg *modelGenerator) resolveTypeExpr(goType, importPath string) string {
	trimmed := strings.TrimSpace(goType)
	if importPath != "" && (mg.model.Package == "" || importPath != mg.model.Package) {
		alias := mg.registerImport(importPath)
		prefix := ""
		rest := trimmed
		if strings.HasPrefix(rest, "*") {
			prefix = "*"
			rest = strings.TrimPrefix(rest, "*")
		}
		if dot := strings.LastIndexByte(rest, '.'); dot >= 0 {
			return prefix + alias + "." + rest[dot+1:]
		}
		return prefix + alias + "." + rest
	}
	if mg.qual == "" || isBuiltinGoTypeName(trimmed) {
		return trimmed
	}
	if strings.HasPrefix(trimmed, "*") {
		inner := strings.TrimPrefix(trimmed, "*")
		if isBuiltinGoTypeName(inner) || strings.Contains(inner, ".") {
			return trimmed
		}
		return "*" + mg.qual + inner
	}
	if strings.HasPrefix(trimmed, "[]") {
		if trimmed == "[]byte" {
			return "[]byte"
		}
		return "[]" + mg.resolveTypeExpr(strings.TrimPrefix(trimmed, "[]"), "")
	}
	if k, v, ok := m.ParseMapType(trimmed); ok {
		return "map[" + mg.resolveTypeExpr(k, "") + "]" + mg.resolveTypeExpr(v, "")
	}
	if strings.Contains(trimmed, ".") {
		return trimmed
	}
	return mg.qual + trimmed
}

func (mg *modelGenerator) fullGoType(tm *m.TypeModel) string {
	if tm == nil {
		return "string"
	}
	switch tm.Kind {
	case m.KindPointer:
		return "*" + mg.fullGoType(tm.ElemType)
	case m.KindSlice:
		return "[]" + mg.fullGoType(tm.ElemType)
	case m.KindMap:
		return "map[" + mg.fullGoType(tm.KeyType) + "]" + mg.fullGoType(tm.ElemType)
	default:
		return mg.resolveTypeExpr(tm.GoType, tm.ImportPath)
	}
}

func (mg *modelGenerator) isLocalType(tm *m.TypeModel) bool {
	if tm == nil {
		return false
	}
	return tm.ImportPath == "" || (mg.model.Package != "" && tm.ImportPath == mg.model.Package)
}

func (mg *modelGenerator) collectAndValidate(tm *m.TypeModel, ownerField *m.FieldModel, path string, seen map[*m.TypeModel]bool) error {
	if tm == nil {
		return nil
	}
	if seen[tm] {
		return nil
	}
	seen[tm] = true

	if p := mg.model.EffectiveParser(ownerField, tm); p != nil {
		if p.ImportPath != "" {
			mg.registerImport(p.ImportPath)
		}
	}
	if in := mg.model.EffectiveInitializer(ownerField, tm); in != nil {
		if in.ImportPath != "" {
			mg.registerImport(in.ImportPath)
		}
	}
	if fm := mg.model.EffectiveFormatter(ownerField, tm); fm != nil && ownerField != nil {
		if fm.ImportPath != "" {
			mg.registerImport(fm.ImportPath)
		}
		mg.formatters = append(mg.formatters, modelFormatterEntry{
			funcName: "Format_" + sanitizeGoIdent(path),
			goType:   mg.fullGoType(tm),
			spec:     fm,
		})
	}

	switch tm.Kind {
	case m.KindScalar:
		if !mg.isLocalType(tm) && tm.GoType != "time.Duration" && mg.model.EffectiveParser(ownerField, tm) == nil {
			return fmt.Errorf("%s: external type %s requires an explicit registered parser", path, tm.GoType)
		}
		if !mg.isLocalType(tm) {
			mg.registerImport(tm.ImportPath)
		}
	case m.KindStruct:
		if _, exists := mg.structIDs[tm]; !exists && mg.isLocalType(tm) {
			id := fmt.Sprintf("struct_%d", len(mg.structOrder))
			mg.structIDs[tm] = id
			mg.structOrder = append(mg.structOrder, tm)
		}
		for i := range tm.Fields {
			f := &tm.Fields[i]
			if f.InputOnly || f.RuntimeOnly {
				continue
			}
			fp := path + "." + f.Key
			if f.KeyParser != nil && f.KeyParser.ImportPath != "" {
				mg.registerImport(f.KeyParser.ImportPath)
			}
			if f.Formatter != nil && f.Type != nil && f.Type.Kind != m.KindScalar {
				if f.Formatter.ImportPath != "" {
					mg.registerImport(f.Formatter.ImportPath)
				}
				mg.formatters = append(mg.formatters, modelFormatterEntry{
					funcName: "Format_" + sanitizeGoIdent(fp),
					goType:   mg.fullGoType(f.Type),
					spec:     f.Formatter,
				})
			}
			if err := mg.collectAndValidate(f.Type, f, fp, seen); err != nil {
				return err
			}
		}
	case m.KindPointer, m.KindSlice:
		return mg.collectAndValidate(tm.ElemType, ownerField, path, seen)
	case m.KindMap:
		if err := mg.collectAndValidate(tm.KeyType, nil, path+"<key>", seen); err != nil {
			return err
		}
		return mg.collectAndValidate(tm.ElemType, ownerField, path+"<val>", seen)
	case m.KindInterface:
		if _, exists := mg.ifaceIDs[tm]; !exists && mg.isLocalType(tm) {
			id := fmt.Sprintf("iface_%d", len(mg.ifaceOrder))
			mg.ifaceIDs[tm] = id
			mg.ifaceOrder = append(mg.ifaceOrder, tm)
		}
		if mg.ifaceImpls == nil {
			mg.ifaceImpls = map[string][]string{}
		}
		for _, impl := range tm.Implementations {
			baseGo := strings.TrimPrefix(impl.GoType, "*")
			mg.ifaceImpls[baseGo] = append(mg.ifaceImpls[baseGo], sanitizeGoIdent(tm.GoType))
			if err := mg.collectAndValidate(impl.Type, nil, path+":"+impl.Name, seen); err != nil {
				return err
			}
		}
	}
	return nil
}

func (mg *modelGenerator) render() ([]byte, error) {
	var b bytes.Buffer
	p := func(f string, a ...any) { fmt.Fprintf(&b, f, a...) }

	p("// Code generated by gogenconf. DO NOT EDIT.\n\npackage %s\n\n", mg.opts.Package)
	p("import (\n")
	p("\t\"context\"\n")
	p("\t\"encoding\"\n")
	p("\t\"errors\"\n")
	p("\t\"fmt\"\n")
	p("\t\"os\"\n")
	p("\t\"strconv\"\n")
	p("\t\"strings\"\n")
	p("\t\"time\"\n")
	if mg.rtAlias != "" {
		p("\n\t%s %q\n", mg.rtAlias, mg.rtImport)
	}
	if mg.opts.ConfigImport != "" {
		p("\truntimeconfig %q\n", mg.opts.ConfigImport)
	}
	// Deterministic sorted extra imports.
	impPaths := make([]string, 0, len(mg.imports))
	for impPath := range mg.imports {
		impPaths = append(impPaths, impPath)
	}
	sort.Strings(impPaths)
	for _, impPath := range impPaths {
		p("\t%s %q\n", mg.imports[impPath], impPath)
	}
	p(")\n\n")
	p("var (\n\t_ = errors.New\n\t_ = os.LookupEnv\n\t_ = strconv.IntSize\n\t_ = strings.Join\n\t_ = time.Second\n)\n\n")
	p("var _ encoding.TextUnmarshaler\n\n")

	if mg.opts.ConfigImport == "" && !mg.opts.SkipModel {
		mg.emitModelTypes(&b)
	}
	mg.emitModelBinders(&b)
	mg.emitModelFormatters(&b)

	out := b.Bytes()
	formatted, err := format.Source(out)
	if err != nil {
		return nil, fmt.Errorf("format generated model code: %w\n%s", err, string(out))
	}
	return formatted, nil
}

func (mg *modelGenerator) emitModelTypes(b *bytes.Buffer) {
	p := func(f string, a ...any) { fmt.Fprintf(b, f, a...) }
	emittedTypes := map[string]bool{}

	for _, tm := range mg.ifaceOrder {
		if tm.GoType == "" || emittedTypes[tm.GoType] {
			continue
		}
		emittedTypes[tm.GoType] = true
		p("type %s interface {\n\tis%s()\n}\n\n", tm.GoType, sanitizeGoIdent(tm.GoType))
	}

	for _, tm := range mg.structOrder {
		name := tm.GoType
		if name == "" {
			name = tm.GoName
		}
		if name == "" || emittedTypes[name] {
			continue
		}
		emittedTypes[name] = true
		p("type %s struct {\n", name)
		for _, f := range tm.Fields {
			if f.InputOnly {
				continue
			}
			fieldType := mg.fullGoType(f.Type)
			if f.Policy == m.ProviderBacked {
				fieldType = mg.rtQual + "Provider[" + fieldType + "]"
			}
			p("\t%s %s\n", f.GoName, fieldType)
		}
		p("}\n\n")
		for _, ifaceTag := range mg.ifaceImpls[name] {
			p("func (%s) is%s() {}\n\n", name, ifaceTag)
		}
	}
}

func (mg *modelGenerator) emitModelBinders(b *bytes.Buffer) {
	p := func(f string, a ...any) { fmt.Fprintf(b, f, a...) }
	rootGoType := mg.resolveTypeExpr(mg.model.Root.GoType, mg.model.Root.ImportPath)

	p("// Bind resolves an unresolved native Document into %s without runtime reflection.\n", rootGoType)
	p("func Bind(ctx context.Context, d *%sDocument, r *%sRegistry, lookup %sLookupEnv) (%s, error) {\n", mg.rtQual, mg.rtQual, mg.rtQual, rootGoType)
	p("\tvar zero %s\n", rootGoType)
	p("\tif d == nil {\n\t\treturn zero, fmt.Errorf(\"nil document\")\n\t}\n")
	if mg.model.Version > 0 {
		p("\tif d.HasVersion && d.Version > %d {\n\t\treturn zero, fmt.Errorf(\"configuration version %%d exceeds supported version %d\", d.Version)\n\t}\n", mg.model.Version, mg.model.Version)
	}
	p("\tif r == nil {\n\t\tvar err error\n\t\tr, err = %sNewStandardRegistry()\n\t\tif err != nil {\n\t\t\treturn zero, fmt.Errorf(\"standard registry: %%w\", err)\n\t\t}\n\t}\n", mg.rtQual)
	p("\tif lookup == nil {\n\t\tlookup = os.LookupEnv\n\t}\n")
	p("\tsec := normalizeBindSection(&%sSection{Items: d.Items, Sections: d.Sections})\n", mg.rtQual)
	rootID := mg.structIDs[mg.model.Root]
	p("\tout, err := bind_%s(ctx, sec, \"\", r, lookup)\n", rootID)
	p("\tif err != nil {\n\t\treturn zero, err\n\t}\n")
	p("\tif s, ok := any(&out).(interface{ SanitizeConfig() error }); ok {\n\t\tif err := s.SanitizeConfig(); err != nil {\n\t\t\treturn zero, fmt.Errorf(\"sanitize config: %%w\", err)\n\t\t}\n\t}\n")
	p("\tif v, ok := any(&out).(interface{ ValidateConfig() error }); ok {\n\t\tif err := v.ValidateConfig(); err != nil {\n\t\t\treturn zero, fmt.Errorf(\"validate config: %%w\", err)\n\t\t}\n\t}\n")
	p("\treturn out, nil\n}\n\n")

	b.WriteString(strings.ReplaceAll(`func normalizeBindSection(src *__RT__Section) *__RT__Section {
	if src == nil {
		return nil
	}
	out := &__RT__Section{
		Name:          src.Name,
		TypeQualifier: src.TypeQualifier,
		Brace:         src.Brace,
		EmptyBrace:    src.EmptyBrace,
		Span:          src.Span,
	}
	findChild := func(parent *__RT__Section, name string) *__RT__Section {
		for _, s := range parent.Sections {
			if s.Name == name {
				return s
			}
		}
		return nil
	}
	for _, it := range src.Items {
		switch v := it.(type) {
		case __RT__Entry:
			if v.Anonymous || len(v.Path) <= 1 {
				out.Items = append(out.Items, v)
				continue
			}
			curr := out
			for i := 0; i < len(v.Path)-1; i++ {
				seg := v.Path[i]
				child := findChild(curr, seg.Name)
				if child == nil {
					child = &__RT__Section{Name: seg.Name, TypeQualifier: seg.TypeQualifier, Brace: true, Span: seg.Span}
					curr.Sections = append(curr.Sections, child)
					curr.Items = append(curr.Items, child)
				} else if seg.TypeQualifier != "" {
					child.TypeQualifier = seg.TypeQualifier
				}
				curr = child
			}
			leaf := v.Path[len(v.Path)-1]
			curr.Items = append(curr.Items, __RT__Entry{
				Key:           leaf.Name,
				TypeQualifier: leaf.TypeQualifier,
				Value:         v.Value,
				Span:          v.Span,
			})
		case *__RT__Section:
			if v.Name == "" {
				out.Sections = append(out.Sections, normalizeBindSection(v))
				out.Items = append(out.Items, normalizeBindSection(v))
				continue
			}
			norm := normalizeBindSection(v)
			if existing := findChild(out, v.Name); existing != nil {
				// Replace only if slice-like anonymous children; otherwise merge items sequentially.
				hasAnon := v.EmptyBrace
				for _, ci := range norm.Items {
					if ent, ok := ci.(__RT__Entry); ok && ent.Anonymous {
						hasAnon = true
						break
					}
					if cs, ok := ci.(*__RT__Section); ok && cs.Name == "" {
						hasAnon = true
						break
					}
				}
				if hasAnon {
					existing.Items = norm.Items
					existing.Sections = norm.Sections
					existing.EmptyBrace = norm.EmptyBrace
				} else {
					if norm.TypeQualifier != "" {
						existing.TypeQualifier = norm.TypeQualifier
					}
					existing.Items = append(existing.Items, norm.Items...)
					existing.Sections = append(existing.Sections, norm.Sections...)
					existing = normalizeBindSection(existing)
					for si, es := range out.Sections {
						if es.Name == v.Name {
							out.Sections[si] = existing
							break
						}
					}
					for ii, ei := range out.Items {
						if es, ok := ei.(*__RT__Section); ok && es.Name == v.Name {
							out.Items[ii] = existing
							break
						}
					}
				}
			} else {
				out.Sections = append(out.Sections, norm)
				out.Items = append(out.Items, norm)
			}
		}
	}
	return out
}

`, "__RT__", mg.rtQual))

	for _, tm := range mg.structOrder {
		mg.emitStructBinder(b, tm)
	}
	for _, tm := range mg.ifaceOrder {
		mg.emitInterfaceBinder(b, tm)
	}
}

func (mg *modelGenerator) emitStructBinder(b *bytes.Buffer, tm *m.TypeModel) {
	p := func(f string, a ...any) { fmt.Fprintf(b, f, a...) }
	sid := mg.structIDs[tm]
	structGoType := mg.resolveTypeExpr(tm.GoType, tm.ImportPath)

	p("func bind_%s(ctx context.Context, sec *%sSection, pathPrefix string, r *%sRegistry, lookup %sLookupEnv) (%s, error) {\n",
		sid, mg.rtQual, mg.rtQual, mg.rtQual, structGoType)
	if initSpec := mg.model.EffectiveInitializer(nil, tm); initSpec != nil {
		fn := mg.qualifyFuncRef(initSpec.ImportPath, initSpec.FuncName, initSpec.FuncRef)
		if initSpec.ReturnsError {
			p("\tout, initErr := %s()\n\tif initErr != nil {\n\t\treturn out, fmt.Errorf(\"initialize %%s: %%w\", pathPrefix, initErr)\n\t}\n", fn)
		} else {
			p("\tout := %s()\n", fn)
		}
	} else {
		p("\tvar out %s\n", structGoType)
	}
	p("\t_ = ctx\n\t_ = r\n\t_ = lookup\n\tif sec == nil {\n\t\treturn out, nil\n\t}\n")

	for idx, f := range tm.Fields {
		if f.InputOnly || f.RuntimeOnly {
			continue
		}
		mg.emitStructFieldBinding(b, f, idx)
	}

	p("\tif s, ok := any(&out).(interface{ SanitizeConfig() error }); ok {\n\t\tif err := s.SanitizeConfig(); err != nil {\n\t\t\treturn out, fmt.Errorf(\"sanitize %%s: %%w\", pathPrefix, err)\n\t\t}\n\t}\n")
	p("\tif v, ok := any(&out).(interface{ ValidateConfig() error }); ok {\n\t\tif err := v.ValidateConfig(); err != nil {\n\t\t\treturn out, fmt.Errorf(\"validate %%s: %%w\", pathPrefix, err)\n\t\t}\n\t}\n")
	p("\treturn out, nil\n}\n\n")
}

func (mg *modelGenerator) emitStructFieldBinding(b *bytes.Buffer, f m.FieldModel, idx int) {
	p := func(formatStr string, a ...any) { fmt.Fprintf(b, formatStr, a...) }
	keyLit := strconv.Quote(f.Key)
	keys := []string{f.Key}
	keys = append(keys, f.Aliases...)

	var entConds, secConds []string
	for _, k := range keys {
		entConds = append(entConds, fmt.Sprintf("ent.Key == %q", k))
		secConds = append(secConds, fmt.Sprintf("sub.Name == %q", k))
	}

	p("\t{\n")
	p("\t\tfound_%d := false\n", idx)
	p("\t\tfPath_%d := %s\n", idx, keyLit)
	p("\t\tif pathPrefix != \"\" {\n\t\t\tfPath_%d = pathPrefix + \".\" + %s\n\t\t}\n", idx, keyLit)
	p("\t\tvar ent_%d *%sEntry\n", idx, mg.rtQual)
	p("\t\tvar sub_%d *%sSection\n", idx, mg.rtQual)
	p("\t\t_ = ent_%d\n\t\t_ = sub_%d\n", idx, idx)
	p("\t\tfor _, item := range sec.Items {\n")
	p("\t\t\tswitch v := item.(type) {\n")
	p("\t\t\tcase %sEntry:\n", mg.rtQual)
	p("\t\t\t\tent := v\n")
	p("\t\t\t\tif !ent.Anonymous && (%s) {\n\t\t\t\t\tent_%d = &ent\n\t\t\t\t\tsub_%d = nil\n\t\t\t\t\tfound_%d = true\n\t\t\t\t}\n",
		strings.Join(entConds, " || "), idx, idx, idx)
	p("\t\t\tcase *%sSection:\n", mg.rtQual)
	p("\t\t\t\tsub := v\n")
	p("\t\t\t\tif %s {\n\t\t\t\t\tsub_%d = sub\n\t\t\t\t\tent_%d = nil\n\t\t\t\t\tfound_%d = true\n\t\t\t\t}\n",
		strings.Join(secConds, " || "), idx, idx, idx)
	p("\t\t\t}\n")
	p("\t\t}\n")

	if f.Environment != "" {
		p("\t\tif !found_%d && lookup != nil {\n", idx)
		p("\t\t\tif ev, ok := lookup(%q); ok", f.Environment)
		if f.EnvironmentNonEmpty {
			p(" && ev != \"\"")
		}
		p(" {\n")
		p("\t\t\t\teTmp := %sEntry{Key: %s, Value: %sLiteral{Value: ev}}\n", mg.rtQual, keyLit, mg.rtQual)
		p("\t\t\t\tent_%d = &eTmp\n\t\t\t\tfound_%d = true\n", idx, idx)
		p("\t\t\t}\n\t\t}\n")
	}

	if f.Default != nil {
		exCode, err := expressionWithPkg(f.Default, strings.TrimSuffix(mg.rtQual, "."))
		if err == nil {
			p("\t\tif !found_%d {\n", idx)
			p("\t\t\teDef := %sEntry{Key: %s, Value: %s, Defaulted: true}\n", mg.rtQual, keyLit, exCode)
			p("\t\t\tent_%d = &eDef\n\t\t\tfound_%d = true\n", idx, idx)
			p("\t\t}\n")
		}
	}

	if f.Required {
		p("\t\tif !found_%d {\n\t\t\treturn out, fmt.Errorf(\"missing required field %%s\", fPath_%d)\n\t\t}\n", idx, idx)
	}

	p("\t\tif found_%d {\n", idx)
	if f.Initializer != nil {
		fn := mg.qualifyFuncRef(f.Initializer.ImportPath, f.Initializer.FuncName, f.Initializer.FuncRef)
		if f.Initializer.ReturnsError {
			p("\t\t\tinitVal, initErr := %s()\n\t\t\tif initErr != nil {\n\t\t\t\treturn out, fmt.Errorf(\"initialize %%s: %%w\", fPath_%d, initErr)\n\t\t\t}\n\t\t\tout.%s = initVal\n", fn, idx, f.GoName)
		} else {
			p("\t\t\tout.%s = %s()\n", f.GoName, fn)
		}
	}
	valVar := fmt.Sprintf("val_%d", idx)
	mg.emitDecodeType(b, valVar, f.Type, &f, fmt.Sprintf("ent_%d", idx), fmt.Sprintf("sub_%d", idx), fmt.Sprintf("fPath_%d", idx), f.Sensitive, 3)
	p("\t\t\tif s, ok := any(&%s).(interface{ SanitizeConfig() error }); ok {\n", valVar)
	if f.Sensitive {
		p("\t\t\t\tif err := s.SanitizeConfig(); err != nil {\n\t\t\t\t\treturn out, fmt.Errorf(\"sanitize %%s: failed\", fPath_%d)\n\t\t\t\t}\n", idx)
	} else {
		p("\t\t\t\tif err := s.SanitizeConfig(); err != nil {\n\t\t\t\t\treturn out, fmt.Errorf(\"sanitize %%s: %%w\", fPath_%d, err)\n\t\t\t\t}\n", idx)
	}
	p("\t\t\t}\n")
	p("\t\t\tif v, ok := any(&%s).(interface{ ValidateConfig() error }); ok {\n", valVar)
	if f.Sensitive {
		p("\t\t\t\tif err := v.ValidateConfig(); err != nil {\n\t\t\t\t\treturn out, fmt.Errorf(\"validate %%s: failed\", fPath_%d)\n\t\t\t\t}\n", idx)
	} else {
		p("\t\t\t\tif err := v.ValidateConfig(); err != nil {\n\t\t\t\t\treturn out, fmt.Errorf(\"validate %%s: %%w\", fPath_%d, err)\n\t\t\t\t}\n", idx)
	}
	p("\t\t\t}\n")
	p("\t\t\tout.%s = %s\n", f.GoName, valVar)
	p("\t\t}\n")
	p("\t}\n")
}

func (mg *modelGenerator) emitDecodeType(b *bytes.Buffer, destVar string, tm *m.TypeModel, ownerField *m.FieldModel, entVar, secVar, pathVar string, sensitive bool, depth int) {
	p := func(formatStr string, a ...any) { fmt.Fprintf(b, formatStr, a...) }
	ind := strings.Repeat("\t", depth)
	goType := mg.fullGoType(tm)

	switch tm.Kind {
	case m.KindPointer:
		innerVar := destVar + "_elem"
		p("%svar %s %s\n", ind, destVar, goType)
		mg.emitDecodeType(b, innerVar, tm.ElemType, ownerField, entVar, secVar, pathVar, sensitive, depth)
		p("%s%s = &%s\n", ind, destVar, innerVar)

	case m.KindStruct:
		sid := mg.structIDs[tm]
		p("%sif %s == nil {\n", ind, secVar)
		p("%s\treturn out, fmt.Errorf(\"%%s: expected section block for %s\", %s)\n", ind, goType, pathVar)
		p("%s}\n", ind)
		p("%s%s, err := bind_%s(ctx, %s, %s, r, lookup)\n", ind, destVar, sid, secVar, pathVar)
		p("%sif err != nil {\n%s\treturn out, err\n%s}\n", ind, ind, ind)

	case m.KindInterface:
		iid := mg.ifaceIDs[tm]
		p("%sif %s == nil {\n", ind, secVar)
		p("%s\treturn out, fmt.Errorf(\"%%s: expected interface block for %s\", %s)\n", ind, goType, pathVar)
		p("%s}\n", ind)
		p("%s%s, err := bind_%s(ctx, %s, %s, r, lookup)\n", ind, destVar, iid, secVar, pathVar)
		p("%sif err != nil {\n%s\treturn out, err\n%s}\n", ind, ind, ind)

	case m.KindSlice:
		elemGo := mg.fullGoType(tm.ElemType)
		p("%svar %s %s\n", ind, destVar, goType)
		p("%sif %s != nil {\n", ind, secVar)
		p("%s\tidx_%d := 0\n", ind, depth)
		p("%s\tfor _, elItem := range %s.Items {\n", ind, secVar)
		p("%s\t\tswitch el := elItem.(type) {\n", ind)
		p("%s\t\tcase %sEntry:\n", ind, mg.rtQual)
		p("%s\t\t\tif !el.Anonymous {\n%s\t\t\t\tcontinue\n%s\t\t\t}\n", ind, ind, ind)
		p("%s\t\t\tePath := fmt.Sprintf(\"%%s[%%d]\", %s, idx_%d)\n", ind, pathVar, depth)
		p("%s\t\t\teCopy := el\n", ind)
		p("%s\t\t\t_ = eCopy\n", ind)
		p("%s\t\t\tvar emptySec *%sSection\n", ind, mg.rtQual)
		p("%s\t\t\t_ = emptySec\n", ind)
		elemVar := fmt.Sprintf("%s_el_%d", destVar, depth)
		if unwrapPtr(tm.ElemType).Kind == m.KindScalar || unwrapPtr(tm.ElemType).Kind == m.KindPointer {
			mg.emitDecodeType(b, elemVar, tm.ElemType, ownerField, "(&eCopy)", "emptySec", "ePath", sensitive, depth+3)
			p("%s\t\t\t%s = append(%s, %s)\n", ind, destVar, destVar, elemVar)
		} else {
			p("%s\t\t\treturn out, fmt.Errorf(\"%%s: expected structured block element\", ePath)\n", ind)
		}
		p("%s\t\t\tidx_%d++\n", ind, depth)
		p("%s\t\tcase *%sSection:\n", ind, mg.rtQual)
		p("%s\t\t\tePath := fmt.Sprintf(\"%%s[%%d]\", %s, idx_%d)\n", ind, pathVar, depth)
		p("%s\t\t\tvar nilEnt *%sEntry\n", ind, mg.rtQual)
		p("%s\t\t\t_ = nilEnt\n", ind)
		if fBase := unwrapPtr(tm.ElemType); fBase != nil && fBase.Kind != m.KindScalar {
			elemSecVar := fmt.Sprintf("%s_els_%d", destVar, depth)
			mg.emitDecodeType(b, elemSecVar, tm.ElemType, ownerField, "nilEnt", "el", "ePath", sensitive, depth+3)
			p("%s\t\t\t%s = append(%s, %s)\n", ind, destVar, destVar, elemSecVar)
		} else {
			p("%s\t\t\treturn out, fmt.Errorf(\"%%s: expected scalar slice element\", ePath)\n", ind)
		}
		p("%s\t\t\tidx_%d++\n", ind, depth)
		p("%s\t\t}\n", ind)
		p("%s\t}\n", ind)
		p("%s} else if %s != nil && %s.Value != nil {\n", ind, entVar, entVar)
		if unwrapPtr(tm.ElemType).Kind == m.KindScalar {
			p("%s\tswitch lv := %s.Value.(type) {\n", ind, entVar)
			p("%s\tcase %sList:\n", ind, mg.rtQual)
			p("%s\t\tfor li, lItem := range lv.Items {\n", ind)
			p("%s\t\t\tePath := fmt.Sprintf(\"%%s[%%d]\", %s, li)\n", ind, pathVar)
			p("%s\t\t\teItem := %sEntry{Value: lItem, Span: %sSpanOf(lItem)}\n", ind, mg.rtQual, mg.rtQual)
			p("%s\t\t\tvar emptySec *%sSection\n", ind, mg.rtQual)
			p("%s\t\t\t_ = emptySec\n", ind)
			listElemVar := fmt.Sprintf("%s_lel_%d", destVar, depth)
			mg.emitDecodeType(b, listElemVar, tm.ElemType, ownerField, "(&eItem)", "emptySec", "ePath", sensitive, depth+3)
			p("%s\t\t\t%s = append(%s, %s)\n", ind, destVar, destVar, listElemVar)
			p("%s\t\t}\n", ind)
			p("%s\tdefault:\n", ind)
			p("%s\t\tif lit, ok := %s.Value.(%sLiteral); ok {\n", ind, entVar, mg.rtQual)
			p("%s\t\t\tfor li, part := range strings.Split(lit.Value, \",\") {\n", ind)
			p("%s\t\t\t\tePath := fmt.Sprintf(\"%%s[%%d]\", %s, li)\n", ind, pathVar)
			p("%s\t\t\t\teItem := %sEntry{Value: %sLiteral{Value: strings.TrimSpace(part)}, Span: %s.Span}\n", ind, mg.rtQual, mg.rtQual, entVar)
			p("%s\t\t\t\tvar emptySec *%sSection\n", ind, mg.rtQual)
			p("%s\t\t\t\t_ = emptySec\n", ind)
			csvElemVar := fmt.Sprintf("%s_cel_%d", destVar, depth)
			mg.emitDecodeType(b, csvElemVar, tm.ElemType, ownerField, "(&eItem)", "emptySec", "ePath", sensitive, depth+4)
			p("%s\t\t\t\t%s = append(%s, %s)\n", ind, destVar, destVar, csvElemVar)
			p("%s\t\t\t}\n", ind)
			p("%s\t\t} else {\n", ind)
			p("%s\t\t\treturn out, fmt.Errorf(\"%%s: expected list of %s\", %s)\n", ind, elemGo, pathVar)
			p("%s\t\t}\n", ind)
			p("%s\t}\n", ind)
		} else {
			p("%s\treturn out, fmt.Errorf(\"%%s: expected block of %s elements\", %s)\n", ind, elemGo, pathVar)
		}
		p("%s}\n", ind)

	case m.KindMap:
		keyGo := mg.fullGoType(tm.KeyType)
		p("%s%s := make(%s)\n", ind, destVar, goType)
		p("%sif %s != nil {\n", ind, secVar)
		p("%s\tfor _, mItem := range %s.Items {\n", ind, secVar)
		p("%s\t\tswitch mv := mItem.(type) {\n", ind)
		p("%s\t\tcase %sEntry:\n", ind, mg.rtQual)
		p("%s\t\t\tif mv.Anonymous {\n%s\t\t\t\tcontinue\n%s\t\t\t}\n", ind, ind, ind)
		p("%s\t\t\tmKeyPath := %s + \".\" + mv.Key\n", ind, pathVar)
		mkVar := fmt.Sprintf("mk_%d", depth)
		mg.emitDecodeMapKey(b, mkVar, tm.KeyType, ownerField, "mv.Key", "mv.Span", "mKeyPath", depth+3)
		p("%s\t\t\t_ = %s\n", ind, mkVar)
		p("%s\t\t\tmCopy := mv\n", ind)
		p("%s\t\t\t_ = mCopy\n", ind)
		p("%s\t\t\tvar emptySec *%sSection\n", ind, mg.rtQual)
		p("%s\t\t\t_ = emptySec\n", ind)
		if unwrapPtr(tm.ElemType).Kind == m.KindScalar || unwrapPtr(tm.ElemType).Kind == m.KindPointer {
			valEntVar := fmt.Sprintf("mvVal_%d", depth)
			mg.emitDecodeType(b, valEntVar, tm.ElemType, ownerField, "(&mCopy)", "emptySec", "mKeyPath", sensitive, depth+3)
			p("%s\t\t\t%s[%s] = %s\n", ind, destVar, mkVar, valEntVar)
		} else {
			p("%s\t\t\treturn out, fmt.Errorf(\"%%s: expected structured block for key %%q\", mKeyPath, mv.Key)\n", ind)
		}
		p("%s\t\tcase *%sSection:\n", ind, mg.rtQual)
		p("%s\t\t\tmKeyPath := %s + \".\" + mv.Name\n", ind, pathVar)
		mkSecVar := fmt.Sprintf("mkSec_%d", depth)
		mg.emitDecodeMapKey(b, mkSecVar, tm.KeyType, ownerField, "mv.Name", "mv.Span", "mKeyPath", depth+3)
		p("%s\t\t\t_ = %s\n", ind, mkSecVar)
		p("%s\t\t\tvar nilEnt *%sEntry\n", ind, mg.rtQual)
		p("%s\t\t\t_ = nilEnt\n", ind)
		if unwrapPtr(tm.ElemType).Kind != m.KindScalar {
			valSecVar := fmt.Sprintf("msVal_%d", depth)
			mg.emitDecodeType(b, valSecVar, tm.ElemType, ownerField, "nilEnt", "mv", "mKeyPath", sensitive, depth+3)
			p("%s\t\t\t%s[%s] = %s\n", ind, destVar, mkSecVar, valSecVar)
		} else {
			p("%s\t\t\treturn out, fmt.Errorf(\"%%s: expected scalar value for key %%q\", mKeyPath, mv.Name)\n", ind)
		}
		p("%s\t\t}\n", ind)
		p("%s\t}\n", ind)
		p("%s} else if %s != nil && %s.Value != nil {\n", ind, entVar, entVar)
		p("%s\tif mpExpr, ok := %s.Value.(%sMap); ok {\n", ind, entVar, mg.rtQual)
		p("%s\t\tfor _, me := range mpExpr.Entries {\n", ind)
		p("%s\t\t\tmKeyPath := %s + \".\" + me.Key\n", ind, pathVar)
		mkInVar := fmt.Sprintf("mkInline_%d", depth)
		mg.emitDecodeMapKey(b, mkInVar, tm.KeyType, ownerField, "me.Key", "me.KeySpan", "mKeyPath", depth+3)
		p("%s\t\t\t_ = %s\n", ind, mkInVar)
		p("%s\t\t\teItem := %sEntry{Key: me.Key, Value: me.Value, Span: me.Span}\n", ind, mg.rtQual)
		p("%s\t\t\t_ = eItem\n", ind)
		p("%s\t\t\tvar emptySec *%sSection\n", ind, mg.rtQual)
		p("%s\t\t\t_ = emptySec\n", ind)
		if unwrapPtr(tm.ElemType).Kind == m.KindScalar {
			valInlineVar := fmt.Sprintf("miVal_%d", depth)
			mg.emitDecodeType(b, valInlineVar, tm.ElemType, ownerField, "(&eItem)", "emptySec", "mKeyPath", sensitive, depth+3)
			p("%s\t\t\t%s[%s] = %s\n", ind, destVar, mkInVar, valInlineVar)
		} else {
			p("%s\t\t\treturn out, fmt.Errorf(\"%%s: inline map entries only supported for scalar map values\", mKeyPath)\n", ind)
		}
		p("%s\t\t}\n", ind)
		p("%s\t} else {\n", ind)
		p("%s\t\treturn out, fmt.Errorf(\"%%s: expected map[%s]...\", %s)\n", ind, keyGo, pathVar)
		p("%s\t}\n", ind)
		p("%s}\n", ind)

	default:
		// Scalar decoding (custom parser > builtin > ConfigDecoder / TextUnmarshaler).
		p("%svar %s %s\n", ind, destVar, goType)
		p("%sif %s == nil || %s.Value == nil {\n", ind, entVar, entVar)
		p("%s\treturn out, fmt.Errorf(\"%%s: expected scalar value for %s\", %s)\n", ind, goType, pathVar)
		p("%s}\n", ind)
		p("%sif _, isCall := %s.Value.(%sCall); isCall {\n", ind, entVar, mg.rtQual)
		p("%s\tcv, cerr := %sResolveField[%s](ctx, r, %s.Value, %s, %t)\n", ind, mg.rtQual, goType, entVar, pathVar, sensitive)
		p("%s\tif cerr != nil {\n%s\t\treturn out, cerr\n%s\t}\n", ind, ind, ind)
		p("%s\t%s = cv\n", ind, destVar)
		p("%s} else {\n", ind)
		p("%s\trawLit, ok := %s.Value.(%sLiteral)\n", ind, entVar, mg.rtQual)
		p("%s\tif !ok {\n%s\t\treturn out, fmt.Errorf(\"%%s: expected scalar literal for %s, got %%T\", %s, %s.Value)\n%s\t}\n", ind, ind, goType, pathVar, entVar, ind)
		if parserSpec := mg.model.EffectiveParser(ownerField, tm); parserSpec != nil {
			fn := mg.qualifyFuncRef(parserSpec.ImportPath, parserSpec.FuncName, parserSpec.FuncRef)
			if parserSpec.ReturnsError {
				p("%s\tparsed, perr := %s(rawLit.Value)\n", ind, fn)
				p("%s\tif perr != nil {\n", ind)
				if sensitive {
					p("%s\t\treturn out, &%sConfigError{Stage: %sStageConvert, Path: %s, Source: %s.Span, Err: fmt.Errorf(\"custom parser failed (redacted)\")}\n", ind, mg.rtQual, mg.rtQual, pathVar, entVar)
				} else {
					p("%s\t\treturn out, &%sConfigError{Stage: %sStageConvert, Path: %s, Source: %s.Span, Err: perr}\n", ind, mg.rtQual, mg.rtQual, pathVar, entVar)
				}
				p("%s\t}\n", ind)
				p("%s\t%s = parsed\n", ind, destVar)
			} else {
				p("%s\t%s = %s(rawLit.Value)\n", ind, destVar, fn)
			}
		} else {
			mg.emitBuiltinScalarParse(b, destVar, goType, tm.GoType, "rawLit.Value", entVar+".Span", pathVar, sensitive, depth+1)
		}
		p("%s}\n", ind)
	}
}

func (mg *modelGenerator) emitDecodeMapKey(b *bytes.Buffer, keyVar string, keyModel *m.TypeModel, ownerField *m.FieldModel, rawExpr, spanExpr, pathVar string, depth int) {
	p := func(formatStr string, a ...any) { fmt.Fprintf(b, formatStr, a...) }
	ind := strings.Repeat("\t", depth)
	keyGo := mg.fullGoType(keyModel)

	if ownerField != nil && ownerField.KeyParser != nil {
		fn := mg.qualifyFuncRef(ownerField.KeyParser.ImportPath, ownerField.KeyParser.FuncName, ownerField.KeyParser.FuncRef)
		if ownerField.KeyParser.ReturnsError {
			p("%s%s, kerr := %s(%s)\n", ind, keyVar, fn, rawExpr)
			p("%sif kerr != nil {\n%s\treturn out, &%sConfigError{Stage: %sStageConvert, Path: %s, Source: %s, Err: kerr}\n%s}\n",
				ind, ind, mg.rtQual, mg.rtQual, pathVar, spanExpr, ind)
		} else {
			p("%s%s := %s(%s)\n", ind, keyVar, fn, rawExpr)
		}
		return
	}
	if parserSpec := mg.model.EffectiveParser(nil, keyModel); parserSpec != nil {
		fn := mg.qualifyFuncRef(parserSpec.ImportPath, parserSpec.FuncName, parserSpec.FuncRef)
		if parserSpec.ReturnsError {
			p("%s%s, kerr := %s(%s)\n", ind, keyVar, fn, rawExpr)
			p("%sif kerr != nil {\n%s\treturn out, &%sConfigError{Stage: %sStageConvert, Path: %s, Source: %s, Err: kerr}\n%s}\n",
				ind, ind, mg.rtQual, mg.rtQual, pathVar, spanExpr, ind)
		} else {
			p("%s%s := %s(%s)\n", ind, keyVar, fn, rawExpr)
		}
		return
	}

	p("%svar %s %s\n", ind, keyVar, keyGo)
	mg.emitBuiltinScalarParse(b, keyVar, keyGo, keyModel.GoType, rawExpr, spanExpr, pathVar, false, depth)
}

func (mg *modelGenerator) emitBuiltinScalarParse(b *bytes.Buffer, destVar, goType, rawGoType, rawExpr, spanExpr, pathVar string, sensitive bool, depth int) {
	p := func(formatStr string, a ...any) { fmt.Fprintf(b, formatStr, a...) }
	ind := strings.Repeat("\t", depth)
	errSuffix := "err"
	errFmt := "%w"
	if sensitive {
		errSuffix = ""
		errFmt = "conversion failed"
	}

	wrapErr := func(extra string) string {
		if sensitive {
			return fmt.Sprintf("&%sConfigError{Stage: %sStageConvert, Path: %s, Source: %s, Err: fmt.Errorf(%q)}",
				mg.rtQual, mg.rtQual, pathVar, spanExpr, errFmt)
		}
		if extra != "" {
			return fmt.Sprintf("&%sConfigError{Stage: %sStageConvert, Path: %s, Source: %s, Err: fmt.Errorf(%q, %s)}",
				mg.rtQual, mg.rtQual, pathVar, spanExpr, errFmt, extra)
		}
		return fmt.Sprintf("&%sConfigError{Stage: %sStageConvert, Path: %s, Source: %s, Err: err}",
			mg.rtQual, mg.rtQual, pathVar, spanExpr)
	}
	_ = errSuffix

	switch rawGoType {
	case "string":
		p("%s%s = %s\n", ind, destVar, rawExpr)
	case "[]byte":
		p("%s%s = []byte(%s)\n", ind, destVar, rawExpr)
	case "bool":
		p("%sif parsed, err := strconv.ParseBool(%s); err != nil {\n%s\treturn out, %s\n%s} else {\n%s\t%s = parsed\n%s}\n",
			ind, rawExpr, ind, wrapErr(""), ind, ind, destVar, ind)
	case "time.Duration":
		p("%sif parsed, err := time.ParseDuration(%s); err != nil {\n%s\treturn out, %s\n%s} else {\n%s\t%s = parsed\n%s}\n",
			ind, rawExpr, ind, wrapErr(""), ind, ind, destVar, ind)
	case "int", "int8", "int16", "int32", "int64":
		bits := intBits(rawGoType)
		p("%sif parsed, err := strconv.ParseInt(%s, 0, %s); err != nil {\n%s\treturn out, %s\n%s} else {\n%s\t%s = %s(parsed)\n%s}\n",
			ind, rawExpr, bits, ind, wrapErr(""), ind, ind, destVar, goType, ind)
	case "uint", "uint8", "uint16", "uint32", "uint64":
		bits := intBits(rawGoType)
		p("%sif parsed, err := strconv.ParseUint(%s, 0, %s); err != nil {\n%s\treturn out, %s\n%s} else {\n%s\t%s = %s(parsed)\n%s}\n",
			ind, rawExpr, bits, ind, wrapErr(""), ind, ind, destVar, goType, ind)
	case "float32", "float64":
		bits := "64"
		if rawGoType == "float32" {
			bits = "32"
		}
		p("%sif parsed, err := strconv.ParseFloat(%s, %s); err != nil {\n%s\treturn out, %s\n%s} else {\n%s\t%s = %s(parsed)\n%s}\n",
			ind, rawExpr, bits, ind, wrapErr(""), ind, ind, destVar, goType, ind)
	default:
		// Named user type: static ConfigDecoder / TextUnmarshaler or reflect underlying conversion for named scalars.
		p("%sif dec, ok := any(&%s).(interface{ DecodeConfig(string) error }); ok {\n", ind, destVar)
		p("%s\tif err := dec.DecodeConfig(%s); err != nil {\n%s\t\treturn out, %s\n%s\t}\n", ind, rawExpr, ind, wrapErr(""), ind)
		p("%s} else if dec, ok := any(&%s).(interface{ UnmarshalText([]byte) error }); ok {\n", ind, destVar)
		p("%s\tif err := dec.UnmarshalText([]byte(%s)); err != nil {\n%s\t\treturn out, %s\n%s\t}\n", ind, rawExpr, ind, wrapErr(""), ind)
		p("%s} else if parsed, err := %sResolveField[%s](ctx, r, %sLiteral{Value: %s}, %s, %t); err == nil {\n", ind, mg.rtQual, goType, mg.rtQual, rawExpr, pathVar, sensitive)
		p("%s\t%s = parsed\n", ind, destVar)
		p("%s} else {\n%s\treturn out, %s\n%s}\n", ind, ind, wrapErr(""), ind)
	}
}

func (mg *modelGenerator) emitInterfaceBinder(b *bytes.Buffer, tm *m.TypeModel) {
	p := func(formatStr string, a ...any) { fmt.Fprintf(b, formatStr, a...) }
	iid := mg.ifaceIDs[tm]
	ifaceGoType := mg.resolveTypeExpr(tm.GoType, tm.ImportPath)

	p("func bind_%s(ctx context.Context, sec *%sSection, pathPrefix string, r *%sRegistry, lookup %sLookupEnv) (%s, error) {\n",
		iid, mg.rtQual, mg.rtQual, mg.rtQual, ifaceGoType)
	p("\tif sec == nil {\n\t\treturn nil, nil\n\t}\n")
	p("\tif sec.TypeQualifier == \"\" {\n")
	p("\t\treturn nil, &%sConfigError{Stage: %sStageBind, Path: pathPrefix, Source: sec.Span, Err: fmt.Errorf(\"interface %%s requires explicit Type: qualifier\", pathPrefix)}\n", mg.rtQual, mg.rtQual)
	p("\t}\n")
	p("\tswitch sec.TypeQualifier {\n")
	for _, impl := range tm.Implementations {
		concStructID := mg.structIDs[impl.Type]
		p("\tcase %q:\n", impl.Name)
		p("\t\tval, err := bind_%s(ctx, sec, pathPrefix, r, lookup)\n", concStructID)
		p("\t\tif err != nil {\n\t\t\treturn nil, err\n\t\t}\n")
		if strings.HasPrefix(impl.GoType, "*") {
			p("\t\treturn &val, nil\n")
		} else {
			p("\t\treturn val, nil\n")
		}
	}
	p("\tdefault:\n")
	p("\t\treturn nil, &%sConfigError{Stage: %sStageBind, Path: pathPrefix, Source: sec.Span, Err: fmt.Errorf(\"unknown implementation %%q for %%s\", sec.TypeQualifier, pathPrefix)}\n", mg.rtQual, mg.rtQual)
	p("\t}\n")
	p("}\n\n")
}

func (mg *modelGenerator) emitModelFormatters(b *bytes.Buffer) {
	if len(mg.formatters) == 0 {
		return
	}
	p := func(formatStr string, a ...any) { fmt.Fprintf(b, formatStr, a...) }
	seen := map[string]bool{}
	for _, fm := range mg.formatters {
		if seen[fm.funcName] {
			continue
		}
		seen[fm.funcName] = true
		fn := mg.qualifyFuncRef(fm.spec.ImportPath, fm.spec.FuncName, fm.spec.FuncRef)
		p("// %s invokes the explicitly registered formatter for %s.\n", fm.funcName, fm.goType)
		p("func %s(v %s) (string, error) {\n", fm.funcName, fm.goType)
		if fm.spec.ReturnsError {
			p("\treturn %s(v)\n", fn)
		} else {
			p("\treturn %s(v), nil\n", fn)
		}
		p("}\n\n")
	}
}

func isBuiltinGoTypeName(t string) bool {
	switch t {
	case "string", "bool", "byte", "rune",
		"int", "int8", "int16", "int32", "int64",
		"uint", "uint8", "uint16", "uint32", "uint64",
		"float32", "float64", "[]byte", "time.Duration":
		return true
	default:
		return false
	}
}

func unwrapPtr(tm *m.TypeModel) *m.TypeModel {
	for tm != nil && tm.Kind == m.KindPointer {
		tm = tm.ElemType
	}
	return tm
}

func sanitizeGoIdent(s string) string {
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	res := b.String()
	if res == "" {
		return "root"
	}
	return res
}

func intBits(goType string) string {
	switch goType {
	case "int8", "uint8":
		return "8"
	case "int16", "uint16":
		return "16"
	case "int32", "uint32":
		return "32"
	case "int64", "uint64":
		return "64"
	default:
		return "strconv.IntSize"
	}
}

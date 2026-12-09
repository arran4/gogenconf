// Package codegen turns a validated schema into static Go types and binders,
// and generates application-owned, dependency-free native configuration runtimes.
// It has no knowledge of application-specific fields or packages.
package codegen

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/format"
	"go/token"
	"strconv"
	"strings"

	m "github.com/arran4/gogenconf"
)

type Options struct {
	// Package is the destination package name.
	Package string
	// LibraryImport is the configuration library path in generated code.
	// Empty uses github.com/arran4/gogenconf.
	LibraryImport string
	// ConfigImport selects the separately generated application model package.
	ConfigImport string
	// RuntimeImport selects the separately generated application native runtime package.
	// When provided, generated model and binder import RuntimeImport instead of LibraryImport,
	// eliminating all runtime dependency on gogenconf.
	RuntimeImport string
	// SamePackageRuntime omits the external runtime import and references generated
	// runtime symbols in the same target package without a qualifier.
	SamePackageRuntime bool
	// SkipModel omits emitting duplicate Go struct/interface type declarations when
	// types are already authored in the target Go package.
	SkipModel bool
	// EmitAppAPI enables emission of the schema-specialized application configuration API
	// (loading, saving, validation, enrichment, inspection, metadata, and migrations).
	EmitAppAPI bool
}

func Validate(s m.Schema) error {
	if s.Version < 1 {
		return fmt.Errorf("schema requires a positive version")
	}
	paths, names, typesSeen := map[string]bool{}, map[string]bool{}, map[string]bool{"Config": true}
	rootKeys := map[string]bool{}
	for _, f := range s.RootFields {
		if err := validateSchemaField(f, "root", rootKeys, names); err != nil {
			return err
		}
	}
	for _, sec := range s.Sections {
		if sec.Name == "" || paths[sec.Name] {
			return fmt.Errorf("duplicate or empty section %q", sec.Name)
		}
		paths[sec.Name] = true
		if !exported(sec.GoName) || names[sec.GoName] {
			return fmt.Errorf("invalid or ambiguous section mapping %q", sec.GoName)
		}
		names[sec.GoName] = true
		if !exported(sec.GoType) || typesSeen[sec.GoType] {
			return fmt.Errorf("invalid or ambiguous type %q", sec.GoType)
		}
		typesSeen[sec.GoType] = true
		keys, fields := map[string]bool{}, map[string]bool{}
		if sec.Repeated {
			fields["Name"] = true
		}
		for _, f := range sec.Fields {
			if err := validateSchemaField(f, sec.Name, keys, fields); err != nil {
				return err
			}
		}
		if err := validateChildDefinitions(sec, sec.Name, typesSeen); err != nil {
			return err
		}
	}
	if _, err := parserDefinitions(s); err != nil {
		return err
	}
	return nil
}

func validateSchemaField(f m.Field, scope string, keys, goFields map[string]bool) error {
	fieldPath := scope + "." + f.Key
	for _, e := range f.Examples {
		if e == nil {
			return fmt.Errorf("nil example for %s", fieldPath)
		}
		if _, err := expression(e); err != nil {
			return fmt.Errorf("invalid example for %s: %w", fieldPath, err)
		}
		if _, err := m.ParseExpr(m.FormatExpr(e)); err != nil {
			return fmt.Errorf("invalid example syntax for %s", fieldPath)
		}
	}
	if f.InputOnly {
		if f.Key == "" || keys[f.Key] || f.RuntimeOnly || f.Policy != m.Eager || f.GoName != "" || f.GoType != "" {
			return fmt.Errorf("invalid input-only field %s", fieldPath)
		}
		keys[f.Key] = true
		return nil
	}
	if !exported(f.GoName) || goFields[f.GoName] {
		return fmt.Errorf("invalid or duplicate field mapping %s.%s", scope, f.GoName)
	}
	goFields[f.GoName] = true
	if !f.RuntimeOnly || f.Key != "" {
		if f.Key == "" || keys[f.Key] {
			return fmt.Errorf("duplicate or empty config path %s", fieldPath)
		}
		keys[f.Key] = true
	}
	ti, err := ClassifyType(f.GoType)
	if err != nil {
		return err
	}
	if ti.IsMap && (f.Environment != "" || f.EnvironmentNonEmpty) {
		return fmt.Errorf("%s: environment fallback is unsupported for map fields", fieldPath)
	}
	if f.Default != nil {
		if err := ValidateExprDefaultPath(ti, fieldPath, f.Default); err != nil {
			return err
		}
	}
	if f.Policy != m.Eager && f.Policy != m.ProviderBacked {
		return fmt.Errorf("unsupported resolution policy")
	}
	if f.RuntimeOnly && (f.Default != nil || f.Environment != "" || f.Policy != m.Eager || f.Required) {
		return fmt.Errorf("runtime-only field has persisted policy")
	}
	if _, err := expression(f.Default); err != nil {
		return fmt.Errorf("%s: %w", fieldPath, err)
	}
	if f.Parser != "" {
		if _, err := parserSymbol(f.Parser); err != nil {
			return fmt.Errorf("invalid parser mapping %s: %w", fieldPath, err)
		}
	}
	return nil
}

func validateChildDefinitions(parent m.SectionDefinition, path string, typesSeen map[string]bool) error {
	childNames := map[string]bool{}
	memberNames := map[string]bool{}
	if parent.Repeated {
		memberNames["Name"] = true
	}
	for _, f := range parent.Fields {
		if !f.InputOnly {
			memberNames[f.GoName] = true
		}
	}
	for _, child := range parent.Children {
		childPath := path + "." + child.Name
		if child.Name == "" || childNames[child.Name] {
			return fmt.Errorf("duplicate or empty section %q", childPath)
		}
		childNames[child.Name] = true
		if !exported(child.GoName) || memberNames[child.GoName] {
			return fmt.Errorf("invalid or ambiguous section mapping %q", childPath)
		}
		memberNames[child.GoName] = true
		if !exported(child.GoType) || typesSeen[child.GoType] {
			return fmt.Errorf("invalid or ambiguous type %q", child.GoType)
		}
		typesSeen[child.GoType] = true
		keys, fields := map[string]bool{}, map[string]bool{}
		if child.Repeated {
			fields["Name"] = true
		}
		for _, f := range child.Fields {
			if err := validateSchemaField(f, childPath, keys, fields); err != nil {
				return err
			}
		}
		if err := validateChildDefinitions(child, childPath, typesSeen); err != nil {
			return err
		}
	}
	return nil
}

// emitGeneratedDefault emits only static conversion code. Keeping this in the
// generated binder makes the normal application path independent from the
// generic library's reflection-based resolver.
func emitGeneratedDefault(p func(string, ...any), dest, goType string, expr m.Expr, path string, sensitive bool) {
	emitGeneratedDefaultDepth(p, dest, goType, expr, path, sensitive, 0)
}

func emitGeneratedDefaultDepth(p func(string, ...any), dest, goType string, expr m.Expr, path string, sensitive bool, depth int) {
	elem, kind := m.ParseType(goType)
	switch kind {
	case m.CollectionOrdered:
		switch v := expr.(type) {
		case m.List:
			p("%s=make(%s,0,%d)\n", dest, goType, len(v.Items))
			for _, item := range v.Items {
				p("%s=append(%s,*new(%s))\n", dest, dest, elem)
				emitGeneratedDefaultDepth(p, dest+"[len("+dest+")-1]", elem, item, path, sensitive, depth+1)
				p("\n")
			}
		case *m.List:
			if v != nil {
				emitGeneratedDefaultDepth(p, dest, goType, *v, path, sensitive, depth+1)
			}
		case m.Literal:
			emitGeneratedEnvironment(p, dest, goType, strconv.Quote(v.Value), path, sensitive)
		case *m.Literal:
			if v != nil {
				emitGeneratedEnvironment(p, dest, goType, strconv.Quote(v.Value), path, sensitive)
			}
		}
	case m.CollectionKeyed:
		switch v := expr.(type) {
		case m.Map:
			varName := fmt.Sprintf("defaultMapVal_%d", depth)
			p("%s=make(%s,%d)\n", dest, m.Field{GoType: goType}.ResolvedGoType(), len(v.Entries))
			for _, entry := range v.Entries {
				p("{var %s %s\n", varName, elem)
				emitGeneratedDefaultDepth(p, varName, elem, entry.Value, path+"."+entry.Key, sensitive, depth+1)
				p("\n%s[%q]=%s}\n", dest, entry.Key, varName)
			}
		case *m.Map:
			if v != nil {
				emitGeneratedDefaultDepth(p, dest, goType, *v, path, sensitive, depth+1)
			}
		}
	default:
		if v, ok := literalValue(expr); ok {
			if ti, err := ClassifyType(goType); err == nil {
				emitTypedDefaultValue(p, dest, ti, strconv.Quote(v), path, sensitive)
			} else {
				emitGeneratedScalar(p, dest, goType, strconv.Quote(v), path, sensitive)
			}
		}
	}
}

func emitGeneratedEnvironment(p func(string, ...any), dest, goType, raw, path string, sensitive bool) {
	elem, kind := m.ParseType(goType)
	switch kind {
	case m.CollectionOrdered:
		p("{defaultItems:=strings.Split(%s,\",\");%s=make(%s,0,len(defaultItems));for _,defaultItem:=range defaultItems{%s=append(%s,*new(%s));", raw, dest, goType, dest, dest, elem)
		emitGeneratedScalar(p, dest+"[len("+dest+")-1]", elem, "defaultItem", path, sensitive)
		p("}}")
	case m.CollectionKeyed:
		// There is no unambiguous legacy environment encoding for keyed maps.
		// A schema may still use static map defaults and document values.
		p("_=%s", raw)
	default:
		emitGeneratedScalar(p, dest, goType, raw, path, sensitive)
	}
}

func literalValue(expr m.Expr) (string, bool) {
	switch v := expr.(type) {
	case m.Literal:
		return v.Value, true
	case *m.Literal:
		if v != nil {
			return v.Value, true
		}
	}
	return "", false
}

func emitGeneratedScalar(p func(string, ...any), dest, goType, raw, path string, sensitive bool) {
	pathLit := strconv.Quote(path)
	sensitiveLit := strconv.FormatBool(sensitive)
	switch goType {
	case "string":
		p("%s=%s", dest, raw)
	case "[]byte":
		p("%s=[]byte(%s)", dest, raw)
	case "bool":
		p("parsed,err:=strconv.ParseBool(%s);if err!=nil{return c,defaultValueError(%s,%s,err)};%s=parsed", raw, pathLit, sensitiveLit, dest)
	case "int":
		emitGeneratedInteger(p, dest, raw, pathLit, sensitiveLit, "ParseInt", "strconv.IntSize", "int")
	case "int8", "int16", "int32", "int64":
		emitGeneratedInteger(p, dest, raw, pathLit, sensitiveLit, "ParseInt", goType[3:], goType)
	case "uint":
		emitGeneratedInteger(p, dest, raw, pathLit, sensitiveLit, "ParseUint", "strconv.IntSize", "uint")
	case "uint8", "uint16", "uint32", "uint64":
		emitGeneratedInteger(p, dest, raw, pathLit, sensitiveLit, "ParseUint", goType[4:], goType)
	case "float32":
		emitGeneratedFloat(p, dest, raw, pathLit, sensitiveLit, "32", goType)
	case "float64":
		emitGeneratedFloat(p, dest, raw, pathLit, sensitiveLit, "64", goType)
	}
}

func emitGeneratedInteger(p func(string, ...any), dest, raw, path, sensitive, parser, bits, cast string) {
	p("parsed,err:=strconv.%s(%s,0,%s);if err!=nil{return c,defaultValueError(%s,%s,err)};%s=%s(parsed)", parser, raw, bits, path, sensitive, dest, cast)
}

func emitGeneratedFloat(p func(string, ...any), dest, raw, path, sensitive, bits, cast string) {
	p("parsed,err:=strconv.ParseFloat(%s,%s);if err!=nil{return c,defaultValueError(%s,%s,err)};%s=%s(parsed)", raw, bits, path, sensitive, dest, cast)
}

// emitTypedDefaultValue emits field-specific conversion rather than relying on
// the generic resolver. Every fallible conversion returns its error, while
// defaultValueError redacts sensitive values before they reach diagnostics.
func emitTypedDefaultValue(p func(string, ...any), dest string, ti TypeInfo, raw, path string, sensitive bool) {
	if !ti.IsPtr && !ti.IsSlice && (ti.Kind == TypeKindString || ti.Kind == TypeKindBytes) {
		emitTypedDefaultValueBody(p, dest, ti, raw, path, sensitive)
		p("\n")
		return
	}
	if ti.IsSlice && ti.Kind == TypeKindString && ti.ElemType == "string" {
		p("%s=strings.FieldsFunc(%s,func(r rune)bool{return r==','})\n", dest, raw)
		return
	}
	p("{")
	emitTypedDefaultValueBody(p, dest, ti, raw, path, sensitive)
	p("}\n")
}

func emitTypedDefaultValueBody(p func(string, ...any), dest string, ti TypeInfo, raw, path string, sensitive bool) {
	pathLit := strconv.Quote(path)
	sensitiveLit := strconv.FormatBool(sensitive)
	if ti.IsPtr {
		valueType := ti.ElemType
		valueInfo := ti
		valueInfo.GoType, valueInfo.IsPtr = valueType, false
		p("{var ptrVal %s;", valueType)
		emitTypedDefaultValueBody(p, "ptrVal", valueInfo, raw, path, sensitive)
		p("%s=&ptrVal};", dest)
		return
	}
	if ti.IsSlice {
		itemInfo := ti
		itemInfo.GoType, itemInfo.IsSlice = ti.ElemType, false
		if ti.Element != nil {
			itemInfo = *ti.Element
		}
		p("defaultItems:=strings.Split(%s,\",\");%s=make(%s,0,len(defaultItems));for _,defaultItem:=range defaultItems{var defaultValue %s;", raw, dest, ti.GoType, ti.ElemType)
		emitTypedDefaultValueBody(p, "defaultValue", itemInfo, "defaultItem", path, sensitive)
		p("%s=append(%s,defaultValue)};", dest, dest)
		return
	}
	switch ti.Kind {
	case TypeKindString:
		p("%s=%s;", dest, raw)
	case TypeKindBytes:
		p("%s=[]byte(%s);", dest, raw)
	case TypeKindBool:
		p("parsed,err:=strconv.ParseBool(%s);if err!=nil{return c,defaultValueError(%s,%s,err)};%s=parsed;", raw, pathLit, sensitiveLit, dest)
	case TypeKindInt:
		p("parsed,err:=strconv.ParseInt(%s,0,%d);if err!=nil{return c,defaultValueError(%s,%s,err)};%s=%s(parsed);", raw, typeBitSize(ti), pathLit, sensitiveLit, dest, ti.GoType)
	case TypeKindUint:
		p("parsed,err:=strconv.ParseUint(%s,0,%d);if err!=nil{return c,defaultValueError(%s,%s,err)};%s=%s(parsed);", raw, typeBitSize(ti), pathLit, sensitiveLit, dest, ti.GoType)
	case TypeKindFloat:
		p("parsed,err:=strconv.ParseFloat(%s,%d);if err!=nil{return c,defaultValueError(%s,%s,err)};%s=%s(parsed);", raw, typeBitSize(ti), pathLit, sensitiveLit, dest, ti.GoType)
	case TypeKindDuration:
		p("parsed,err:=time.ParseDuration(%s);if err!=nil{return c,defaultValueError(%s,%s,err)};%s=parsed;", raw, pathLit, sensitiveLit, dest)
	case TypeKindCustom:
		p("if dec,ok:=any(&%s).(interface{DecodeConfig(string)error});ok{if err:=dec.DecodeConfig(%s);err!=nil{return c,defaultValueError(%s,%s,err)}}else if dec,ok:=any(&%s).(interface{UnmarshalText([]byte)error});ok{if err:=dec.UnmarshalText([]byte(%s));err!=nil{return c,defaultValueError(%s,%s,err)}}else{return c,fmt.Errorf(\"default %%s: unsupported custom decoder\",%s)};", dest, raw, pathLit, sensitiveLit, dest, raw, pathLit, sensitiveLit, pathLit)
	}
}

func exported(s string) bool { return token.IsIdentifier(s) && ast.IsExported(s) }

func expression(e m.Expr) (string, error) {
	return expressionWithPkg(e, "gogenconf")
}

func expressionWithPkg(e m.Expr, pkg string) (string, error) {
	qual := pkg
	if qual != "" && !strings.HasSuffix(qual, ".") {
		qual += "."
	}
	switch v := e.(type) {
	case nil:
		return "nil", nil
	case m.Literal:
		return qual + "Literal{Value:" + strconv.Quote(v.Value) + "}", nil
	case *m.Literal:
		return expressionWithPkg(*v, pkg)
	case m.Call:
		args := []string{}
		for _, a := range v.Args {
			r, err := expressionWithPkg(a, pkg)
			if err != nil {
				return "", err
			}
			args = append(args, r)
		}
		return qual + "Call{Name:" + strconv.Quote(v.Name) + ",Args:[]" + qual + "Expr{" + strings.Join(args, ",") + "}}", nil
	case *m.Call:
		return expressionWithPkg(*v, pkg)
	case m.List:
		items := []string{}
		for _, it := range v.Items {
			r, err := expressionWithPkg(it, pkg)
			if err != nil {
				return "", err
			}
			items = append(items, r)
		}
		return qual + "List{Items:[]" + qual + "Expr{" + strings.Join(items, ",") + "}}", nil
	case *m.List:
		if v == nil {
			return "nil", nil
		}
		return expressionWithPkg(*v, pkg)
	case m.Map:
		entries := []string{}
		for _, en := range v.Entries {
			r, err := expressionWithPkg(en.Value, pkg)
			if err != nil {
				return "", err
			}
			entries = append(entries, qual+"MapEntry{Key:"+strconv.Quote(en.Key)+",Value:"+r+"}")
		}
		return qual + "Map{Entries:[]" + qual + "MapEntry{" + strings.Join(entries, ",") + "}}", nil
	case *m.Map:
		if v == nil {
			return "nil", nil
		}
		return expressionWithPkg(*v, pkg)
	default:
		return "", fmt.Errorf("unsupported default expression")
	}
}

// Generate validates before producing any output. Go names/types are checked
// at generation time; the Go compiler checks the emitted typed resolver calls.
func Generate(s m.Schema, o Options) ([]byte, error) {
	return generate(s, o, true, true)
}

// GenerateModel emits only concrete application-owned types.
func GenerateModel(s m.Schema, o Options) ([]byte, error) {
	return generate(s, o, true, false)
}

// GenerateBinder emits one-way typed resolution into a separate model package.
func GenerateBinder(s m.Schema, o Options) ([]byte, error) {
	if o.ConfigImport == "" {
		return nil, fmt.Errorf("runtime model import is required")
	}
	return generate(s, o, false, true)
}

func generate(s m.Schema, o Options, model, binder bool) ([]byte, error) {
	if err := Validate(s); err != nil {
		return nil, err
	}
	if !token.IsIdentifier(o.Package) || o.Package == "_" {
		return nil, fmt.Errorf("invalid package")
	}
	if o.LibraryImport == "" {
		o.LibraryImport = "github.com/arran4/gogenconf"
	}
	rtImport := o.LibraryImport
	rtAlias := "gogenconf"
	if o.RuntimeImport != "" {
		rtImport = o.RuntimeImport
		rtAlias = "nativeconfig"
	}

	var b bytes.Buffer
	p := func(f string, a ...any) { fmt.Fprintf(&b, f, a...) }
	p("// Code generated by gogenconf. DO NOT EDIT.\n\npackage %s\n", o.Package)
	qual := ""
	if binder {
		if !model {
			p("import runtimeconfig %q\n", o.ConfigImport)
			qual = "runtimeconfig."
		}
		p("import(\"bytes\";\"context\";\"errors\";\"fmt\";\"io\";\"os\";\"strconv\";\"strings\";\"time\"; %s %q)\n", rtAlias, rtImport)
		p("var _ = bytes.NewReader\nvar _ = io.WriteString\nvar _ = os.Open\nvar _ = strconv.Itoa\nvar _ = time.Second\n")
		p("var _ = strings.Join\nvar _ = fmt.Errorf\nvar _ = errors.New\nvar _ = strconv.IntSize\n")
	} else {
		usesProvider := false
		for _, f := range s.RootFields {
			usesProvider = usesProvider || !f.InputOnly && f.Policy == m.ProviderBacked
		}
		var checkProvider func(sec m.SectionDefinition)
		checkProvider = func(sec m.SectionDefinition) {
			for _, f := range sec.Fields {
				usesProvider = usesProvider || !f.InputOnly && f.Policy == m.ProviderBacked
			}
			for _, ch := range sec.Children {
				checkProvider(ch)
			}
		}
		for _, sec := range s.Sections {
			checkProvider(sec)
		}
		if usesProvider {
			p("import %s %q\n", rtAlias, rtImport)
		}
	}
	if model {
		p("type Config struct {\n")
		for _, f := range s.RootFields {
			if f.InputOnly {
				continue
			}
			typ := f.ResolvedGoType()
			if f.Policy == m.ProviderBacked {
				typ = rtAlias + ".Provider[" + typ + "]"
			}
			p("%s %s\n", f.GoName, typ)
		}
		for _, sec := range s.Sections {
			prefix := ""
			if sec.Repeated {
				prefix = "[]"
			}
			p("%s %s%s\n", sec.GoName, prefix, sec.GoType)
		}
		p("}\n")
		for _, sec := range s.Sections {
			emitModelSection(p, sec, rtAlias)
		}
	}
	if !binder {
		return format.Source(b.Bytes())
	}
	parsers, err := parserDefinitions(s)
	if err != nil {
		return nil, err
	}
	if len(parsers) > 0 {
		for _, parser := range parsers {
			p("// %sFunc parses the bounded canonical expression for schema parser %q.\n", parser.Symbol, parser.Name)
			p("type %sFunc func(raw string,span %s.Span)(%s,error)\n", parser.Symbol, rtAlias, parser.GoType)
			p("// %sFormatter is the explicit inverse contract for values accepted by %sFunc.\n", parser.Symbol, parser.Symbol)
			p("type %sFormatter interface{FormatConfig()(string,error)}\nfunc Format%s(value %s)(string,error){formatter,ok:=any(value).(%sFormatter);if !ok{return \"\",fmt.Errorf(%q)};raw,err:=formatter.FormatConfig();if err!=nil{return \"\",fmt.Errorf(%q,err)};if len(raw)>65536{return \"\",fmt.Errorf(\"formatted custom expression exceeds 65536 bytes\")};return raw,nil}\n", parser.Symbol, parser.Symbol, parser.GoType, parser.Symbol, "value does not implement "+parser.Symbol+"Formatter", "format parser "+parser.Name+": %w")
			p("func Format%sSlice(values []%s)([]string,error){if len(values)>65536{return nil,fmt.Errorf(\"collection exceeds 65536 items\")};out:=make([]string,len(values));for i,v:=range values{s,err:=Format%s(v);if err!=nil{return nil,err};out[i]=s};return out,nil}\n", parser.Symbol, parser.GoType, parser.Symbol)
			p("func Format%sMap(values map[string]%s)(map[string]string,error){if len(values)>65536{return nil,fmt.Errorf(\"collection exceeds 65536 entries\")};out:=make(map[string]string,len(values));for k,v:=range values{s,err:=Format%s(v);if err!=nil{return nil,err};out[k]=s};return out,nil}\n", parser.Symbol, parser.GoType, parser.Symbol)
		}
		p("type decoderOptions struct{\n")
		for _, parser := range parsers {
			p("%s %sFunc\n%sSet bool\n", parser.Symbol, parser.Symbol, strings.ToLower(parser.Symbol[:1])+parser.Symbol[1:])
		}
		p("}\n")
	} else {
		p("type decoderOptions struct{}\n")
	}
	p("var ErrInvalidDefault=errors.New(\"invalid generated default\")\nfunc defaultValueError(path string,sensitive bool,err error)error{if sensitive{return fmt.Errorf(\"default %%s: %%w\",path,ErrInvalidDefault)};return fmt.Errorf(\"default %%s: %%w\",path,err)}\n")
	p("// Defaults returns concrete static defaults and optional legacy environment overrides.\n// Invalid static or environment values are errors; they are never treated as omission.\nfunc Defaults(lookup %s.LookupEnv) (%sConfig,error) { var c %sConfig\n", rtAlias, qual, qual)
	for _, f := range s.RootFields {
		if f.InputOnly || f.RuntimeOnly || f.Policy == m.ProviderBacked || f.Parser != "" {
			continue
		}
		dest := "c." + f.GoName
		ti, _ := ClassifyType(f.GoType)
		if f.Default != nil {
			if v, ok := literalValue(f.Default); ok {
				emitTypedDefaultValue(p, dest, ti, strconv.Quote(v), f.Key, f.Sensitive)
			} else if ti.IsSlice || ti.IsMap {
				emitGeneratedDefault(p, dest, f.GoType, f.Default, f.Key, f.Sensitive)
				p("\n")
			}
		}
		if f.Environment != "" {
			p("if lookup!=nil{if v,ok:=lookup(%q);ok", f.Environment)
			if f.EnvironmentNonEmpty {
				p("&&v!=\"\"")
			}
			p("{")
			emitTypedDefaultValueBody(p, dest, ti, "v", f.Key, f.Sensitive)
			p("}}\n")
		}
	}
	for _, sec := range s.Sections {
		if sec.Repeated {
			continue
		}
		for _, f := range sec.Fields {
			if f.InputOnly || f.RuntimeOnly || f.Policy == m.ProviderBacked || f.Parser != "" {
				continue
			}
			dest := "c." + sec.GoName + "." + f.GoName
			ti, _ := ClassifyType(f.GoType)
			if f.Default != nil {
				if v, ok := literalValue(f.Default); ok {
					emitTypedDefaultValue(p, dest, ti, strconv.Quote(v), sec.Name+"."+f.Key, f.Sensitive)
				} else if ti.IsSlice || ti.IsMap {
					emitGeneratedDefault(p, dest, f.GoType, f.Default, sec.Name+"."+f.Key, f.Sensitive)
					p("\n")
				}
			}
			if f.Environment != "" {
				p("if lookup!=nil{if v,ok:=lookup(%q);ok", f.Environment)
				if f.EnvironmentNonEmpty {
					p("&&v!=\"\"")
				}
				p("{")
				emitTypedDefaultValueBody(p, dest, ti, "v", sec.Name+"."+f.Key, f.Sensitive)
				p("}}\n")
			}
		}
	}
	p("return c,nil}\n")
	p("func decodeValueError(path string,sensitive bool,span %s.Span,err error)error{if sensitive{err=errors.New(\"value conversion failed\")};return &%s.ConfigError{Stage:%s.StageConvert,Path:path,Source:span,Err:err}}\n", rtAlias, rtAlias, rtAlias)
	for _, f := range s.RootFields {
		if f.InputOnly || f.RuntimeOnly || f.Policy == m.ProviderBacked {
			continue
		}
		ti, err := ClassifyType(f.GoType)
		if err != nil {
			return nil, err
		}
		if f.Parser != "" {
			symbol, _ := parserSymbol(f.Parser)
			emitStaticParserDecoder(p, staticDecoderName("Root", f.GoName), f.ResolvedGoType(), ti, symbol+"Func", rtAlias, f.Key, f.Sensitive)
		} else {
			emitStaticDecoder(p, staticDecoderName("Root", f.GoName), f.ResolvedGoType(), ti, rtAlias, f.Key, f.Sensitive)
		}
	}
	for _, sec := range s.Sections {
		if err := emitSectionStaticDecoders(p, sec, sec.GoName, sec.Name, rtAlias); err != nil {
			return nil, err
		}
	}
	p("// Resolve constructs ordinary Go fields; provider policy alone defers resolution.\nfunc Resolve(ctx context.Context,d *%s.Document,r *%s.Registry,lookup %s.LookupEnv)(%sConfig,error){return resolveWithOptions(ctx,d,r,lookup,decoderOptions{})}\nfunc resolveWithOptions(ctx context.Context,d *%s.Document,r *%s.Registry,lookup %s.LookupEnv,options decoderOptions)(%sConfig,error){\nvar c %sConfig\nif d==nil{return c,fmt.Errorf(\"nil document\")}\nif d.Version>%d{return c,fmt.Errorf(\"unsupported future configuration version\")}\n", rtAlias, rtAlias, rtAlias, qual, rtAlias, rtAlias, rtAlias, qual, qual, s.Version)
	for _, f := range s.RootFields {
		if f.InputOnly || f.RuntimeOnly {
			continue
		}
		ex, _ := expressionWithPkg(f.Default, rtAlias)
		p("{e:=%s.BindingValue(d,\"\",%q,%s,%q,%t,lookup)\n", rtAlias, f.Key, ex, f.Environment, f.EnvironmentNonEmpty)
		if f.Required {
			p("if e==nil{return %sConfig{},fmt.Errorf(%q)}\n", qual, "missing required field "+f.Key)
		}
		p("if e!=nil{\n")
		if f.Policy == m.ProviderBacked {
			p("c.%s=%s.FieldProvider[%s](r,e,%q,%t)\n", f.GoName, rtAlias, f.ResolvedGoType(), f.Key, f.Sensitive)
		} else if f.Parser != "" {
			symbol, _ := parserSymbol(f.Parser)
			p("value,err:=decodeRoot%s(e,options.%s);if err!=nil{return %sConfig{},err}\n", f.GoName, symbol, qual)
			if f.Sensitive {
				p("if s,ok:=any(&value).(interface{SanitizeConfig()error});ok{if err:=s.SanitizeConfig();err!=nil{return %sConfig{},fmt.Errorf(\"sanitize %%s: failed\", %q)}}\n", qual, f.Key)
				p("if v,ok:=any(&value).(interface{ValidateConfig()error});ok{if err:=v.ValidateConfig();err!=nil{return %sConfig{},fmt.Errorf(\"validate %%s: failed\", %q)}}\n", qual, f.Key)
			} else {
				p("if s,ok:=any(&value).(interface{SanitizeConfig()error});ok{if err:=s.SanitizeConfig();err!=nil{return %sConfig{},fmt.Errorf(\"sanitize %%s: %%w\", %q, err)}}\n", qual, f.Key)
				p("if v,ok:=any(&value).(interface{ValidateConfig()error});ok{if err:=v.ValidateConfig();err!=nil{return %sConfig{},fmt.Errorf(\"validate %%s: %%w\", %q, err)}}\n", qual, f.Key)
			}
			p("c.%s=value\n", f.GoName)
		} else {
			p("value,err:=decodeRoot%s(ctx,r,e);if err!=nil{return %sConfig{},err}\n", f.GoName, qual)
			if f.Sensitive {
				p("if s,ok:=any(&value).(interface{SanitizeConfig()error});ok{if err:=s.SanitizeConfig();err!=nil{return %sConfig{},fmt.Errorf(\"sanitize %%s: failed\", %q)}}\n", qual, f.Key)
				p("if v,ok:=any(&value).(interface{ValidateConfig()error});ok{if err:=v.ValidateConfig();err!=nil{return %sConfig{},fmt.Errorf(\"validate %%s: failed\", %q)}}\n", qual, f.Key)
			} else {
				p("if s,ok:=any(&value).(interface{SanitizeConfig()error});ok{if err:=s.SanitizeConfig();err!=nil{return %sConfig{},fmt.Errorf(\"sanitize %%s: %%w\", %q, err)}}\n", qual, f.Key)
				p("if v,ok:=any(&value).(interface{ValidateConfig()error});ok{if err:=v.ValidateConfig();err!=nil{return %sConfig{},fmt.Errorf(\"validate %%s: %%w\", %q, err)}}\n", qual, f.Key)
			}
			p("c.%s=value\n", f.GoName)
		}
		p("}}\n")
	}
	for _, sec := range s.Sections {
		section := strconv.Quote(sec.Name)
		dest := "c." + sec.GoName
		if sec.Repeated {
			repMap := "seenRep" + sec.GoName
			p("%s:=map[string]int{}\n", repMap)
			p("for _,section:=range d.Sections{if !strings.HasPrefix(section.Name,%q){continue};var v %s%s;v.Name=strings.TrimPrefix(section.Name,%q)\n", sec.Name+" ", qual, sec.GoType, sec.Name+" ")
			section = "section.Name"
			dest = "v"
		}
		for _, f := range sec.Fields {
			if f.InputOnly || f.RuntimeOnly {
				continue
			}
			ex, _ := expressionWithPkg(f.Default, rtAlias)
			p("{e:=%s.BindingValue(d,%s,%q,%s,%q,%t,lookup)\n", rtAlias, section, f.Key, ex, f.Environment, f.EnvironmentNonEmpty)
			if f.Required {
				p("if e==nil{return %sConfig{},fmt.Errorf(%q)}\n", qual, "missing required field "+sec.Name+"."+f.Key)
			}
			p("if e!=nil{\n")
			if f.Policy == m.ProviderBacked {
				p("%s.%s=%s.FieldProvider[%s](r,e,%q,%t)\n", dest, f.GoName, rtAlias, f.ResolvedGoType(), sec.Name+"."+f.Key, f.Sensitive)
			} else {
				ti, _ := ClassifyType(f.GoType)
				if f.Parser != "" {
					symbol, _ := parserSymbol(f.Parser)
					p("value,err:=%s(e,options.%s)\n", staticDecoderName(sec.GoName, f.GoName), symbol)
				} else {
					p("value,err:=%s(ctx,r,e)\n", staticDecoderCall(staticDecoderName(sec.GoName, f.GoName), ti))
				}
				p("if err!=nil{return %sConfig{},err}\n", qual)
				if f.Sensitive {
					p("if s,ok:=any(&value).(interface{SanitizeConfig()error});ok{if err:=s.SanitizeConfig();err!=nil{return %sConfig{},fmt.Errorf(\"sanitize %%s: failed\", %q)}}\n", qual, sec.Name+"."+f.Key)
					p("if v,ok:=any(&value).(interface{ValidateConfig()error});ok{if err:=v.ValidateConfig();err!=nil{return %sConfig{},fmt.Errorf(\"validate %%s: failed\", %q)}}\n", qual, sec.Name+"."+f.Key)
				} else {
					p("if s,ok:=any(&value).(interface{SanitizeConfig()error});ok{if err:=s.SanitizeConfig();err!=nil{return %sConfig{},fmt.Errorf(\"sanitize %%s: %%w\", %q, err)}}\n", qual, sec.Name+"."+f.Key)
					p("if v,ok:=any(&value).(interface{ValidateConfig()error});ok{if err:=v.ValidateConfig();err!=nil{return %sConfig{},fmt.Errorf(\"validate %%s: %%w\", %q, err)}}\n", qual, sec.Name+"."+f.Key)
				}
				p("%s.%s=value\n", dest, f.GoName)
			}
			p("}}\n")
		}
		parent := fmt.Sprintf("d.Section(%q)", sec.Name)
		if sec.Repeated {
			parent = "section"
		}
		if err := emitNestedSectionResolve(p, sec, parent, dest, sec.GoName, sec.Name, qual, rtAlias); err != nil {
			return nil, err
		}
		p("if s,ok:=any(&%s).(interface{SanitizeConfig()error});ok{if err:=s.SanitizeConfig();err!=nil{return %sConfig{},fmt.Errorf(\"sanitize %%s: %%w\", %q, err)}}\n", dest, qual, sec.Name)
		p("if v,ok:=any(&%s).(interface{ValidateConfig()error});ok{if err:=v.ValidateConfig();err!=nil{return %sConfig{},fmt.Errorf(\"validate %%s: %%w\", %q, err)}}\n", dest, qual, sec.Name)
		if sec.Repeated {
			repMap := "seenRep" + sec.GoName
			p("if ri,ok:=%s[v.Name];ok{c.%s[ri]=v}else{%s[v.Name]=len(c.%s);c.%s=append(c.%s,v)}}\n", repMap, sec.GoName, repMap, sec.GoName, sec.GoName, sec.GoName)
			p("for _,group:=range d.Sections{if group.Name!=%q||!group.Brace{continue};for _,section:=range group.Sections{var v %s%s;v.Name=section.Name\n", sec.Name, qual, sec.GoType)
			if err := emitSectionValueResolve(p, sec, "section", "v", sec.GoName, sec.Name, qual, rtAlias); err != nil {
				return nil, err
			}
			p("if ri,ok:=%s[v.Name];ok{c.%s[ri]=v}else{%s[v.Name]=len(c.%s);c.%s=append(c.%s,v)}}}\n", repMap, sec.GoName, repMap, sec.GoName, sec.GoName, sec.GoName)
		}
	}
	p("if s,ok:=any(&c).(interface{SanitizeConfig()error});ok{if err:=s.SanitizeConfig();err!=nil{return %sConfig{},fmt.Errorf(\"sanitize config: %%w\", err)}}\n", qual)
	p("if v,ok:=any(&c).(interface{ValidateConfig()error});ok{if err:=v.ValidateConfig();err!=nil{return %sConfig{},fmt.Errorf(\"validate config: %%w\", err)}}\n", qual)
	p("return c,nil}\n")
	if o.EmitAppAPI {
		if err := emitAppAPI(&b, s, o, qual, rtAlias); err != nil {
			return nil, err
		}
	}
	return format.Source(b.Bytes())
}

func emitModelSection(p func(string, ...any), sec m.SectionDefinition, rtAlias string) {
	p("type %s struct {\n", sec.GoType)
	if sec.Repeated {
		p("Name string\n")
	}
	for _, f := range sec.Fields {
		if f.InputOnly {
			continue
		}
		typ := f.ResolvedGoType()
		if f.Policy == m.ProviderBacked {
			typ = rtAlias + ".Provider[" + typ + "]"
		}
		p("%s %s\n", f.GoName, typ)
	}
	for _, child := range sec.Children {
		typ := child.GoType
		if child.Repeated {
			typ = "[]" + typ
		}
		p("%s %s\n", child.GoName, typ)
	}
	p("}\n")
	for _, child := range sec.Children {
		emitModelSection(p, child, rtAlias)
	}
}

func emitSectionStaticDecoders(p func(string, ...any), sec m.SectionDefinition, prefix, path, rtAlias string) error {
	for _, f := range sec.Fields {
		if f.InputOnly || f.RuntimeOnly || f.Policy == m.ProviderBacked {
			continue
		}
		ti, err := ClassifyType(f.GoType)
		if err != nil {
			return err
		}
		if f.Parser != "" {
			symbol, _ := parserSymbol(f.Parser)
			emitStaticParserDecoder(p, staticDecoderName(prefix, f.GoName), f.ResolvedGoType(), ti, symbol+"Func", rtAlias, path+"."+f.Key, f.Sensitive)
		} else {
			emitStaticDecoder(p, staticDecoderName(prefix, f.GoName), f.ResolvedGoType(), ti, rtAlias, path+"."+f.Key, f.Sensitive)
		}
	}
	for _, child := range sec.Children {
		if err := emitSectionStaticDecoders(p, child, prefix+child.GoName, path+"."+child.Name, rtAlias); err != nil {
			return err
		}
	}
	return nil
}

func emitNestedSectionResolve(p func(string, ...any), parent m.SectionDefinition, parentExpr, dest, prefix, path, qual, rtAlias string) error {
	for _, child := range parent.Children {
		childVar := "nested" + prefix + child.GoName
		childDest := dest + "." + child.GoName
		if child.Repeated {
			repMap := "seenNestedRep" + prefix + child.GoName
			p("%s:=map[string]int{}\n", repMap)
			p("if %s!=nil{for _,%s:=range %s.Sections{if !strings.HasPrefix(%s.Name,%q){continue};var value %s%s;value.Name=strings.TrimPrefix(%s.Name,%q)\n", parentExpr, childVar, parentExpr, childVar, child.Name+" ", qual, child.GoType, childVar, child.Name+" ")
			if err := emitSectionValueResolve(p, child, childVar, "value", prefix+child.GoName, path+"."+child.Name, qual, rtAlias); err != nil {
				return err
			}
			p("if ri,ok:=%s[value.Name];ok{%s[ri]=value}else{%s[value.Name]=len(%s);%s=append(%s,value)}}}\n", repMap, childDest, repMap, childDest, childDest, childDest)
			p("if %s!=nil{for _,group:=range %s.Sections{if group.Name!=%q||!group.Brace{continue};for _,%s:=range group.Sections{var value %s%s;value.Name=%s.Name\n", parentExpr, parentExpr, child.Name, childVar, qual, child.GoType, childVar)
			if err := emitSectionValueResolve(p, child, childVar, "value", prefix+child.GoName, path+"."+child.Name, qual, rtAlias); err != nil {
				return err
			}
			p("if ri,ok:=%s[value.Name];ok{%s[ri]=value}else{%s[value.Name]=len(%s);%s=append(%s,value)}}}}\n", repMap, childDest, repMap, childDest, childDest, childDest)
			continue
		}
		p("if %s!=nil{if %s:=%s.Section(%q);%s!=nil{var value %s%s\n", parentExpr, childVar, parentExpr, child.Name, childVar, qual, child.GoType)
		if err := emitSectionValueResolve(p, child, childVar, "value", prefix+child.GoName, path+"."+child.Name, qual, rtAlias); err != nil {
			return err
		}
		p("%s=value}}\n", childDest)
	}
	return nil
}

func emitSectionValueResolve(p func(string, ...any), sec m.SectionDefinition, sectionVar, dest, prefix, path, qual, rtAlias string) error {
	for _, f := range sec.Fields {
		if f.InputOnly || f.RuntimeOnly {
			continue
		}
		ex, err := expressionWithPkg(f.Default, rtAlias)
		if err != nil {
			return err
		}
		p("{e:=%s.SectionBindingValue(%s,%q,%s,%q,%t,lookup)\n", rtAlias, sectionVar, f.Key, ex, f.Environment, f.EnvironmentNonEmpty)
		if f.Required {
			p("if e==nil{return %sConfig{},fmt.Errorf(%q)}\n", qual, "missing required field "+path+"."+f.Key)
		}
		p("if e!=nil{")
		if f.Policy == m.ProviderBacked {
			p("%s.%s=%s.FieldProvider[%s](r,e,%q,%t)\n", dest, f.GoName, rtAlias, f.ResolvedGoType(), path+"."+f.Key, f.Sensitive)
		} else if f.Parser != "" {
			symbol, _ := parserSymbol(f.Parser)
			p("decoded,err:=decode%s%s(e,options.%s);if err!=nil{return %sConfig{},err}\n", prefix, f.GoName, symbol, qual)
			if f.Sensitive {
				p("if s,ok:=any(&decoded).(interface{SanitizeConfig()error});ok{if err:=s.SanitizeConfig();err!=nil{return %sConfig{},fmt.Errorf(\"sanitize %%s: failed\", %q)}}\n", qual, path+"."+f.Key)
				p("if v,ok:=any(&decoded).(interface{ValidateConfig()error});ok{if err:=v.ValidateConfig();err!=nil{return %sConfig{},fmt.Errorf(\"validate %%s: failed\", %q)}}\n", qual, path+"."+f.Key)
			} else {
				p("if s,ok:=any(&decoded).(interface{SanitizeConfig()error});ok{if err:=s.SanitizeConfig();err!=nil{return %sConfig{},fmt.Errorf(\"sanitize %%s: %%w\", %q, err)}}\n", qual, path+"."+f.Key)
				p("if v,ok:=any(&decoded).(interface{ValidateConfig()error});ok{if err:=v.ValidateConfig();err!=nil{return %sConfig{},fmt.Errorf(\"validate %%s: %%w\", %q, err)}}\n", qual, path+"."+f.Key)
			}
			p("%s.%s=decoded\n", dest, f.GoName)
		} else {
			p("decoded,err:=decode%s%s(ctx,r,e);if err!=nil{return %sConfig{},err}\n", prefix, f.GoName, qual)
			if f.Sensitive {
				p("if s,ok:=any(&decoded).(interface{SanitizeConfig()error});ok{if err:=s.SanitizeConfig();err!=nil{return %sConfig{},fmt.Errorf(\"sanitize %%s: failed\", %q)}}\n", qual, path+"."+f.Key)
				p("if v,ok:=any(&decoded).(interface{ValidateConfig()error});ok{if err:=v.ValidateConfig();err!=nil{return %sConfig{},fmt.Errorf(\"validate %%s: failed\", %q)}}\n", qual, path+"."+f.Key)
			} else {
				p("if s,ok:=any(&decoded).(interface{SanitizeConfig()error});ok{if err:=s.SanitizeConfig();err!=nil{return %sConfig{},fmt.Errorf(\"sanitize %%s: %%w\", %q, err)}}\n", qual, path+"."+f.Key)
				p("if v,ok:=any(&decoded).(interface{ValidateConfig()error});ok{if err:=v.ValidateConfig();err!=nil{return %sConfig{},fmt.Errorf(\"validate %%s: %%w\", %q, err)}}\n", qual, path+"."+f.Key)
			}
			p("%s.%s=decoded\n", dest, f.GoName)
		}
		p("}}\n")
	}
	if err := emitNestedSectionResolve(p, sec, sectionVar, dest, prefix, path, qual, rtAlias); err != nil {
		return err
	}
	p("if s,ok:=any(&%s).(interface{SanitizeConfig()error});ok{if err:=s.SanitizeConfig();err!=nil{return %sConfig{},fmt.Errorf(\"sanitize %%s: %%w\",%q,err)}}\n", dest, qual, path)
	p("if v,ok:=any(&%s).(interface{ValidateConfig()error});ok{if err:=v.ValidateConfig();err!=nil{return %sConfig{},fmt.Errorf(\"validate %%s: %%w\",%q,err)}}\n", dest, qual, path)
	return nil
}

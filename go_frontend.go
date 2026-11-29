package gogenconf

import (
	"fmt"
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"unicode"
)

// GoDiscoveryOptions configures static Go-first schema discovery.
type GoDiscoveryOptions struct {
	Dir              string
	Files            map[string]string
	FS               fs.FS
	RootType         string
	Identity         string
	Version          int
	TypeParsers      map[string]ParserSpec
	TypeFormatters   map[string]FormatterSpec
	TypeInitializers map[string]InitializerSpec
	InterfaceImpls   map[string][]string
	Importer         types.Importer
}

type parsedDirective struct {
	name string
	args string
	span Span
}

type typeDirectives struct {
	isRoot      bool
	identity    string
	version     int
	parser      *rawFuncDirective
	formatter   *rawFuncDirective
	initializer *rawFuncDirective
	impls       []rawImplDirective
	docs        []string
	span        Span
}

type fieldDirectives struct {
	key         string
	aliases     []string
	defaultExpr Expr
	examples    []Expr
	docs        []string
	required    bool
	sensitive   bool
	runtimeOnly bool
	inputOnly   bool
	deprecated  bool
	ignored     bool
	policy      ResolutionPolicy
	env         string
	envNonEmpty bool
	parser      *rawFuncDirective
	keyParser   *rawFuncDirective
	formatter   *rawFuncDirective
	initializer *rawFuncDirective
	impls       []rawImplDirective
	span        Span
	fileImports map[string]string
}

type rawFuncDirective struct {
	ref       string
	delimiter string
	span      Span
	fileImp   map[string]string
}

type rawImplDirective struct {
	iface    string
	concrete string
	alias    string
	span     Span
	fileImp  map[string]string
}

type goDiscoveryCtx struct {
	fset         *token.FileSet
	pkg          *types.Package
	info         *types.Info
	importer     types.Importer
	typeDefs     map[*types.TypeName]*typeDirectives
	structASTs   map[*types.Struct]*ast.StructType
	fileImports  map[*ast.File]map[string]string
	pkgAliases   map[string]string
	imports      map[string]string
	typeModels   map[types.Type]*TypeModel
	model        *Model
	pendingImpls map[string][]resolvedImplSpec
	errorType    types.Type
}

type resolvedImplSpec struct {
	name     string
	concrete types.Type
	span     Span
}

// DiscoverGoModel statically analyzes Go source files using go/ast and go/types
// to construct the canonical recursive configuration Model without executing
// application code or loading plugins.
func DiscoverGoModel(opts GoDiscoveryOptions) (*Model, error) {
	fset := token.NewFileSet()
	astFiles, sourceName, err := loadGoASTFiles(fset, opts)
	if err != nil {
		return nil, err
	}

	imp := opts.Importer
	if imp == nil {
		imp = importer.Default()
	}

	info := &types.Info{
		Types: map[ast.Expr]types.TypeAndValue{},
		Defs:  map[*ast.Ident]types.Object{},
		Uses:  map[*ast.Ident]types.Object{},
	}

	var checkErr error
	cfg := types.Config{
		Importer: imp,
		Error: func(e error) {
			if checkErr == nil {
				checkErr = e
			}
		},
	}
	pkgName := astFiles[0].Name.Name
	pkg, err := cfg.Check(pkgName, fset, astFiles, info)
	if err != nil {
		if te, ok := checkErr.(types.Error); ok {
			return nil, &ConfigError{
				Stage:  StageValidate,
				Source: spanFromTokenPos(fset, te.Pos),
				Err:    fmt.Errorf("type check failed: %s", te.Msg),
			}
		}
		return nil, &ConfigError{
			Stage: StageValidate,
			Err:   fmt.Errorf("type check failed: %w", err),
		}
	}

	errObj := types.Universe.Lookup("error")
	ctx := &goDiscoveryCtx{
		fset:         fset,
		pkg:          pkg,
		info:         info,
		importer:     imp,
		typeDefs:     map[*types.TypeName]*typeDirectives{},
		structASTs:   map[*types.Struct]*ast.StructType{},
		fileImports:  map[*ast.File]map[string]string{},
		pkgAliases:   map[string]string{},
		imports:      map[string]string{},
		typeModels:   map[types.Type]*TypeModel{},
		pendingImpls: map[string][]resolvedImplSpec{},
		errorType:    errObj.Type(),
		model: &Model{
			Package:          pkg.Name(),
			Source:           sourceName,
			Identity:         opts.Identity,
			Version:          opts.Version,
			TypeParsers:      map[string]*ParserSpec{},
			TypeFormatters:   map[string]*FormatterSpec{},
			TypeInitializers: map[string]*InitializerSpec{},
			Imports:          map[string]string{},
		},
	}

	var pkgTypeParsers []struct {
		goType string
		dir    rawFuncDirective
	}
	var pkgTypeFormatters []struct {
		goType string
		dir    rawFuncDirective
	}
	var pkgTypeInitializers []struct {
		goType string
		dir    rawFuncDirective
	}
	var pkgImpls []rawImplDirective

	for _, f := range astFiles {
		fImp := collectFileImports(f)
		ctx.fileImports[f] = fImp
		for alias, path := range fImp {
			if _, exists := ctx.pkgAliases[alias]; !exists {
				ctx.pkgAliases[alias] = path
			}
		}

		if f.Doc != nil {
			dirs, _ := parseCommentDirectives(fset, f.Doc)
			for _, d := range dirs {
				switch d.name {
				case "identity":
					if d.args == "" {
						return nil, configValidateErr(d.span, "gogenconf:identity requires a value")
					}
					if ctx.model.Identity == "" {
						ctx.model.Identity = strings.Fields(d.args)[0]
					}
				case "version":
					v, err := strconv.Atoi(strings.TrimSpace(d.args))
					if err != nil || v < 1 {
						return nil, configValidateErr(d.span, fmt.Sprintf("invalid gogenconf:version %q", d.args))
					}
					if ctx.model.Version == 0 {
						ctx.model.Version = v
					}
				case "type-parser":
					goType, ref, delim, err := parseTypeFuncDirectiveArgs(d.args, d.span)
					if err != nil {
						return nil, err
					}
					pkgTypeParsers = append(pkgTypeParsers, struct {
						goType string
						dir    rawFuncDirective
					}{goType: goType, dir: rawFuncDirective{ref: ref, delimiter: delim, span: d.span, fileImp: fImp}})
				case "type-formatter":
					goType, ref, _, err := parseTypeFuncDirectiveArgs(d.args, d.span)
					if err != nil {
						return nil, err
					}
					pkgTypeFormatters = append(pkgTypeFormatters, struct {
						goType string
						dir    rawFuncDirective
					}{goType: goType, dir: rawFuncDirective{ref: ref, span: d.span, fileImp: fImp}})
				case "type-initializer":
					goType, ref, _, err := parseTypeFuncDirectiveArgs(d.args, d.span)
					if err != nil {
						return nil, err
					}
					pkgTypeInitializers = append(pkgTypeInitializers, struct {
						goType string
						dir    rawFuncDirective
					}{goType: goType, dir: rawFuncDirective{ref: ref, span: d.span, fileImp: fImp}})
				case "impl":
					ri, err := parsePkgImplDirective(d.args, d.span, fImp)
					if err != nil {
						return nil, err
					}
					pkgImpls = append(pkgImpls, ri)
				default:
					return nil, configValidateErr(d.span, fmt.Sprintf("unknown package-level directive gogenconf:%s", d.name))
				}
			}
		}

		for _, decl := range f.Decls {
			gd, ok := decl.(*ast.GenDecl)
			if !ok || gd.Tok != token.TYPE {
				continue
			}
			for _, spec := range gd.Specs {
				ts, ok := spec.(*ast.TypeSpec)
				if !ok {
					continue
				}
				obj, ok := info.Defs[ts.Name].(*types.TypeName)
				if !ok {
					continue
				}
				if stAST, ok := ts.Type.(*ast.StructType); ok {
					if named, ok := obj.Type().(*types.Named); ok {
						if stType, ok := named.Underlying().(*types.Struct); ok {
							ctx.structASTs[stType] = stAST
						}
					}
				}
				td, err := parseTypeDirectives(fset, gd, ts, fImp)
				if err != nil {
					return nil, err
				}
				ctx.typeDefs[obj] = td
				if td.identity != "" && ctx.model.Identity == "" {
					ctx.model.Identity = td.identity
				}
				if td.version > 0 && ctx.model.Version == 0 {
					ctx.model.Version = td.version
				}
			}
		}
	}

	if ctx.model.Version == 0 {
		ctx.model.Version = 1
	}

	// Select root struct type deterministically.
	rootObj, err := ctx.selectRootType(opts.RootType)
	if err != nil {
		return nil, err
	}

	// Resolve options-supplied and directive-supplied TypeParsers / TypeFormatters / TypeInitializers.
	if err := ctx.registerTypeExtensions(opts, pkgTypeParsers, pkgTypeFormatters, pkgTypeInitializers, pkgImpls); err != nil {
		return nil, err
	}

	// Build recursive TypeModel starting from root.
	rootTM, err := ctx.buildNamedTypeModel(rootObj, nil)
	if err != nil {
		return nil, err
	}
	if rootTM.Kind != KindStruct {
		return nil, configValidateErr(rootTM.Span, fmt.Sprintf("root type %s must be a struct", rootObj.Name()))
	}
	ctx.model.Root = rootTM

	for k, v := range ctx.imports {
		ctx.model.Imports[k] = v
	}

	if err := ctx.model.Validate(); err != nil {
		return nil, err
	}
	return ctx.model, nil
}

func loadGoASTFiles(fset *token.FileSet, opts GoDiscoveryOptions) ([]*ast.File, string, error) {
	type srcFile struct {
		name string
		src  []byte
	}
	var inputs []srcFile
	sourceName := opts.Dir

	switch {
	case len(opts.Files) > 0:
		keys := make([]string, 0, len(opts.Files))
		for k := range opts.Files {
			if strings.HasSuffix(k, "_test.go") || !strings.HasSuffix(k, ".go") {
				continue
			}
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			inputs = append(inputs, srcFile{name: k, src: []byte(opts.Files[k])})
		}
		if sourceName == "" && len(keys) > 0 {
			sourceName = keys[0]
		}
	case opts.FS != nil:
		entries, err := fs.ReadDir(opts.FS, ".")
		if err != nil {
			return nil, "", fmt.Errorf("read Go FS: %w", err)
		}
		var names []string
		for _, ent := range entries {
			if ent.IsDir() {
				continue
			}
			name := ent.Name()
			if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
				continue
			}
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			data, err := fs.ReadFile(opts.FS, name)
			if err != nil {
				return nil, "", fmt.Errorf("read Go file %s: %w", name, err)
			}
			inputs = append(inputs, srcFile{name: name, src: data})
		}
		if sourceName == "" {
			sourceName = "."
		}
	case opts.Dir != "":
		entries, err := os.ReadDir(opts.Dir)
		if err != nil {
			return nil, "", fmt.Errorf("read Go directory %s: %w", opts.Dir, err)
		}
		var names []string
		for _, ent := range entries {
			if ent.IsDir() {
				continue
			}
			name := ent.Name()
			if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
				continue
			}
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			full := filepath.Join(opts.Dir, name)
			data, err := os.ReadFile(full)
			if err != nil {
				return nil, "", fmt.Errorf("read Go file %s: %w", full, err)
			}
			inputs = append(inputs, srcFile{name: full, src: data})
		}
	default:
		return nil, "", &ConfigError{
			Stage: StageValidate,
			Err:   fmt.Errorf("DiscoverGoModel requires Dir, Files, or FS"),
		}
	}

	if len(inputs) == 0 {
		return nil, "", &ConfigError{
			Stage: StageValidate,
			Err:   fmt.Errorf("no non-test Go source files found"),
		}
	}

	files := make([]*ast.File, 0, len(inputs))
	for _, in := range inputs {
		af, err := parser.ParseFile(fset, in.name, in.src, parser.ParseComments)
		if err != nil {
			return nil, "", &ConfigError{
				Stage: StageValidate,
				Err:   fmt.Errorf("parse Go source %s: %w", in.name, err),
			}
		}
		files = append(files, af)
	}
	return files, sourceName, nil
}

func collectFileImports(f *ast.File) map[string]string {
	m := map[string]string{}
	for _, imp := range f.Imports {
		path, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			continue
		}
		alias := ""
		if imp.Name != nil {
			alias = imp.Name.Name
		} else {
			if idx := strings.LastIndexByte(path, '/'); idx >= 0 {
				alias = path[idx+1:]
			} else {
				alias = path
			}
		}
		if alias != "" && alias != "_" && alias != "." {
			m[alias] = path
		}
	}
	return m
}

func parseCommentDirectives(fset *token.FileSet, groups ...*ast.CommentGroup) ([]parsedDirective, []string) {
	var dirs []parsedDirective
	var docs []string
	for _, cg := range groups {
		if cg == nil {
			continue
		}
		for _, c := range cg.List {
			text := c.Text
			sp := spanFromTokenPos(fset, c.Pos())
			var lines []string
			if strings.HasPrefix(text, "//") {
				lines = []string{strings.TrimPrefix(text, "//")}
			} else if strings.HasPrefix(text, "/*") && strings.HasSuffix(text, "*/") {
				body := strings.TrimSuffix(strings.TrimPrefix(text, "/*"), "*/")
				lines = strings.Split(body, "\n")
			} else {
				lines = []string{text}
			}
			for _, rawLine := range lines {
				line := strings.TrimSpace(rawLine)
				if rest, ok := strings.CutPrefix(line, "gogenconf:"); ok {
					rest = strings.TrimSpace(rest)
					name, args := splitDirectiveNameArgs(rest)
					dirs = append(dirs, parsedDirective{name: name, args: args, span: sp})
				} else if line != "" {
					docs = append(docs, line)
				}
			}
		}
	}
	return dirs, docs
}

func splitDirectiveNameArgs(s string) (string, string) {
	for i, r := range s {
		if unicode.IsSpace(r) {
			return s[:i], strings.TrimSpace(s[i:])
		}
	}
	return s, ""
}

func parseTypeFuncDirectiveArgs(args string, sp Span) (goType, funcRef, delim string, err error) {
	parts := strings.Fields(args)
	if len(parts) < 2 {
		return "", "", "", configValidateErr(sp, fmt.Sprintf("expected '<GoType> <FuncRef>', got %q", args))
	}
	goType = parts[0]
	funcRef = parts[1]
	for _, extra := range parts[2:] {
		if v, ok := strings.CutPrefix(extra, "delimiter="); ok {
			delim = v
		} else {
			return "", "", "", configValidateErr(sp, fmt.Sprintf("unexpected directive modifier %q", extra))
		}
	}
	return goType, funcRef, delim, nil
}

func parseSingleFuncDirectiveArgs(args string, sp Span) (funcRef, delim string, err error) {
	parts := strings.Fields(args)
	if len(parts) < 1 {
		return "", "", configValidateErr(sp, "expected function reference")
	}
	funcRef = parts[0]
	for _, extra := range parts[1:] {
		if v, ok := strings.CutPrefix(extra, "delimiter="); ok {
			delim = v
		} else {
			return "", "", configValidateErr(sp, fmt.Sprintf("unexpected directive modifier %q", extra))
		}
	}
	return funcRef, delim, nil
}

func parsePkgImplDirective(args string, sp Span, fImp map[string]string) (rawImplDirective, error) {
	parts := strings.Fields(args)
	if len(parts) == 2 {
		return rawImplDirective{iface: parts[0], concrete: parts[1], span: sp, fileImp: fImp}, nil
	}
	if len(parts) == 4 && parts[2] == "as" {
		return rawImplDirective{iface: parts[0], concrete: parts[1], alias: parts[3], span: sp, fileImp: fImp}, nil
	}
	return rawImplDirective{}, configValidateErr(sp, fmt.Sprintf("expected 'gogenconf:impl <Interface> <Concrete> [as <Name>]', got %q", args))
}

func parseTargetImplDirective(args string, sp Span, fImp map[string]string) (rawImplDirective, error) {
	parts := strings.Fields(args)
	if len(parts) == 1 {
		return rawImplDirective{concrete: parts[0], span: sp, fileImp: fImp}, nil
	}
	if len(parts) == 3 && parts[1] == "as" {
		return rawImplDirective{concrete: parts[0], alias: parts[2], span: sp, fileImp: fImp}, nil
	}
	return rawImplDirective{}, configValidateErr(sp, fmt.Sprintf("expected 'gogenconf:impl <Concrete> [as <Name>]', got %q", args))
}

func parseTypeDirectives(fset *token.FileSet, gd *ast.GenDecl, ts *ast.TypeSpec, fImp map[string]string) (*typeDirectives, error) {
	var groups []*ast.CommentGroup
	if len(gd.Specs) == 1 && gd.Doc != nil {
		groups = append(groups, gd.Doc)
	}
	if ts.Doc != nil {
		groups = append(groups, ts.Doc)
	}
	if ts.Comment != nil {
		groups = append(groups, ts.Comment)
	}
	dirs, docs := parseCommentDirectives(fset, groups...)
	td := &typeDirectives{
		docs: docs,
		span: spanFromTokenPos(fset, ts.Pos()),
	}
	for _, d := range dirs {
		switch d.name {
		case "root":
			td.isRoot = true
			if d.args != "" {
				parts := strings.Fields(d.args)
				for i := 0; i < len(parts); i++ {
					if parts[i] == "version" && i+1 < len(parts) {
						v, err := strconv.Atoi(parts[i+1])
						if err != nil || v < 1 {
							return nil, configValidateErr(d.span, fmt.Sprintf("invalid gogenconf:root version %q", parts[i+1]))
						}
						td.version = v
						i++
					} else if td.identity == "" {
						td.identity = parts[i]
					}
				}
			}
		case "identity":
			if d.args == "" {
				return nil, configValidateErr(d.span, "gogenconf:identity requires a value")
			}
			td.identity = strings.Fields(d.args)[0]
		case "version":
			v, err := strconv.Atoi(strings.TrimSpace(d.args))
			if err != nil || v < 1 {
				return nil, configValidateErr(d.span, fmt.Sprintf("invalid gogenconf:version %q", d.args))
			}
			td.version = v
		case "parser":
			ref, delim, err := parseSingleFuncDirectiveArgs(d.args, d.span)
			if err != nil {
				return nil, err
			}
			td.parser = &rawFuncDirective{ref: ref, delimiter: delim, span: d.span, fileImp: fImp}
		case "formatter":
			ref, _, err := parseSingleFuncDirectiveArgs(d.args, d.span)
			if err != nil {
				return nil, err
			}
			td.formatter = &rawFuncDirective{ref: ref, span: d.span, fileImp: fImp}
		case "initializer":
			ref, _, err := parseSingleFuncDirectiveArgs(d.args, d.span)
			if err != nil {
				return nil, err
			}
			td.initializer = &rawFuncDirective{ref: ref, span: d.span, fileImp: fImp}
		case "impl":
			ri, err := parseTargetImplDirective(d.args, d.span, fImp)
			if err != nil {
				return nil, err
			}
			td.impls = append(td.impls, ri)
		default:
			return nil, configValidateErr(d.span, fmt.Sprintf("unknown type directive gogenconf:%s", d.name))
		}
	}
	return td, nil
}

func parseFieldDirectives(fset *token.FileSet, f *ast.Field, fImp map[string]string) (*fieldDirectives, error) {
	dirs, docs := parseCommentDirectives(fset, f.Doc, f.Comment)
	fd := &fieldDirectives{
		docs:        docs,
		span:        spanFromTokenPos(fset, f.Pos()),
		fileImports: fImp,
	}

	// Parse optional gogenconf struct tag.
	if f.Tag != nil {
		if rawTag, err := strconv.Unquote(f.Tag.Value); err == nil {
			if tagVal, ok := reflect.StructTag(rawTag).Lookup("gogenconf"); ok {
				if err := applyFieldStructTag(fd, tagVal); err != nil {
					return nil, err
				}
			}
		}
	}

	for _, d := range dirs {
		switch d.name {
		case "key":
			if d.args == "" {
				return nil, configValidateErr(d.span, "gogenconf:key requires a value")
			}
			fd.key = strings.Fields(d.args)[0]
		case "alias":
			if d.args == "" {
				return nil, configValidateErr(d.span, "gogenconf:alias requires at least one alias")
			}
			for _, tok := range strings.FieldsFunc(d.args, func(r rune) bool { return r == ',' || unicode.IsSpace(r) }) {
				if tok != "" {
					fd.aliases = append(fd.aliases, tok)
				}
			}
		case "default":
			if d.args == "" {
				return nil, configValidateErr(d.span, "gogenconf:default requires an expression")
			}
			expr, err := ParseExpr(d.args)
			if err != nil {
				return nil, configValidateErr(d.span, fmt.Sprintf("invalid gogenconf:default %q: %v", d.args, err))
			}
			fd.defaultExpr = expr
		case "example":
			if d.args == "" {
				return nil, configValidateErr(d.span, "gogenconf:example requires an expression")
			}
			expr, err := ParseExpr(d.args)
			if err != nil {
				return nil, configValidateErr(d.span, fmt.Sprintf("invalid gogenconf:example %q: %v", d.args, err))
			}
			fd.examples = append(fd.examples, expr)
		case "parser":
			ref, delim, err := parseSingleFuncDirectiveArgs(d.args, d.span)
			if err != nil {
				return nil, err
			}
			fd.parser = &rawFuncDirective{ref: ref, delimiter: delim, span: d.span, fileImp: fImp}
		case "key-parser", "key_parser":
			ref, delim, err := parseSingleFuncDirectiveArgs(d.args, d.span)
			if err != nil {
				return nil, err
			}
			fd.keyParser = &rawFuncDirective{ref: ref, delimiter: delim, span: d.span, fileImp: fImp}
		case "formatter":
			ref, _, err := parseSingleFuncDirectiveArgs(d.args, d.span)
			if err != nil {
				return nil, err
			}
			fd.formatter = &rawFuncDirective{ref: ref, span: d.span, fileImp: fImp}
		case "initializer":
			ref, _, err := parseSingleFuncDirectiveArgs(d.args, d.span)
			if err != nil {
				return nil, err
			}
			fd.initializer = &rawFuncDirective{ref: ref, span: d.span, fileImp: fImp}
		case "impl":
			ri, err := parseTargetImplDirective(d.args, d.span, fImp)
			if err != nil {
				return nil, err
			}
			fd.impls = append(fd.impls, ri)
		case "required":
			b, err := parseOptionalDirectiveBool(d.args, d.span)
			if err != nil {
				return nil, err
			}
			fd.required = b
		case "sensitive":
			b, err := parseOptionalDirectiveBool(d.args, d.span)
			if err != nil {
				return nil, err
			}
			fd.sensitive = b
		case "runtime-only", "runtime_only":
			b, err := parseOptionalDirectiveBool(d.args, d.span)
			if err != nil {
				return nil, err
			}
			fd.runtimeOnly = b
		case "input-only", "input_only":
			b, err := parseOptionalDirectiveBool(d.args, d.span)
			if err != nil {
				return nil, err
			}
			fd.inputOnly = b
		case "deprecated":
			b, err := parseOptionalDirectiveBool(d.args, d.span)
			if err != nil {
				return nil, err
			}
			fd.deprecated = b
		case "ignore":
			fd.ignored = true
		case "policy":
			val := strings.TrimSpace(d.args)
			if val != "" && val != string(ProviderBacked) {
				return nil, configValidateErr(d.span, fmt.Sprintf("invalid policy %q", val))
			}
			fd.policy = ResolutionPolicy(val)
		case "env":
			parts := strings.Fields(d.args)
			if len(parts) == 0 {
				return nil, configValidateErr(d.span, "gogenconf:env requires a variable name")
			}
			fd.env = parts[0]
			for _, extra := range parts[1:] {
				if extra == "non_empty" || extra == "non-empty" {
					fd.envNonEmpty = true
				} else {
					return nil, configValidateErr(d.span, fmt.Sprintf("unknown env modifier %q", extra))
				}
			}
		default:
			return nil, configValidateErr(d.span, fmt.Sprintf("unknown field directive gogenconf:%s", d.name))
		}
	}
	return fd, nil
}

func applyFieldStructTag(fd *fieldDirectives, tagVal string) error {
	if tagVal == "" {
		return nil
	}
	if tagVal == "-" {
		fd.ignored = true
		return nil
	}
	for _, rawPart := range strings.Split(tagVal, ",") {
		part := strings.TrimSpace(rawPart)
		if part == "" {
			continue
		}
		if k, v, hasEq := strings.Cut(part, "="); hasEq {
			k = strings.TrimSpace(k)
			v = strings.TrimSpace(v)
			switch k {
			case "key":
				fd.key = v
			case "alias", "aliases":
				for _, a := range strings.Split(v, "|") {
					a = strings.TrimSpace(a)
					if a != "" {
						fd.aliases = append(fd.aliases, a)
					}
				}
			case "default":
				expr, err := ParseExpr(v)
				if err != nil {
					return configValidateErr(fd.span, fmt.Sprintf("invalid tag default %q: %v", v, err))
				}
				fd.defaultExpr = expr
			case "parser":
				fd.parser = &rawFuncDirective{ref: v, span: fd.span, fileImp: fd.fileImports}
			case "key_parser", "key-parser":
				fd.keyParser = &rawFuncDirective{ref: v, span: fd.span, fileImp: fd.fileImports}
			case "formatter":
				fd.formatter = &rawFuncDirective{ref: v, span: fd.span, fileImp: fd.fileImports}
			case "initializer":
				fd.initializer = &rawFuncDirective{ref: v, span: fd.span, fileImp: fd.fileImports}
			case "env":
				fd.env = v
			case "policy":
				if v != "" && v != string(ProviderBacked) {
					return configValidateErr(fd.span, fmt.Sprintf("invalid tag policy %q", v))
				}
				fd.policy = ResolutionPolicy(v)
			default:
				return configValidateErr(fd.span, fmt.Sprintf("unknown gogenconf struct tag option %q", k))
			}
			continue
		}
		switch part {
		case "-":
			fd.ignored = true
		case "required":
			fd.required = true
		case "sensitive":
			fd.sensitive = true
		case "runtime_only", "runtime-only":
			fd.runtimeOnly = true
		case "input_only", "input-only":
			fd.inputOnly = true
		case "deprecated":
			fd.deprecated = true
		case "env_non_empty", "env-non-empty":
			fd.envNonEmpty = true
		default:
			return configValidateErr(fd.span, fmt.Sprintf("unknown gogenconf struct tag option %q", part))
		}
	}
	return nil
}

func parseOptionalDirectiveBool(args string, sp Span) (bool, error) {
	trimmed := strings.TrimSpace(args)
	if trimmed == "" {
		return true, nil
	}
	b, err := strconv.ParseBool(trimmed)
	if err != nil {
		return false, configValidateErr(sp, fmt.Sprintf("invalid boolean %q", trimmed))
	}
	return b, nil
}

func (c *goDiscoveryCtx) selectRootType(rootName string) (*types.TypeName, error) {
	if rootName != "" {
		obj := c.pkg.Scope().Lookup(rootName)
		tn, ok := obj.(*types.TypeName)
		if !ok {
			return nil, &ConfigError{
				Stage: StageValidate,
				Err:   fmt.Errorf("requested root type %q not found in package %s", rootName, c.pkg.Name()),
			}
		}
		return tn, nil
	}

	var annotated []*types.TypeName
	for tn, td := range c.typeDefs {
		if td.isRoot {
			annotated = append(annotated, tn)
		}
	}
	sort.Slice(annotated, func(i, j int) bool { return annotated[i].Name() < annotated[j].Name() })
	if len(annotated) > 1 {
		return nil, configValidateErr(c.typeDefs[annotated[0]].span, fmt.Sprintf("multiple types annotated with gogenconf:root (%s, %s)", annotated[0].Name(), annotated[1].Name()))
	}
	if len(annotated) == 1 {
		return annotated[0], nil
	}

	if obj := c.pkg.Scope().Lookup("Config"); obj != nil {
		if tn, ok := obj.(*types.TypeName); ok {
			return tn, nil
		}
	}
	return nil, &ConfigError{
		Stage: StageValidate,
		Err:   fmt.Errorf("no root configuration struct found in package %s (annotate a struct with '// gogenconf:root' or name it 'Config')", c.pkg.Name()),
	}
}

func (c *goDiscoveryCtx) registerTypeExtensions(
	opts GoDiscoveryOptions,
	pkgParsers []struct {
		goType string
		dir    rawFuncDirective
	},
	pkgFormatters []struct {
		goType string
		dir    rawFuncDirective
	},
	pkgInitializers []struct {
		goType string
		dir    rawFuncDirective
	},
	pkgImpls []rawImplDirective,
) error {
	// Options type parsers (with deterministic key order).
	if len(opts.TypeParsers) > 0 {
		keys := sortedMapKeys(opts.TypeParsers)
		for _, k := range keys {
			spec := opts.TypeParsers[k]
			t, err := c.resolveTypeString(k, spec.Span, c.pkgAliases)
			if err != nil {
				return err
			}
			resolved, err := c.resolveParser(rawFuncDirective{ref: spec.FuncRef, delimiter: spec.Delimiter, span: spec.Span, fileImp: c.pkgAliases}, t)
			if err != nil {
				return err
			}
			c.model.TypeParsers[c.typeKey(t)] = resolved
		}
	}
	for _, item := range pkgParsers {
		t, err := c.resolveTypeString(item.goType, item.dir.span, item.dir.fileImp)
		if err != nil {
			return err
		}
		resolved, err := c.resolveParser(item.dir, t)
		if err != nil {
			return err
		}
		c.model.TypeParsers[c.typeKey(t)] = resolved
	}

	if len(opts.TypeFormatters) > 0 {
		keys := sortedMapKeys(opts.TypeFormatters)
		for _, k := range keys {
			spec := opts.TypeFormatters[k]
			t, err := c.resolveTypeString(k, spec.Span, c.pkgAliases)
			if err != nil {
				return err
			}
			resolved, err := c.resolveFormatter(rawFuncDirective{ref: spec.FuncRef, span: spec.Span, fileImp: c.pkgAliases}, t)
			if err != nil {
				return err
			}
			c.model.TypeFormatters[c.typeKey(t)] = resolved
		}
	}
	for _, item := range pkgFormatters {
		t, err := c.resolveTypeString(item.goType, item.dir.span, item.dir.fileImp)
		if err != nil {
			return err
		}
		resolved, err := c.resolveFormatter(item.dir, t)
		if err != nil {
			return err
		}
		c.model.TypeFormatters[c.typeKey(t)] = resolved
	}

	if len(opts.TypeInitializers) > 0 {
		keys := sortedMapKeys(opts.TypeInitializers)
		for _, k := range keys {
			spec := opts.TypeInitializers[k]
			t, err := c.resolveTypeString(k, spec.Span, c.pkgAliases)
			if err != nil {
				return err
			}
			resolved, err := c.resolveInitializer(rawFuncDirective{ref: spec.FuncRef, span: spec.Span, fileImp: c.pkgAliases}, t)
			if err != nil {
				return err
			}
			c.model.TypeInitializers[c.typeKey(t)] = resolved
		}
	}
	for _, item := range pkgInitializers {
		t, err := c.resolveTypeString(item.goType, item.dir.span, item.dir.fileImp)
		if err != nil {
			return err
		}
		resolved, err := c.resolveInitializer(item.dir, t)
		if err != nil {
			return err
		}
		c.model.TypeInitializers[c.typeKey(t)] = resolved
	}

	// Options interface implementations.
	if len(opts.InterfaceImpls) > 0 {
		ifaceKeys := sortedMapKeys(opts.InterfaceImpls)
		for _, ifaceStr := range ifaceKeys {
			it, err := c.resolveTypeString(ifaceStr, Span{}, c.pkgAliases)
			if err != nil {
				return err
			}
			iface, ok := it.Underlying().(*types.Interface)
			if !ok {
				return fmt.Errorf("InterfaceImpls key %q is not an interface type", ifaceStr)
			}
			for _, concreteStr := range opts.InterfaceImpls[ifaceStr] {
				ri := rawImplDirective{iface: ifaceStr, concrete: concreteStr, fileImp: c.pkgAliases}
				spec, err := c.validateAndBuildImplSpec(iface, it, ri)
				if err != nil {
					return err
				}
				c.pendingImpls[c.typeKey(it)] = append(c.pendingImpls[c.typeKey(it)], spec)
			}
		}
	}

	// Package-level // gogenconf:impl <Interface> <Concrete> [as <Name>]
	for _, ri := range pkgImpls {
		it, err := c.resolveTypeString(ri.iface, ri.span, ri.fileImp)
		if err != nil {
			return err
		}
		iface, ok := it.Underlying().(*types.Interface)
		if !ok {
			return configValidateErr(ri.span, fmt.Sprintf("type %q in gogenconf:impl is not an interface", ri.iface))
		}
		spec, err := c.validateAndBuildImplSpec(iface, it, ri)
		if err != nil {
			return err
		}
		c.pendingImpls[c.typeKey(it)] = append(c.pendingImpls[c.typeKey(it)], spec)
	}
	return nil
}

func (c *goDiscoveryCtx) validateAndBuildImplSpec(iface *types.Interface, ifaceType types.Type, ri rawImplDirective) (resolvedImplSpec, error) {
	ct, err := c.resolveTypeString(ri.concrete, ri.span, ri.fileImp)
	if err != nil {
		return resolvedImplSpec{}, err
	}
	chosenType := ct
	if !types.Implements(ct, iface) {
		ptr := types.NewPointer(ct)
		if types.Implements(ptr, iface) {
			chosenType = ptr
		} else {
			return resolvedImplSpec{}, configValidateErr(ri.span, fmt.Sprintf("concrete type %s does not implement interface %s", c.typeKey(ct), c.typeKey(ifaceType)))
		}
	}
	name := ri.alias
	if name == "" {
		base := ct
		if ptr, ok := ct.(*types.Pointer); ok {
			base = ptr.Elem()
		}
		if named, ok := base.(*types.Named); ok {
			name = named.Obj().Name()
		} else {
			name = c.typeKey(base)
		}
	}
	return resolvedImplSpec{
		name:     name,
		concrete: chosenType,
		span:     ri.span,
	}, nil
}

func (c *goDiscoveryCtx) resolveTypeString(typeStr string, sp Span, fileImp map[string]string) (types.Type, error) {
	trimmed := strings.TrimSpace(typeStr)
	if ptrElem, ok := strings.CutPrefix(trimmed, "*"); ok {
		elem, err := c.resolveTypeString(ptrElem, sp, fileImp)
		if err != nil {
			return nil, err
		}
		return types.NewPointer(elem), nil
	}
	if sliceElem, ok := strings.CutPrefix(trimmed, "[]"); ok {
		elem, err := c.resolveTypeString(sliceElem, sp, fileImp)
		if err != nil {
			return nil, err
		}
		return types.NewSlice(elem), nil
	}
	if dot := strings.LastIndexByte(trimmed, '.'); dot > 0 {
		pkgPart := trimmed[:dot]
		typeName := trimmed[dot+1:]
		pkg, err := c.importPackageByRef(pkgPart, sp, fileImp)
		if err != nil {
			return nil, err
		}
		obj := pkg.Scope().Lookup(typeName)
		if obj == nil {
			return nil, configValidateErr(sp, fmt.Sprintf("type %q not found in package %s", typeName, pkg.Path()))
		}
		return obj.Type(), nil
	}
	if obj := c.pkg.Scope().Lookup(trimmed); obj != nil {
		return obj.Type(), nil
	}
	if obj := types.Universe.Lookup(trimmed); obj != nil {
		return obj.Type(), nil
	}
	return nil, configValidateErr(sp, fmt.Sprintf("unknown Go type %q", typeStr))
}

func (c *goDiscoveryCtx) importPackageByRef(pkgPart string, sp Span, fileImp map[string]string) (*types.Package, error) {
	importPath := ""
	if strings.Contains(pkgPart, "/") {
		importPath = pkgPart
	} else if fileImp != nil && fileImp[pkgPart] != "" {
		importPath = fileImp[pkgPart]
	} else if c.pkgAliases[pkgPart] != "" {
		importPath = c.pkgAliases[pkgPart]
	} else {
		importPath = pkgPart
	}
	if importPath == c.pkg.Path() {
		return c.pkg, nil
	}
	for _, imp := range c.pkg.Imports() {
		if imp.Path() == importPath {
			c.recordImport(imp)
			return imp, nil
		}
	}
	pkg, err := c.importer.Import(importPath)
	if err != nil {
		return nil, configValidateErr(sp, fmt.Sprintf("cannot resolve package %q (%s): %v", pkgPart, importPath, err))
	}
	c.recordImport(pkg)
	return pkg, nil
}

func (c *goDiscoveryCtx) recordImport(pkg *types.Package) {
	if pkg == nil || pkg == c.pkg || pkg.Path() == "" {
		return
	}
	name := pkg.Name()
	for alias, existingPath := range c.imports {
		if existingPath == pkg.Path() {
			return
		}
		if alias == name {
			// Disambiguate colliding package names deterministically.
			for n := 2; ; n++ {
				cand := fmt.Sprintf("%s%d", name, n)
				if _, used := c.imports[cand]; !used {
					c.imports[cand] = pkg.Path()
					return
				}
			}
		}
	}
	c.imports[name] = pkg.Path()
}

func (c *goDiscoveryCtx) resolveFuncObject(dir rawFuncDirective) (*types.Func, string, string, error) {
	ref := strings.TrimSpace(dir.ref)
	if ref == "" {
		return nil, "", "", configValidateErr(dir.span, "empty function reference")
	}
	if dot := strings.LastIndexByte(ref, '.'); dot >= 0 {
		pkgPart := ref[:dot]
		funcName := ref[dot+1:]
		if pkgPart == "" || funcName == "" {
			return nil, "", "", configValidateErr(dir.span, fmt.Sprintf("invalid function reference %q", ref))
		}
		pkg, err := c.importPackageByRef(pkgPart, dir.span, dir.fileImp)
		if err != nil {
			return nil, "", "", err
		}
		obj := pkg.Scope().Lookup(funcName)
		fn, ok := obj.(*types.Func)
		if !ok {
			return nil, "", "", configValidateErr(dir.span, fmt.Sprintf("%q is not a function in package %s", ref, pkg.Path()))
		}
		return fn, pkg.Path(), funcName, nil
	}

	obj := c.pkg.Scope().Lookup(ref)
	fn, ok := obj.(*types.Func)
	if !ok {
		return nil, "", "", configValidateErr(dir.span, fmt.Sprintf("function %q not found in package %s", ref, c.pkg.Name()))
	}
	return fn, c.pkg.Path(), ref, nil
}

func (c *goDiscoveryCtx) resolveParser(dir rawFuncDirective, targetType types.Type) (*ParserSpec, error) {
	fn, impPath, fnName, err := c.resolveFuncObject(dir)
	if err != nil {
		return nil, err
	}
	sig := fn.Type().(*types.Signature)
	if sig.Variadic() || sig.Params().Len() != 1 || !types.Identical(sig.Params().At(0).Type(), types.Typ[types.String]) {
		return nil, configValidateErr(dir.span, fmt.Sprintf("parser %s must accept a single string argument (func(string) T or func(string) (T, error)), got %s", dir.ref, sig))
	}
	res := sig.Results()
	returnsErr := false
	switch res.Len() {
	case 1:
	case 2:
		if !types.Identical(res.At(1).Type(), c.errorType) {
			return nil, configValidateErr(dir.span, fmt.Sprintf("parser %s second return value must be error, got %s", dir.ref, res.At(1).Type()))
		}
		returnsErr = true
	default:
		return nil, configValidateErr(dir.span, fmt.Sprintf("parser %s must return T or (T, error), got %s", dir.ref, sig))
	}
	retType := res.At(0).Type()
	if !parserReturnMatchesTarget(retType, targetType) {
		return nil, configValidateErr(dir.span, fmt.Sprintf("parser %s return type %s is not assignable to %s", dir.ref, retType, targetType))
	}
	return &ParserSpec{
		FuncRef:      dir.ref,
		ImportPath:   impPath,
		FuncName:     fnName,
		ReturnsError: returnsErr,
		Delimiter:    dir.delimiter,
		Span:         dir.span,
	}, nil
}

func parserReturnMatchesTarget(retType, targetType types.Type) bool {
	if types.AssignableTo(retType, targetType) {
		return true
	}
	if ptr, ok := targetType.(*types.Pointer); ok {
		return types.AssignableTo(retType, ptr.Elem())
	}
	return false
}

func (c *goDiscoveryCtx) resolveFieldParser(dir rawFuncDirective, targetType types.Type) (*ParserSpec, error) {
	fn, impPath, fnName, err := c.resolveFuncObject(dir)
	if err != nil {
		return nil, err
	}
	sig := fn.Type().(*types.Signature)
	if sig.Variadic() || sig.Params().Len() != 1 || !types.Identical(sig.Params().At(0).Type(), types.Typ[types.String]) {
		return nil, configValidateErr(dir.span, fmt.Sprintf("parser %s must accept a single string argument (func(string) T or func(string) (T, error)), got %s", dir.ref, sig))
	}
	res := sig.Results()
	returnsErr := false
	switch res.Len() {
	case 1:
	case 2:
		if !types.Identical(res.At(1).Type(), c.errorType) {
			return nil, configValidateErr(dir.span, fmt.Sprintf("parser %s second return value must be error, got %s", dir.ref, res.At(1).Type()))
		}
		returnsErr = true
	default:
		return nil, configValidateErr(dir.span, fmt.Sprintf("parser %s must return T or (T, error), got %s", dir.ref, sig))
	}
	retType := res.At(0).Type()
	ok := parserReturnMatchesTarget(retType, targetType)
	if !ok {
		switch u := targetType.Underlying().(type) {
		case *types.Slice:
			if !isByteSliceType(u) {
				ok = parserReturnMatchesTarget(retType, u.Elem())
			}
		case *types.Map:
			ok = parserReturnMatchesTarget(retType, u.Elem())
		}
	}
	if !ok {
		return nil, configValidateErr(dir.span, fmt.Sprintf("parser %s return type %s is not assignable to %s", dir.ref, retType, targetType))
	}
	return &ParserSpec{
		FuncRef:      dir.ref,
		ImportPath:   impPath,
		FuncName:     fnName,
		ReturnsError: returnsErr,
		Delimiter:    dir.delimiter,
		Span:         dir.span,
	}, nil
}

func (c *goDiscoveryCtx) resolveFormatter(dir rawFuncDirective, targetType types.Type) (*FormatterSpec, error) {
	fn, impPath, fnName, err := c.resolveFuncObject(dir)
	if err != nil {
		return nil, err
	}
	sig := fn.Type().(*types.Signature)
	if sig.Variadic() || sig.Params().Len() != 1 {
		return nil, configValidateErr(dir.span, fmt.Sprintf("formatter %s must accept a single argument (func(T) string or func(T) (string, error)), got %s", dir.ref, sig))
	}
	paramType := sig.Params().At(0).Type()
	paramMatch := types.AssignableTo(targetType, paramType)
	if !paramMatch {
		switch u := targetType.Underlying().(type) {
		case *types.Slice:
			if !isByteSliceType(u) {
				paramMatch = types.AssignableTo(u.Elem(), paramType)
			}
		case *types.Map:
			paramMatch = types.AssignableTo(u.Elem(), paramType)
		case *types.Pointer:
			paramMatch = types.AssignableTo(u.Elem(), paramType)
		}
	}
	if !paramMatch {
		return nil, configValidateErr(dir.span, fmt.Sprintf("formatter %s parameter type %s does not accept %s", dir.ref, paramType, targetType))
	}
	res := sig.Results()
	returnsErr := false
	switch res.Len() {
	case 1:
	case 2:
		if !types.Identical(res.At(1).Type(), c.errorType) {
			return nil, configValidateErr(dir.span, fmt.Sprintf("formatter %s second return value must be error, got %s", dir.ref, res.At(1).Type()))
		}
		returnsErr = true
	default:
		return nil, configValidateErr(dir.span, fmt.Sprintf("formatter %s must return string or (string, error), got %s", dir.ref, sig))
	}
	if !types.Identical(res.At(0).Type(), types.Typ[types.String]) {
		return nil, configValidateErr(dir.span, fmt.Sprintf("formatter %s first return value must be string, got %s", dir.ref, res.At(0).Type()))
	}
	return &FormatterSpec{
		FuncRef:      dir.ref,
		ImportPath:   impPath,
		FuncName:     fnName,
		ReturnsError: returnsErr,
		Span:         dir.span,
	}, nil
}

func (c *goDiscoveryCtx) resolveInitializer(dir rawFuncDirective, targetType types.Type) (*InitializerSpec, error) {
	fn, impPath, fnName, err := c.resolveFuncObject(dir)
	if err != nil {
		return nil, err
	}
	sig := fn.Type().(*types.Signature)
	if sig.Variadic() || sig.Params().Len() != 0 {
		return nil, configValidateErr(dir.span, fmt.Sprintf("initializer %s must take zero parameters (func() T or func() (T, error)), got %s", dir.ref, sig))
	}
	res := sig.Results()
	returnsErr := false
	switch res.Len() {
	case 1:
	case 2:
		if !types.Identical(res.At(1).Type(), c.errorType) {
			return nil, configValidateErr(dir.span, fmt.Sprintf("initializer %s second return value must be error, got %s", dir.ref, res.At(1).Type()))
		}
		returnsErr = true
	default:
		return nil, configValidateErr(dir.span, fmt.Sprintf("initializer %s must return T or (T, error), got %s", dir.ref, sig))
	}
	retType := res.At(0).Type()
	if !parserReturnMatchesTarget(retType, targetType) {
		return nil, configValidateErr(dir.span, fmt.Sprintf("initializer %s return type %s is not assignable to %s", dir.ref, retType, targetType))
	}
	return &InitializerSpec{
		FuncRef:      dir.ref,
		ImportPath:   impPath,
		FuncName:     fnName,
		ReturnsError: returnsErr,
		Span:         dir.span,
	}, nil
}

func (c *goDiscoveryCtx) typeKey(t types.Type) string {
	return types.TypeString(t, func(p *types.Package) string {
		if p == nil || p == c.pkg {
			return ""
		}
		return p.Name()
	})
}

func (c *goDiscoveryCtx) buildNamedTypeModel(tn *types.TypeName, fieldParser *ParserSpec) (*TypeModel, error) {
	return c.buildTypeModel(tn.Type(), tn, fieldParser, nil, nil)
}

func (c *goDiscoveryCtx) buildTypeModel(t types.Type, tn *types.TypeName, fieldParser *ParserSpec, keyFieldParser *ParserSpec, fieldImpls []rawImplDirective) (*TypeModel, error) {
	key := c.typeKey(t)

	// Record any external package referenced by this type.
	c.recordTypePackage(t)

	// Cached check (only for named types / structs / interfaces without field-specific overrides).
	if len(fieldImpls) == 0 && fieldParser == nil && keyFieldParser == nil {
		if cached, ok := c.typeModels[t]; ok {
			return cached, nil
		}
	}

	var td *typeDirectives
	if tn != nil {
		td = c.typeDefs[tn]
	} else if named, ok := t.(*types.Named); ok {
		td = c.typeDefs[named.Obj()]
	}

	var typeParser *ParserSpec
	var typeFormatter *FormatterSpec
	var typeInit *InitializerSpec
	var docs []string
	var sp Span
	if td != nil {
		docs = append([]string(nil), td.docs...)
		sp = td.span
		if td.parser != nil {
			p, err := c.resolveParser(*td.parser, t)
			if err != nil {
				return nil, err
			}
			typeParser = p
		}
		if td.formatter != nil {
			f, err := c.resolveFormatter(*td.formatter, t)
			if err != nil {
				return nil, err
			}
			typeFormatter = f
		}
		if td.initializer != nil {
			in, err := c.resolveInitializer(*td.initializer, t)
			if err != nil {
				return nil, err
			}
			typeInit = in
		}
	}

	// Merge model-level type registry if no type-level directive existed.
	if typeParser == nil && c.model.TypeParsers[key] != nil {
		typeParser = c.model.TypeParsers[key]
	}
	if typeFormatter == nil && c.model.TypeFormatters[key] != nil {
		typeFormatter = c.model.TypeFormatters[key]
	}
	if typeInit == nil && c.model.TypeInitializers[key] != nil {
		typeInit = c.model.TypeInitializers[key]
	}

	// Check explicit parser attached to a named or external opaque type (e.g. *url.URL, *regexp.Regexp, time.Time).
	effectiveParser := fieldParser
	if effectiveParser == nil {
		effectiveParser = typeParser
	}

	switch u := t.Underlying().(type) {
	case *types.Struct:
		// External structs without an explicit parser MUST fail closed (no implicit inference).
		if isExternalType(t, c.pkg) && effectiveParser == nil {
			return nil, configValidateErr(sp, fmt.Sprintf("type %s requires an explicit registered parser (no implicit external parser inference)", key))
		}
		// Any struct (external or local opaque) with an explicit parser behaves as a custom scalar.
		if effectiveParser != nil {
			tm := &TypeModel{
				Kind:          KindScalar,
				GoType:        key,
				GoName:        typeGoName(t, tn),
				ImportPath:    typeImportPath(t),
				Documentation: docs,
				Parser:        typeParser,
				Formatter:     typeFormatter,
				Initializer:   typeInit,
				Span:          sp,
			}
			if fieldParser == nil {
				c.typeModels[t] = tm
			}
			return tm, nil
		}

		// Local or struct-modeled configuration object.
		tm := &TypeModel{
			Kind:          KindStruct,
			GoType:        key,
			GoName:        typeGoName(t, tn),
			ImportPath:    typeImportPath(t),
			Documentation: docs,
			Parser:        typeParser,
			Formatter:     typeFormatter,
			Initializer:   typeInit,
			Span:          sp,
		}
		c.typeModels[t] = tm
		if err := c.populateStructFields(tm, u); err != nil {
			return nil, err
		}
		return tm, nil

	case *types.Map:
		keyTM, err := c.buildTypeModel(u.Key(), nil, keyFieldParser, nil, nil)
		if err != nil {
			return nil, err
		}
		elemTM, err := c.buildTypeModel(u.Elem(), nil, fieldParser, nil, nil)
		if err != nil {
			return nil, err
		}
		return &TypeModel{
			Kind:          KindMap,
			GoType:        key,
			KeyType:       keyTM,
			ElemType:      elemTM,
			Documentation: docs,
			Parser:        typeParser,
			Formatter:     typeFormatter,
			Initializer:   typeInit,
			Span:          sp,
		}, nil

	case *types.Slice:
		if isByteSliceType(u) {
			return &TypeModel{
				Kind:          KindScalar,
				GoType:        "[]byte",
				Documentation: docs,
				Parser:        typeParser,
				Formatter:     typeFormatter,
				Initializer:   typeInit,
				Span:          sp,
			}, nil
		}
		elemTM, err := c.buildTypeModel(u.Elem(), nil, fieldParser, nil, nil)
		if err != nil {
			return nil, err
		}
		return &TypeModel{
			Kind:          KindSlice,
			GoType:        key,
			ElemType:      elemTM,
			Documentation: docs,
			Parser:        typeParser,
			Formatter:     typeFormatter,
			Initializer:   typeInit,
			Span:          sp,
		}, nil

	case *types.Pointer:
		// If a parser is registered at pointer level (e.g. *url.URL or *regexp.Regexp),
		// model the pointer directly as a custom scalar value.
		if effectiveParser != nil && !isStructInCurrentPkg(u.Elem(), c.pkg) {
			tm := &TypeModel{
				Kind:          KindScalar,
				GoType:        key,
				ImportPath:    typeImportPath(u.Elem()),
				Documentation: docs,
				Parser:        typeParser,
				Formatter:     typeFormatter,
				Initializer:   typeInit,
				Span:          sp,
			}
			if fieldParser == nil {
				c.typeModels[t] = tm
			}
			return tm, nil
		}
		// Pointer to external non-builtin type without explicit parser must fail closed.
		if isExternalType(u.Elem(), c.pkg) && !isBuiltinScalarType(u.Elem()) && effectiveParser == nil {
			return nil, configValidateErr(sp, fmt.Sprintf("type %s requires an explicit registered parser (no implicit external parser inference)", key))
		}
		elemTM, err := c.buildTypeModel(u.Elem(), nil, effectiveParser, nil, fieldImpls)
		if err != nil {
			return nil, err
		}
		return &TypeModel{
			Kind:          KindPointer,
			GoType:        key,
			ElemType:      elemTM,
			Documentation: docs,
			Parser:        typeParser,
			Formatter:     typeFormatter,
			Initializer:   typeInit,
			Span:          sp,
		}, nil

	case *types.Interface:
		tm := &TypeModel{
			Kind:          KindInterface,
			GoType:        key,
			GoName:        typeGoName(t, tn),
			ImportPath:    typeImportPath(t),
			Documentation: docs,
			Parser:        typeParser,
			Formatter:     typeFormatter,
			Initializer:   typeInit,
			Span:          sp,
		}
		if len(fieldImpls) == 0 {
			c.typeModels[t] = tm
		}

		// Collect implementations from: pending package/options impls, type-level // gogenconf:impl, and field-level // gogenconf:impl.
		var resolvedSpecs []resolvedImplSpec
		seen := map[string]bool{}
		addSpec := func(s resolvedImplSpec) {
			if seen[s.name] {
				return
			}
			seen[s.name] = true
			resolvedSpecs = append(resolvedSpecs, s)
		}
		for _, s := range c.pendingImpls[key] {
			addSpec(s)
		}
		if td != nil {
			for _, ri := range td.impls {
				s, err := c.validateAndBuildImplSpec(u, t, ri)
				if err != nil {
					return nil, err
				}
				addSpec(s)
			}
		}
		for _, ri := range fieldImpls {
			s, err := c.validateAndBuildImplSpec(u, t, ri)
			if err != nil {
				return nil, err
			}
			addSpec(s)
		}
		for _, spec := range resolvedSpecs {
			targetTMType := spec.concrete
			if ptr, ok := targetTMType.(*types.Pointer); ok {
				if isStructInCurrentPkg(ptr.Elem(), c.pkg) {
					targetTMType = ptr.Elem()
				}
			}
			concreteTM, err := c.buildTypeModel(targetTMType, nil, nil, nil, nil)
			if err != nil {
				return nil, err
			}
			tm.Implementations = append(tm.Implementations, InterfaceImpl{
				Name:   spec.name,
				GoType: c.typeKey(spec.concrete),
				Type:   concreteTM,
				Span:   spec.span,
			})
		}
		return tm, nil

	case *types.Basic:
		if !isSupportedBasicKind(u.Kind()) && effectiveParser == nil {
			return nil, configValidateErr(sp, fmt.Sprintf("unsupported Go scalar type %s requires a registered parser", key))
		}
		tm := &TypeModel{
			Kind:          KindScalar,
			GoType:        key,
			GoName:        typeGoName(t, tn),
			ImportPath:    typeImportPath(t),
			Documentation: docs,
			Parser:        typeParser,
			Formatter:     typeFormatter,
			Initializer:   typeInit,
			Span:          sp,
		}
		c.typeModels[t] = tm
		return tm, nil

	default:
		if effectiveParser == nil {
			return nil, configValidateErr(sp, fmt.Sprintf("type %s requires an explicit registered parser", key))
		}
		tm := &TypeModel{
			Kind:          KindScalar,
			GoType:        key,
			GoName:        typeGoName(t, tn),
			ImportPath:    typeImportPath(t),
			Documentation: docs,
			Parser:        typeParser,
			Formatter:     typeFormatter,
			Initializer:   typeInit,
			Span:          sp,
		}
		c.typeModels[t] = tm
		return tm, nil
	}
}

func (c *goDiscoveryCtx) populateStructFields(tm *TypeModel, st *types.Struct) error {
	var astFields []*ast.Field
	if stAST := c.structASTs[st]; stAST != nil && stAST.Fields != nil {
		// Flatten AST field list entries matching st.NumFields() order.
		for _, af := range stAST.Fields.List {
			if len(af.Names) == 0 {
				astFields = append(astFields, af)
			} else {
				for range af.Names {
					astFields = append(astFields, af)
				}
			}
		}
	}

	for i := 0; i < st.NumFields(); i++ {
		vf := st.Field(i)
		if !vf.Exported() {
			continue
		}
		var af *ast.Field
		if i < len(astFields) {
			af = astFields[i]
		}
		var fd *fieldDirectives
		if af != nil {
			fAST := c.fileForPos(af.Pos())
			var fImp map[string]string
			if fAST != nil {
				fImp = c.fileImports[fAST]
			}
			var err error
			fd, err = parseFieldDirectives(c.fset, af, fImp)
			if err != nil {
				return err
			}
		} else {
			fd = &fieldDirectives{span: spanFromTokenPos(c.fset, vf.Pos())}
		}
		if fd.ignored {
			continue
		}

		// Embedded struct without explicit key: inline its fields directly.
		if vf.Embedded() && fd.key == "" {
			embType := vf.Type()
			if ptr, ok := embType.(*types.Pointer); ok {
				embType = ptr.Elem()
			}
			if _, ok := embType.Underlying().(*types.Struct); ok && !isExternalType(embType, c.pkg) {
				embTM, err := c.buildTypeModel(embType, nil, nil, nil, nil)
				if err != nil {
					return err
				}
				tm.Fields = append(tm.Fields, embTM.Fields...)
				continue
			}
		}

		cfgKey := fd.key
		if cfgKey == "" && !fd.runtimeOnly {
			cfgKey = toSnakeCase(vf.Name())
		}

		var fParser, fKeyParser *ParserSpec
		var fFormatter *FormatterSpec
		var fInit *InitializerSpec
		var err error
		if fd.parser != nil {
			fParser, err = c.resolveFieldParser(*fd.parser, vf.Type())
			if err != nil {
				return err
			}
		}
		if fd.keyParser != nil {
			mType, ok := vf.Type().Underlying().(*types.Map)
			if !ok {
				return configValidateErr(fd.keyParser.span, fmt.Sprintf("gogenconf:key-parser is only valid on map fields, got %s", vf.Type()))
			}
			fKeyParser, err = c.resolveParser(*fd.keyParser, mType.Key())
			if err != nil {
				return err
			}
		}
		if fd.formatter != nil {
			fFormatter, err = c.resolveFormatter(*fd.formatter, vf.Type())
			if err != nil {
				return err
			}
		}
		if fd.initializer != nil {
			fInit, err = c.resolveInitializer(*fd.initializer, vf.Type())
			if err != nil {
				return err
			}
		}

		fieldTM, err := c.buildTypeModel(vf.Type(), nil, fParser, fKeyParser, fd.impls)
		if err != nil {
			if ce, ok := err.(*ConfigError); ok && ce.Source.IsZero() {
				ce.Source = fd.span
			}
			if ce, ok := err.(*ConfigError); ok && ce.Path == "" {
				ce.Path = cfgKey
			}
			return err
		}

		tm.Fields = append(tm.Fields, FieldModel{
			Key:                 cfgKey,
			Aliases:             fd.aliases,
			GoName:              vf.Name(),
			Type:                fieldTM,
			Default:             fd.defaultExpr,
			Examples:            fd.examples,
			Documentation:       fd.docs,
			Required:            fd.required,
			Sensitive:           fd.sensitive,
			RuntimeOnly:         fd.runtimeOnly,
			InputOnly:           fd.inputOnly,
			Deprecated:          fd.deprecated,
			Policy:              fd.policy,
			Environment:         fd.env,
			EnvironmentNonEmpty: fd.envNonEmpty,
			Parser:              fParser,
			KeyParser:           fKeyParser,
			Formatter:           fFormatter,
			Initializer:         fInit,
			Span:                fd.span,
		})
	}
	return nil
}

func (c *goDiscoveryCtx) fileForPos(pos token.Pos) *ast.File {
	tf := c.fset.File(pos)
	if tf == nil {
		return nil
	}
	for f := range c.fileImports {
		if c.fset.File(f.Pos()) == tf {
			return f
		}
	}
	return nil
}

func (c *goDiscoveryCtx) recordTypePackage(t types.Type) {
	switch v := t.(type) {
	case *types.Named:
		if pkg := v.Obj().Pkg(); pkg != nil {
			c.recordImport(pkg)
		}
	case *types.Pointer:
		c.recordTypePackage(v.Elem())
	case *types.Slice:
		c.recordTypePackage(v.Elem())
	case *types.Map:
		c.recordTypePackage(v.Key())
		c.recordTypePackage(v.Elem())
	}
}

func typeGoName(t types.Type, tn *types.TypeName) string {
	if tn != nil {
		return tn.Name()
	}
	if named, ok := t.(*types.Named); ok {
		return named.Obj().Name()
	}
	return ""
}

func typeImportPath(t types.Type) string {
	if ptr, ok := t.(*types.Pointer); ok {
		t = ptr.Elem()
	}
	if named, ok := t.(*types.Named); ok {
		if pkg := named.Obj().Pkg(); pkg != nil {
			return pkg.Path()
		}
	}
	return ""
}

func isExternalType(t types.Type, curPkg *types.Package) bool {
	named, ok := t.(*types.Named)
	if !ok {
		return false
	}
	pkg := named.Obj().Pkg()
	return pkg != nil && pkg != curPkg
}

func isStructInCurrentPkg(t types.Type, curPkg *types.Package) bool {
	if _, ok := t.Underlying().(*types.Struct); !ok {
		return false
	}
	return !isExternalType(t, curPkg)
}

func isByteSliceType(s *types.Slice) bool {
	b, ok := s.Elem().Underlying().(*types.Basic)
	return ok && (b.Kind() == types.Byte || b.Kind() == types.Uint8)
}

func isSupportedBasicKind(k types.BasicKind) bool {
	switch k {
	case types.Bool,
		types.Int, types.Int8, types.Int16, types.Int32, types.Int64,
		types.Uint, types.Uint8, types.Uint16, types.Uint32, types.Uint64,
		types.Float32, types.Float64,
		types.String:
		return true
	default:
		return false
	}
}

func isBuiltinScalarType(t types.Type) bool {
	if named, ok := t.(*types.Named); ok {
		if pkg := named.Obj().Pkg(); pkg != nil && pkg.Path() == "time" && named.Obj().Name() == "Duration" {
			return true
		}
	}
	switch u := t.Underlying().(type) {
	case *types.Basic:
		return isSupportedBasicKind(u.Kind())
	case *types.Slice:
		return isByteSliceType(u)
	}
	return false
}

func spanFromTokenPos(fset *token.FileSet, pos token.Pos) Span {
	if fset == nil || !pos.IsValid() {
		return Span{}
	}
	p := fset.Position(pos)
	return Span{
		Source: p.Filename,
		Line:   p.Line,
		Column: p.Column,
		Offset: p.Offset,
	}
}

func configValidateErr(sp Span, msg string) error {
	return &ConfigError{
		Stage:  StageValidate,
		Source: sp,
		Err:    fmt.Errorf("%s", msg),
	}
}

func sortedMapKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func toSnakeCase(name string) string {
	if name == "" {
		return ""
	}
	runes := []rune(name)
	var b strings.Builder
	for i, r := range runes {
		if unicode.IsUpper(r) && i > 0 {
			prev := runes[i-1]
			nextLower := i+1 < len(runes) && unicode.IsLower(runes[i+1])
			if unicode.IsLower(prev) || unicode.IsDigit(prev) || (unicode.IsUpper(prev) && nextLower) {
				b.WriteByte('_')
			}
		}
		b.WriteRune(unicode.ToLower(r))
	}
	return b.String()
}

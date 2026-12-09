package codegen

import (
	"bytes"
	"encoding/json"
	"fmt"
	"go/importer"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode"

	m "github.com/arran4/gogenconf"
)

// ProjectOptions configures full project generation from Go-first types or an optional schema file.
type ProjectOptions struct {
	// GoDir is a Go package directory or single .go source file for Go-first schema discovery.
	GoDir string

	// RootType names the root Go configuration struct when discovering from Go source.
	RootType string

	// Model is a pre-discovered canonical recursive Model (optional).
	Model *m.Model

	// SchemaFile is the path to an optional declarative schema input or auto-detected Go source.
	SchemaFile string

	// Schema is the parsed optional standalone Schema.
	Schema *m.Schema

	// OutputDir is the target destination directory (defaults to ".").
	OutputDir string

	// Package is the destination Go package name. If empty, it is inferred from OutputDir or identity.
	Package string

	// FilePrefix is prepended to generated source file names (defaults to "config_").
	FilePrefix string

	// ConfigImport selects a separately authored Go domain package instead of re-emitting structs.
	ConfigImport string

	// RuntimeImport selects a separate generated runtime package import path.
	RuntimeImport string

	// SkipModel disables emitting Go configuration struct models.
	SkipModel bool

	// SkipBinder disables emitting Go configuration resolution binders.
	SkipBinder bool

	// EmitRuntime controls whether the application-owned, dependency-free native runtime AST/parser is emitted.
	EmitRuntime bool

	// EmitSample controls whether a sample configuration document is emitted (defaults to false).
	EmitSample bool

	// SampleFile is the file name for the sample configuration document (defaults to "sample.conf").
	SampleFile string

	// CheckOnly verifies that existing files on disk match planned output without modifying files.
	CheckOnly bool

	// Clean removes obsolete generated files matching the neutral gogenconf header.
	Clean bool

	// LibraryImport overrides the configuration library import in generated code.
	LibraryImport string
}

// ProjectPlan captures the deterministic, multi-file output plan resolved before touching disk.
type ProjectPlan struct {
	Package       string            `json:"package"`
	OutputDir     string            `json:"output_dir"`
	Capabilities  []string          `json:"capabilities"`
	Files         FileSet           `json:"files"`
	ObsoleteFiles []string          `json:"obsolete_files,omitempty"`
	Reasons       map[string]string `json:"reasons,omitempty"`
}

// PlanProject validates options and Go-first or standalone schema inputs, resolving an in-memory generation plan.
func PlanProject(opts ProjectOptions) (*ProjectPlan, error) {
	if opts.Model != nil || opts.GoDir != "" || (opts.Schema == nil && isGoInputPath(opts.SchemaFile)) {
		goSrc := opts.GoDir
		if goSrc == "" {
			goSrc = opts.SchemaFile
		}
		return planGoModelProject(opts, goSrc)
	}

	s := opts.Schema
	if s == nil {
		if opts.SchemaFile == "" {
			return nil, fmt.Errorf("Go source, model, or schema file is required")
		}
		var err error
		if opts.SchemaFile == "-" {
			s, err = m.ParseSchemaNamed(os.Stdin, "stdin")
			if err != nil {
				return nil, fmt.Errorf("parse schema from stdin: %w", err)
			}
		} else {
			data, err := os.ReadFile(opts.SchemaFile)
			if err != nil {
				return nil, fmt.Errorf("read schema file %s: %w", opts.SchemaFile, err)
			}
			s, err = m.ParseSchemaNamed(bytes.NewReader(data), opts.SchemaFile)
			if err != nil {
				return nil, fmt.Errorf("parse schema %s: %w", opts.SchemaFile, err)
			}
		}
	}

	if err := Validate(*s); err != nil {
		return nil, fmt.Errorf("validate schema: %w", err)
	}

	outDir, pkg, prefix, err := resolveProjectTarget(opts, s.Identity)
	if err != nil {
		return nil, err
	}

	plan := &ProjectPlan{
		Package:   pkg,
		OutputDir: outDir,
		Reasons:   make(map[string]string),
	}

	emitModel := !opts.SkipModel
	emitBinder := !opts.SkipBinder

	if emitModel || emitBinder {
		plan.Capabilities = append(plan.Capabilities, "model_and_binder")
		genOpts := Options{
			Package:       pkg,
			LibraryImport: opts.LibraryImport,
		}
		content, err := generate(*s, genOpts, emitModel, emitBinder)
		if err != nil {
			return nil, fmt.Errorf("generate model/binder: %w", err)
		}
		fileName := prefix + "generated.go"
		plan.Files = append(plan.Files, GeneratedFile{
			Name:    fileName,
			Content: content,
		})
		plan.Reasons[fileName] = "strongly typed Go model structs and resolution bindings"
	}

	emitRuntime := opts.EmitRuntime
	if !opts.EmitRuntime && opts.LibraryImport == "" {
		emitRuntime = true
	}

	if emitRuntime {
		plan.Capabilities = append(plan.Capabilities, "dependency_free_runtime")
		runtimeFiles, err := GenerateRuntime(RuntimeOptions{
			Package:    pkg,
			FilePrefix: prefix,
		})
		if err != nil {
			return nil, fmt.Errorf("generate runtime: %w", err)
		}
		for _, rf := range runtimeFiles {
			plan.Files = append(plan.Files, rf)
			plan.Reasons[rf.Name] = "dependency-free native configuration AST parser and formatter"
		}
	}

	if opts.EmitSample {
		plan.Capabilities = append(plan.Capabilities, "sample_document")
		sampleFile := opts.SampleFile
		if sampleFile == "" {
			sampleFile = "sample.conf"
		}
		sampleDoc := s.Sample()
		plan.Files = append(plan.Files, GeneratedFile{
			Name:    sampleFile,
			Content: []byte(m.Format(sampleDoc)),
		})
		plan.Reasons[sampleFile] = "illustrative sample configuration document generated from schema metadata"
	}

	plan.ObsoleteFiles = collectObsoleteGenerated(outDir, opts.SampleFile, plan.Files)
	return plan, nil
}

func planGoModelProject(opts ProjectOptions, goSrc string) (*ProjectPlan, error) {
	model := opts.Model
	if model == nil {
		var err error
		model, err = discoverProjectGoModel(goSrc, opts.RootType)
		if err != nil {
			return nil, err
		}
	}
	if err := model.Validate(); err != nil {
		return nil, fmt.Errorf("validate model: %w", err)
	}

	outDir, pkg, prefix, err := resolveProjectTarget(opts, model.Identity)
	if err != nil {
		return nil, err
	}

	plan := &ProjectPlan{
		Package:   pkg,
		OutputDir: outDir,
		Reasons:   make(map[string]string),
	}

	emitRuntime := opts.EmitRuntime || (opts.RuntimeImport == "" && opts.LibraryImport == "")
	if !opts.SkipBinder || !opts.SkipModel {
		plan.Capabilities = append(plan.Capabilities, "go_first_model_and_binder")
		genOpts := Options{
			Package:            pkg,
			ConfigImport:       opts.ConfigImport,
			RuntimeImport:      opts.RuntimeImport,
			LibraryImport:      opts.LibraryImport,
			SamePackageRuntime: emitRuntime && opts.RuntimeImport == "" && opts.LibraryImport == "",
			SkipModel:          opts.SkipModel,
		}
		content, err := GenerateFromModel(model, genOpts)
		if err != nil {
			return nil, fmt.Errorf("generate Go-first model/binder: %w", err)
		}
		fileName := prefix + "generated.go"
		plan.Files = append(plan.Files, GeneratedFile{
			Name:    fileName,
			Content: content,
		})
		plan.Reasons[fileName] = "Go-first reflection-free model types and static configuration binder"
	}

	if emitRuntime {
		plan.Capabilities = append(plan.Capabilities, "dependency_free_runtime")
		runtimeFiles, err := GenerateRuntime(RuntimeOptions{
			Package:      pkg,
			FilePrefix:   prefix,
			Capabilities: FullRuntimeCapabilities(),
		})
		if err != nil {
			return nil, fmt.Errorf("generate runtime: %w", err)
		}
		for _, rf := range runtimeFiles {
			plan.Files = append(plan.Files, rf)
			plan.Reasons[rf.Name] = "dependency-free native configuration runtime, composition, and policy checks"
		}
	}

	if opts.EmitSample {
		plan.Capabilities = append(plan.Capabilities, "sample_document")
		sampleFile := opts.SampleFile
		if sampleFile == "" {
			sampleFile = "sample.conf"
		}
		plan.Files = append(plan.Files, GeneratedFile{
			Name:    sampleFile,
			Content: []byte(renderModelSample(model)),
		})
		plan.Reasons[sampleFile] = "canonical field-first native sample document generated from Go model"
	}

	plan.ObsoleteFiles = collectObsoleteGenerated(outDir, opts.SampleFile, plan.Files)
	return plan, nil
}

func discoverProjectGoModel(goSrc, rootType string) (*m.Model, error) {
	if goSrc == "" {
		return nil, fmt.Errorf("Go source file or directory is required")
	}
	discOpts := m.GoDiscoveryOptions{
		RootType: rootType,
		Importer: importer.Default(),
	}
	info, err := os.Stat(goSrc)
	if err != nil {
		return nil, fmt.Errorf("stat Go source %s: %w", goSrc, err)
	}
	if !info.IsDir() {
		if !strings.HasSuffix(goSrc, ".go") {
			return nil, fmt.Errorf("expected .go source file or Go directory, got %s", goSrc)
		}
		data, err := os.ReadFile(goSrc)
		if err != nil {
			return nil, fmt.Errorf("read Go source %s: %w", goSrc, err)
		}
		discOpts.Files = map[string]string{filepath.Base(goSrc): string(data)}
	} else {
		discOpts.Dir = goSrc
	}
	model, err := m.DiscoverGoModel(discOpts)
	if err != nil {
		return nil, fmt.Errorf("discover Go schema from %s: %w", goSrc, err)
	}
	return model, nil
}

func isGoInputPath(p string) bool {
	if p == "" || p == "-" {
		return false
	}
	if strings.HasSuffix(p, ".go") {
		return true
	}
	info, err := os.Stat(p)
	if err != nil || !info.IsDir() {
		return false
	}
	entries, err := os.ReadDir(p)
	if err != nil {
		return false
	}
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".go") {
			return true
		}
	}
	return false
}

func resolveProjectTarget(opts ProjectOptions, identity string) (outDir, pkg, prefix string, err error) {
	outDir = opts.OutputDir
	if outDir == "" {
		outDir = "."
	}
	pkg = opts.Package
	if pkg == "" {
		if outDir != "." && outDir != "" {
			pkg = cleanPackageName(filepath.Base(outDir))
		}
		if pkg == "" && identity != "" {
			pkg = cleanPackageName(strings.TrimSuffix(identity, "-schema"))
		}
		if pkg == "" {
			pkg = "config"
		}
	}
	if !token.IsIdentifier(pkg) || pkg == "_" {
		return "", "", "", fmt.Errorf("invalid package name %q", pkg)
	}
	prefix = opts.FilePrefix
	if prefix == "" {
		prefix = "config_"
	}
	return outDir, pkg, prefix, nil
}

func collectObsoleteGenerated(outDir, sampleFile string, planned FileSet) []string {
	entries, err := os.ReadDir(outDir)
	if err != nil {
		return nil
	}
	plannedNames := make(map[string]bool, len(planned))
	for _, f := range planned {
		plannedNames[f.Name] = true
	}
	var obsolete []string
	for _, e := range entries {
		if e.IsDir() || plannedNames[e.Name()] {
			continue
		}
		name := e.Name()
		isGeneratedName := strings.HasSuffix(name, "_generated.go") || (sampleFile != "" && name == sampleFile)
		if !isGeneratedName {
			continue
		}
		if isGeneratedByGogenconf(filepath.Join(outDir, name)) {
			obsolete = append(obsolete, name)
		}
	}
	sort.Strings(obsolete)
	return obsolete
}

func renderModelSample(model *m.Model) string {
	if model == nil || model.Root == nil {
		return ""
	}
	var b strings.Builder
	ident := model.Identity
	if ident == "" {
		ident = "app"
	}
	ver := model.Version
	if ver <= 0 {
		ver = 1
	}
	fmt.Fprintf(&b, "config for %s version %d\n\n", ident, ver)
	writeSampleStruct(&b, model.Root, 0, map[*m.TypeModel]bool{})
	return b.String()
}

func writeSampleStruct(b *strings.Builder, tm *m.TypeModel, indent int, seen map[*m.TypeModel]bool) {
	if tm == nil || seen[tm] {
		return
	}
	seen[tm] = true
	defer delete(seen, tm)
	pad := strings.Repeat("    ", indent)
	for _, f := range tm.Fields {
		if f.InputOnly || f.RuntimeOnly {
			continue
		}
		for _, doc := range f.Documentation {
			fmt.Fprintf(b, "%s## %s\n", pad, doc)
		}
		ft := unwrapPtr(f.Type)
		if ft == nil {
			continue
		}
		switch ft.Kind {
		case m.KindStruct:
			fmt.Fprintf(b, "%s%s {\n", pad, f.Key)
			writeSampleStruct(b, ft, indent+1, seen)
			fmt.Fprintf(b, "%s}\n", pad)
		case m.KindMap:
			fmt.Fprintf(b, "%s# %s { <key> { ... } }\n", pad, f.Key)
		case m.KindSlice:
			fmt.Fprintf(b, "%s%s {\n", pad, f.Key)
			if elem := unwrapPtr(ft.ElemType); elem != nil && elem.Kind == m.KindStruct {
				fmt.Fprintf(b, "%s    {\n", pad)
				writeSampleStruct(b, elem, indent+2, seen)
				fmt.Fprintf(b, "%s    }\n", pad)
			} else if len(f.Examples) > 0 && !f.Sensitive {
				fmt.Fprintf(b, "%s    %s\n", pad, m.FormatExpr(f.Examples[0]))
			}
			fmt.Fprintf(b, "%s}\n", pad)
		case m.KindInterface:
			if len(ft.Implementations) > 0 {
				impl := ft.Implementations[0]
				fmt.Fprintf(b, "%s# %s:%s {\n", pad, impl.Name, f.Key)
				writeSampleStruct(b, impl.Type, indent+1, seen)
				fmt.Fprintf(b, "%s# }\n", pad)
			}
		default:
			if f.Sensitive {
				fmt.Fprintf(b, "%s# %s [REDACTED] # sensitive\n", pad, f.Key)
			} else if f.Default != nil {
				fmt.Fprintf(b, "%s%s %s\n", pad, f.Key, m.FormatExpr(f.Default))
			} else if len(f.Examples) > 0 && f.Examples[0] != nil {
				fmt.Fprintf(b, "%s# %s %s\n", pad, f.Key, m.FormatExpr(f.Examples[0]))
			} else {
				fmt.Fprintf(b, "%s# %s ...\n", pad, f.Key)
			}
		}
	}
}

// Execute applies the plan according to the options: verifying in CheckOnly mode,
// or atomically writing files and removing obsolete ones.
func (p *ProjectPlan) Execute(opts ProjectOptions) error {
	outDir := p.OutputDir
	if outDir == "" {
		outDir = "."
	}

	if opts.CheckOnly {
		for _, f := range p.Files {
			targetPath := filepath.Join(outDir, f.Name)
			diskContent, err := os.ReadFile(targetPath)
			if err != nil {
				return fmt.Errorf("missing generated file %q: %w", f.Name, err)
			}
			if !bytes.Equal(diskContent, f.Content) {
				return fmt.Errorf("generated file %q is stale / out of date", f.Name)
			}
		}
		if opts.Clean && len(p.ObsoleteFiles) > 0 {
			return fmt.Errorf("obsolete generated file(s) present on disk: %s", strings.Join(p.ObsoleteFiles, ", "))
		}
		return nil
	}

	obsolete := []string(nil)
	if opts.Clean {
		obsolete = p.ObsoleteFiles
	}
	return p.Files.writeTransaction(outDir, obsolete)
}

// Summary returns a human-readable summary of the generation plan.
func (p *ProjectPlan) Summary() string {
	var b strings.Builder
	fmt.Fprintf(&b, "Generation Plan:\n")
	fmt.Fprintf(&b, "  Target Package:   %s\n", p.Package)
	fmt.Fprintf(&b, "  Output Directory: %s\n", p.OutputDir)
	fmt.Fprintf(&b, "  Capabilities:     %s\n\n", strings.Join(p.Capabilities, ", "))
	fmt.Fprintf(&b, "Planned Files (%d):\n", len(p.Files))
	for _, f := range p.Files {
		reason := p.Reasons[f.Name]
		if reason != "" {
			fmt.Fprintf(&b, "  + %s (%d bytes) - %s\n", f.Name, len(f.Content), reason)
		} else {
			fmt.Fprintf(&b, "  + %s (%d bytes)\n", f.Name, len(f.Content))
		}
	}
	if len(p.ObsoleteFiles) > 0 {
		fmt.Fprintf(&b, "\nObsolete Files to Remove (%d):\n", len(p.ObsoleteFiles))
		for _, obs := range p.ObsoleteFiles {
			fmt.Fprintf(&b, "  - %s\n", obs)
		}
	}
	return b.String()
}

// JSON returns a JSON serialization of the generation plan.
func (p *ProjectPlan) JSON() ([]byte, error) {
	type fileInfo struct {
		Name   string `json:"name"`
		Size   int    `json:"size"`
		Reason string `json:"reason,omitempty"`
	}
	var fileList []fileInfo
	for _, f := range p.Files {
		fileList = append(fileList, fileInfo{
			Name:   f.Name,
			Size:   len(f.Content),
			Reason: p.Reasons[f.Name],
		})
	}
	payload := struct {
		Package       string     `json:"package"`
		OutputDir     string     `json:"output_dir"`
		Capabilities  []string   `json:"capabilities"`
		Files         []fileInfo `json:"files"`
		ObsoleteFiles []string   `json:"obsolete_files,omitempty"`
	}{
		Package:       p.Package,
		OutputDir:     p.OutputDir,
		Capabilities:  p.Capabilities,
		Files:         fileList,
		ObsoleteFiles: p.ObsoleteFiles,
	}
	return json.MarshalIndent(payload, "", "  ")
}

func isGeneratedByGogenconf(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()

	buf := make([]byte, 512)
	n, err := f.Read(buf)
	if err != nil || n == 0 {
		return false
	}
	return bytes.Contains(buf[:n], []byte("// Code generated by gogenconf. DO NOT EDIT.")) ||
		bytes.Contains(buf[:n], []byte("# Code generated by gogenconf. DO NOT EDIT.")) ||
		bytes.Contains(buf[:n], []byte("documentation is schema-managed."))
}

func cleanPackageName(s string) string {
	var b strings.Builder
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' {
			b.WriteRune(unicode.ToLower(r))
		}
	}
	res := b.String()
	if res == "" || !token.IsIdentifier(res) || res == "_" {
		return ""
	}
	return res
}

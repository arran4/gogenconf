package cli

import (
	"fmt"
	"os"

	"github.com/arran4/gogenconf/codegen"
)

// Generate is a subcommand `gogenconf generate` -- Generate Go models and bindings from Go source or an optional schema
//
// Discovers canonical Go configuration types from Go packages/files (or reads
// an optional declarative schema document) and emits strongly typed Go models,
// static binders, and dependency-free native runtime code.
//
// Examples:
//
//	gogenconf generate --go ./config --out ./configgen
//	gogenconf generate --go ./config --root-type Config --out ./configgen --runtime
//	gogenconf generate --schema schema.conf --out ./config
//	gogenconf generate schema.conf
//	gogenconf generate --check --go ./config --out ./configgen
//	gogenconf generate --clean --go ./config --out ./configgen
//
// Flags:
//
//	goSource: --go (default: "") Go package directory or .go file for Go-first discovery
//	rootType: --root-type (default: "") Root Go configuration struct name
//	schema: --schema (default: "") Path to optional declarative schema document
//	file: @1 (default: "") Positional Go source or schema document path
//	out: --out (default: ".") Output directory for generated artifacts
//	pkg: --pkg (default: "") Target Go package name
//	check: --check (default: false) Check generated output without modifying files
//	clean: --clean (default: false) Remove obsolete generated files
//	runtime: --runtime (default: false) Emit standalone dependency-free runtime AST and parser
//	sample: --sample (default: false) Emit sample configuration document
func Generate(goSource, rootType, schema, file, out, pkg string, check, clean, runtime, sample bool) error {
	schemaPath := schema
	if schemaPath == "" && goSource == "" {
		schemaPath = file
	}
	if schemaPath == "" && goSource == "" {
		schemaPath = "schema.conf"
	}

	opts := codegen.ProjectOptions{
		GoDir:       goSource,
		RootType:    rootType,
		SchemaFile:  schemaPath,
		OutputDir:   out,
		Package:     pkg,
		CheckOnly:   check,
		Clean:       clean,
		EmitRuntime: runtime,
		EmitSample:  sample,
	}

	plan, err := codegen.PlanProject(opts)
	if err != nil {
		return err
	}

	return plan.Execute(opts)
}

// Plan is a subcommand `gogenconf plan` -- Inspect the generation plan without writing files
//
// Discovers canonical Go configuration types (or reads an optional declarative
// schema document) and displays the resolved generation plan, including planned
// files, capabilities, and package layout.
//
// Examples:
//
//	gogenconf plan --go ./config
//	gogenconf plan --go ./config --json
//	gogenconf plan --schema schema.conf
//	gogenconf plan schema.conf --json
//
// Flags:
//
//	goSource: --go (default: "") Go package directory or .go file for Go-first discovery
//	rootType: --root-type (default: "") Root Go configuration struct name
//	schema: --schema (default: "") Path to optional declarative schema document
//	file: @1 (default: "") Positional Go source or schema document path
//	out: --out (default: ".") Target output directory
//	pkg: --pkg (default: "") Target Go package name
//	jsonOut: --json (default: false) Output machine-readable JSON plan
//	runtime: --runtime (default: false) Include standalone dependency-free runtime in plan
//	sample: --sample (default: false) Include sample document in plan
func Plan(goSource, rootType, schema, file, out, pkg string, jsonOut, runtime, sample bool) error {
	schemaPath := schema
	if schemaPath == "" && goSource == "" {
		schemaPath = file
	}
	if schemaPath == "" && goSource == "" {
		schemaPath = "schema.conf"
	}

	opts := codegen.ProjectOptions{
		GoDir:       goSource,
		RootType:    rootType,
		SchemaFile:  schemaPath,
		OutputDir:   out,
		Package:     pkg,
		EmitRuntime: runtime,
		EmitSample:  sample,
	}

	plan, err := codegen.PlanProject(opts)
	if err != nil {
		return err
	}

	if jsonOut {
		data, err := plan.JSON()
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(os.Stdout, string(data))
		return err
	}

	_, err = fmt.Fprint(os.Stdout, plan.Summary())
	return err
}

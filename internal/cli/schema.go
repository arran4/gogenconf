package cli

import (
	"fmt"
	"os"

	"github.com/arran4/gogenconf/codegen"
)

// List is a subcommand `gogenconf list` -- Inspect schema sections, fields, and Go types
//
// Reads Go configuration source (--go) or an optional declarative schema document
// and displays types, fields, Go mappings, aliases, interfaces, defaults, and policies.
//
// Examples:
//
//	gogenconf list --go ./config
//	gogenconf list --schema schema.conf
//	gogenconf list schema.conf --json
//
// Flags:
//
//	goSource: --go (default: "") Go package directory or .go file for Go-first discovery
//	rootType: --root-type (default: "") Root Go configuration struct name
//	schema: --schema (default: "") Path to optional declarative schema document
//	file: @1 (default: "") Positional Go source or schema document path
//	jsonOut: --json (default: false) Output machine-readable JSON format
func List(goSource, rootType, schema, file string, jsonOut bool) error {
	return SchemaList(goSource, rootType, schema, file, jsonOut)
}

// SchemaList is a subcommand `gogenconf schema list` -- Inspect schema sections, fields, and Go types
//
// Reads Go configuration source (--go) or an optional declarative schema document
// and displays types, fields, Go mappings, aliases, interfaces, defaults, and policies.
//
// Examples:
//
//	gogenconf schema list --go ./config
//	gogenconf schema list --schema schema.conf
//	gogenconf schema list schema.conf --json
//
// Flags:
//
//	goSource: --go (default: "") Go package directory or .go file for Go-first discovery
//	rootType: --root-type (default: "") Root Go configuration struct name
//	schema: --schema (default: "") Path to optional declarative schema document
//	file: @1 (default: "") Positional Go source or schema document path
//	jsonOut: --json (default: false) Output machine-readable JSON format
func SchemaList(goSource, rootType, schema, file string, jsonOut bool) error {
	schemaPath := schema
	if schemaPath == "" && goSource == "" {
		schemaPath = file
	}
	if schemaPath == "" && goSource == "" {
		schemaPath = "schema.conf"
	}

	if goSource != "" || isGoSchemaPath(schemaPath) {
		info, err := codegen.InspectModelSource(goSource, rootType, schemaPath)
		if err != nil {
			return err
		}
		if jsonOut {
			data, err := info.JSON()
			if err != nil {
				return err
			}
			_, err = fmt.Fprintln(os.Stdout, string(data))
			return err
		}
		_, err = fmt.Fprint(os.Stdout, info.FormatText())
		return err
	}

	info, err := codegen.InspectSchemaFile(schemaPath)
	if err != nil {
		return err
	}

	if jsonOut {
		data, err := info.JSON()
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(os.Stdout, string(data))
		return err
	}

	_, err = fmt.Fprint(os.Stdout, info.FormatText())
	return err
}

// SchemaValidate is a subcommand `gogenconf schema validate` -- Validate schema and generator constraints
//
// Validates Go configuration types (--go) or an optional declarative schema document
// against generator constraints without emitting code. Success is silent (exits 0).
//
// Examples:
//
//	gogenconf schema validate --go ./config
//	gogenconf schema validate --schema schema.conf
//	gogenconf schema validate schema.conf
//
// Flags:
//
//	goSource: --go (default: "") Go package directory or .go file for Go-first discovery
//	rootType: --root-type (default: "") Root Go configuration struct name
//	schema: --schema (default: "") Path to optional declarative schema document
//	file: @1 (default: "") Positional Go source or schema document path
func SchemaValidate(goSource, rootType, schema, file string) error {
	schemaPath := schema
	if schemaPath == "" && goSource == "" {
		schemaPath = file
	}
	if schemaPath == "" && goSource == "" {
		schemaPath = "schema.conf"
	}

	if goSource != "" || isGoSchemaPath(schemaPath) {
		_, err := codegen.LoadAndValidateModel(goSource, rootType, schemaPath)
		return err
	}

	_, err := codegen.LoadAndValidateSchema(schemaPath)
	return err
}

// SchemaPlan is a subcommand `gogenconf schema plan` -- Inspect the generation plan without writing files
//
// Reads Go configuration source (--go) or an optional declarative schema document
// and displays the resolved multi-file generation plan. Alias for `gogenconf plan`.
//
// Examples:
//
//	gogenconf schema plan --go ./config
//	gogenconf schema plan --schema schema.conf
//	gogenconf schema plan schema.conf --json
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
func SchemaPlan(goSource, rootType, schema, file, out, pkg string, jsonOut, runtime, sample bool) error {
	return Plan(goSource, rootType, schema, file, out, pkg, jsonOut, runtime, sample)
}

func isGoSchemaPath(p string) bool {
	if p == "" || p == "-" {
		return false
	}
	if len(p) > 3 && p[len(p)-3:] == ".go" {
		return true
	}
	info, err := os.Stat(p)
	return err == nil && info.IsDir()
}

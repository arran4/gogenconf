# gogenconf

A versioned declarative configuration format and schema system with generated
strongly typed Go bindings. It is a configuration language and evolution model,
not merely a file parser or struct generator.

Newly extracted; API stability is not yet promised. Go 1.25 or later is required.
Production library and generated-runtime packages use only the standard library;
the repository test fixture harness uses `golang.org/x/tools/txtar`.

## Contents

- [Purpose and boundaries](#purpose-and-boundaries)
- [Quick start](#quick-start)
- [Configuration stays declarative](#configuration-stays-declarative)
- [Native language reference](#native-language-reference)
- [Application schema and generated Go](#application-schema-and-generated-go)
- [Defaults, examples, comments, and evolution](#defaults-examples-comments-and-evolution)
- [Migration walkthrough](#migration-walkthrough)
- [Sensitive inspection and providers](#sensitive-inspection-and-providers)
- [Template layout, export, and customization](#template-layout-export-and-customization)
- [CLI reference](#cli-reference)
- [Installation and man pages](#installation-and-man-pages)
- [Runnable examples](#runnable-examples)
- [Packages and development](#packages-and-development)
- [Release and recovery](#release-and-recovery)
- [Provenance and stability](#provenance-and-stability)
- [Contributing and engineering guidance](#contributing-and-engineering-guidance)
- [License](#license)

## Purpose and boundaries

A configuration **language** describes syntax. Its **document AST** preserves
what the operator wrote. An application **schema** describes fields, types,
defaults and documentation. **Resolution** interprets a declaration using typed
services. **Code generation** emits a static binder and the ordinary Go types
the application's runtime consumes. These are separate layers.

This avoids naive string maps and eager parsing that lose `from_env(...)` or
`from_file(...)` provenance. Applications need a semantic `Credential []byte`,
not proliferating CredentialFile/CredentialEnv fields. Schema-owned defaults,
documentation and samples reduce drift. Explicit migrations prevent accidental
renames; document-first editing preserves customization. Inspection need not
fetch secrets, and normal field binding requires no runtime reflection.

## Quick start

There is not yet a tagged release. Clone current `main` or an explicit commit.
From the checkout:

```sh
go generate ./examples/generated/basic
go run ./examples/generated/basic
# typed endpoint: https://example.test; credential bytes: 10
go run ./cmd/gogenconf --help
printf 'config_version 1\nsection service\n endpoint https://example.test\nend\n' |
  go run ./cmd/gogenconf format
```

The [complete generated application](examples/generated/basic) includes a Go schema, local
generator, concrete model, separate binder, and loading code. It creates a
disposable credential file, places its path in `CREDENTIAL_FILE`, and loads the
neutral configuration below. Provision real sources separately; never print
credential contents.

## Configuration stays declarative

```text
config_version 1

section service
    ## Service endpoint.
    endpoint https://example.test

    # Operator-selected credential location.
    credential from_file(from_env(CREDENTIAL_FILE))
end
```

Parsing produces an unresolved `Document` containing sections, ordered entries,
comments, blank lines, and `Expr` values (`Literal` or recursive `Call`). Unknown
sections and fields survive. Formatting is deterministic and performs no source
I/O. Values can be bare literals, Go-style quoted/escaped strings, or nested calls
with multiple arguments, such as `from_json_file(from_env(CONFIG_FILE), .auth.token)`.

```go
doc, err := gogenconf.Parse(strings.NewReader(input))
if err != nil { return err }
registry, err := gogenconf.NewStandardRegistry()
if err != nil { return err }
credential, err := gogenconf.Resolve[[]byte](
    ctx, registry, doc.Value("service", "credential"),
)
if err != nil { return err }
// Use credential; formatting doc still shows the original declaration.
```

Resolution is explicit and selected by **declarer name + requested Go type**.
`Resolve[string](ctx, registry, expr)` and `Resolve[[]byte](ctx, registry, expr)`
can consume the same `from_file(...)` expression. Both preserve exact content,
including NUL, whitespace, and newlines; there is no implicit trimming.

The standard registry supplies literals, `from_env`, `from_file`,
`from_json_file` (small dotted-object traversal), and the legacy `from_env_file`
alias. Missing environment variables differ from present-empty values. Registries
are caller-owned; applications register additional typed services without changing
the parser. No shell evaluation, scripting, network service, or mutable global
registry is required. See the [executable language examples](example_test.go).

## Native language reference

| Construct | Meaning |
| --- | --- |
| `config_version 1` | One nonnegative integer at document root; omitted means legacy v0. Applications reject unsupported versions. |
| `section service` … `end` | Named section. Nesting and duplicate section names are rejected. |
| `section remote west` | Named instance; a schema may mark `remote` as repeated. |
| `endpoint https://example.test` | Entry key plus literal. Duplicate keys within a section fail. |
| `label "two words"` | Go-style quoted string with escapes such as `\n`, `\"`, `\\`, `\x00`. |
| `from_file(from_env(FILE))` | Recursive call; whitespace around arguments/delimiters is allowed. |
| `from_json_file(config.json, .auth.token)` | Multiple arguments; dotted object lookup, not a query language. |
| `# user note` / `## schema docs` | Persisted ownership distinction for versioned v1+ files. |

Comments occupy whole lines; inline `#` is not a comment delimiter. Indentation
does not affect meaning. Useful blank lines and ordering are retained. Unknown
fields/sections are ordinary nodes, not silently discarded. A legacy key with no
value is not an override; use `""` for an explicit empty string. Quote punctuation
inside call arguments. A top-level bare comma remains literal for compatibility.
Canonical formatting may change unnecessary quoting but preserves expressions.

| Source | Arguments and results |
| --- | --- |
| literal | Implicit constant; string or exact []byte. |
| `from_env(NAME)` | Name resolves as string; missing is an error, present empty is valid. String/[]byte results. |
| `from_file(path)` | Path resolves as string. Exact string/[]byte, no trimming. |
| `from_env_file(NAME)` | Compatibility alias; prefer nested file-from-env for new declarations. |
| `from_json_file(path, .object.key)` | File path/selector resolve as strings; selected JSON values resolve as string/[]byte. |

Register application declarers with `registry.Register(name, resultTypeExample,
resolver)`. Duplicate name/type registrations fail; the same name can support
different types. Unknown names and unsupported requested types fail explicitly.
Outer resolvers choose argument types; the parser needs no changes.

## Application schema and generated Go

Applications define content in Go; the native language does not know their fields:

```go
schema := gogenconf.Schema{
    Version: 1,
    Sections: []gogenconf.SectionDefinition{{
        Name: "service", GoName: "Service", GoType: "ServiceConfig",
        Fields: []gogenconf.Field{
            {Key: "endpoint", GoName: "Endpoint", GoType: "string",
                Default: gogenconf.Literal{Value: "https://example.test"},
                Documentation: []string{"Service endpoint."}},
            {Key: "credential", GoName: "Credential", GoType: "[]byte",
                Sensitive: true, Required: true,
                Examples: []gogenconf.Expr{gogenconf.Call{
                    Name: "from_env", Args: []gogenconf.Expr{
                        gogenconf.Literal{Value: "CREDENTIAL"},
                    },
                }}},
        },
    }},
}
```

An application-local `go:generate` driver writes the outputs of:

```go
model, err := codegen.GenerateModel(schema, codegen.Options{Package: "appconfig"})
// Check err and write model to the application's model package.
binder, err := codegen.GenerateBinder(schema, codegen.Options{
    Package: "configbinding", ConfigImport: "example.org/myapp/appconfig",
})
// Check err and write binder to the application's binding package.
```

`ConfigImport` names the application model package. The optional `LibraryImport`
defaults to `github.com/arran4/gogenconf`. Generated files carry the canonical
`Code generated by gogenconf. DO NOT EDIT.` header. The CLI is language tooling;
generation uses an application-local driver, not runtime schema/plugin loading.

For example, put `//go:generate go run ./internal/generate` in your application
package. That driver imports your Go schema and `gogenconf/codegen`, checks errors,
and writes model/binder files. The [runnable driver](examples/generated/basic/internal/generate/main.go)
demonstrates this without installing a generator binary. Arbitrary Go schema
values cannot safely be dynamically discovered by a generic CLI.

The generated model is concrete application-owned Go, not aliases or AST fields:

```go
type Config struct { Service ServiceConfig }
type ServiceConfig struct {
    Endpoint   string
    Credential []byte
}
```

The generated binder's `Resolve(ctx, doc, registry, lookup)` returns that Config
using explicit typed calls, with no reflection-based struct population. The
optional `lookup` supplies legacy environment fallbacks described by the schema.
Authored values take precedence over environment fallbacks, then schema defaults;
transient defaults inserted by enrichment retain that distinction until persisted.
Supported static mappings include scalar Go numerics (with width checks),
`bool`, `string`, `[]byte`, `time.Duration`, optional pointers, ordered lists,
and typed maps. Invalid/ambiguous mappings fail generation or compilation.

Schema fields may also select an application-owned parser with descriptive
metadata such as `parser "custom_rule_ast"`. Generation maps that name
deterministically to a typed option (for example,
`WithCustomRuleAst(CustomRuleAstFunc)`), or Go-first schema discovery binds
explicitly registered custom parsers/formatters/initialisers with field-level
overrides taking precedence over type-level registrations. Custom parsers receive
bounded expression text (65536-byte limit) and source spans without plugin
loading or runtime reflection. Application parsers are responsible for their own
explicit inverse formatting contract.

The generated binder's `Resolve(ctx, doc, registry, lookup)` remains compatible
for schemas without parser-backed fields. Parser-backed values are supplied
through `Load` options or explicit Go-first parser registrations so ordinary
callers do not manipulate the unresolved AST.

```text
config file → Document / Expr → Schema + migrations + enrichment
                                      ↓
                               generated binder
                                      ↓
                          application-owned Go Config
```

This flow is one-way. Edit and persist the original Document; resolved values have
lost provenance and cannot be converted back through a Config-to-Document API.

### Generation architecture and dependency-free runtime

gogenconf is transitioning to a build-time-only generator where generated application code has **zero runtime dependencies** on gogenconf (issue #4).

#### Current generation boundary

- `codegen.GenerateModel`: Emits application-owned concrete Go structs (`Config`, etc.).
- `codegen.GenerateBinder`: Emits typed resolution and binder helpers. In this initial phase, this legacy binder still relies on library-assisted runtime functions (`gogenconf.BindingValue`, `gogenconf.ResolveField`, etc.) and requires `github.com/arran4/gogenconf` at runtime until #6 is complete.

#### New capability: application-owned native runtime (#5)

Applications can now generate a native configuration runtime directly into application-owned code using `codegen.GenerateRuntime` or `codegen.PlanRuntime`:

```go
files, err := codegen.GenerateRuntime(codegen.RuntimeOptions{
    Package: "myconfig",
})
if err != nil {
    return err
}
if err := files.WriteToDir("internal/myconfig"); err != nil {
    return err
}
```

This emits:
- `config_document_generated.go`: Document, Section, Entry, Comment, Blank, Version, and document mutation methods.
- `config_expr_generated.go`: Expr, Literal, Call, and CloneExpr.
- `config_parse_generated.go`: native document parser and expression parser with v0/v1 comment ownership and version checking.
- `config_format_generated.go`: deterministic document and expression formatter.

The generated code depends solely on the Go standard library (`bufio`, `fmt`, `io`, `strconv`, `strings`, `unicode`). It contains no imports of, aliases to, or runtime forwarding back to `github.com/arran4/gogenconf`.

#### Schema-specialized application configuration API (#9)

Applications can generate a complete, coherent configuration package using `codegen.GenerateAppAPI`:

```go
apiCode, err := codegen.GenerateAppAPI(schema.Definition(), codegen.Options{
    Package:       "appconfig",
    RuntimeImport: "myproject/internal/myconfig",
})
```

This delivers a full application lifecycle API with zero runtime dependency on `gogenconf`:
- **Ordered & Single-Source Typed Loading**: `appconfig.Load(ctx, opts...)`, `appconfig.LoadDetailed(ctx, opts...)`, `appconfig.LoadDocument(ctx, doc, opts...)`, `appconfig.LoadFile(ctx, path, opts...)`, `appconfig.LoadReader(ctx, r, opts...)`, and `appconfig.LoadBytes(ctx, b, opts...)`.
- **Source & Option Constructors**: `DefaultSource()` / `WithDefaults()`, `File(path)`, `OptionalFile(path)`, `TrustedFile(path)`, `String(src)`, `Bytes(name, data)`, `DocumentSource(name, doc)`, `WithPolicy(p)`, `WithWarnings(&diags)`, `WithRegistry(r)`, `WithLookupEnv(fn)`, `WithMigrations(m)`, `WithStrict(bool)`, and `WithSkipEnrich(bool)`.
- **Lower-Level Stages**: `appconfig.Parse(r)`, `appconfig.ParseNamed(r, name)`, `appconfig.Compose(layers, opts)`, `appconfig.ComposeDetailed(layers, opts)`, and `appconfig.Resolve(ctx, doc, r, lookup)`.
- **Strict vs Forward-Compatible Validation**: `appconfig.Validate(doc, strict)` enforces version and required fields; with `strict: true`, unknown sections or fields are rejected before binding, while non-strict mode preserves unknown content for forward compatibility.
- **Persistence**: `appconfig.Save(w, doc)` and `appconfig.SaveFile(path, doc)` format and write unresolved documents.
- **Safe Inspection**: `appconfig.Inspect(doc)` and `appconfig.InspectString(doc)` automatically redact sensitive fields to `[REDACTED]` for safe logging without diagnostic leakage.
- **Transactional Migrations**: `appconfig.NewMigrations()` supports sequential `migrations.Register(fromVersion, fn)` dispatch before enrichment and binding.
- **Schema Metadata**: `appconfig.SchemaVersion`, `appconfig.Field(section, key)`, `appconfig.IsSensitive`, `appconfig.IsRequired`, `appconfig.IsInputOnly`, and `appconfig.IsWritable`.

See the complete runnable example at [examples/generated/appconfig](examples/generated/appconfig/main.go).

#### Schema-specific EBNF grammar & recursive-descent parser (#18, #49)

When discovering configuration schemas directly from Go structs (`gogenconf.DiscoverGoModel`), `codegen` can also emit:
- `codegen.GenerateGrammar(model)`: Produces a deterministic, auditable EBNF grammar specialized to the discovered structs, aliases, maps, slices, interfaces (`Impl:field`), mutation operators, and predicate forms.
- `codegen.GenerateSchemaParser(model, opts)`: Generates a reflection-free recursive-descent parser, ordered layer composer, policy checker (`PolicyEnvelope`), and `Load` / `LoadDetailed` / `LoadDocument` / `LoadBytes` / `LoadFile` API directly from `*Model`, using the shared runtime AST/lexer (`RuntimeImport` or `SamePackageRuntime`) with zero `github.com/arran4/gogenconf` runtime dependency.

#### Rich Go type mappings and lifecycle hooks (#15)

`gogenconf` supports a comprehensive matrix of Go types for schema fields, mapped without reflection or runtime library dependencies:

| Category | Supported Types | Resolution & Conversion Semantics |
|---|---|---|
| **Text & Bytes** | `string`, `[]byte` | Direct assignment; exact bytes and whitespace preserved. |
| **Boolean** | `bool` | Parsed via `strconv.ParseBool`. |
| **Signed Integers** | `int`, `int8`, `int16`, `int32`, `int64` | Parsed via `strconv.ParseInt` with bit-width validation. |
| **Unsigned Integers** | `uint`, `uint8`, `uint16`, `uint32`, `uint64` | Parsed via `strconv.ParseUint` with bit-width validation. |
| **Floating Point** | `float32`, `float64` | Parsed via `strconv.ParseFloat`. |
| **Duration** | `time.Duration` | Parsed via `time.ParseDuration` (e.g. `10s`, `500ms`, `2h`). |
| **Scalar Slices** | `[]string`, `[]int`, `[]time.Duration`, etc. | Comma-separated string elements resolved into typed slice elements. |
| **Optional / Pointers** | `*int`, `*string`, `*bool`, `*time.Duration`, etc. | Retains distinction between omission (`nil`) and explicit zero values (e.g. `&0`). |
| **Named / Custom Types** | `type Port int`, `type Secret string`, `net.IP` | Automatically resolves underlying primitives, `ConfigDecoder`, or `encoding.TextUnmarshaler`. |

##### Type-driven lifecycle interfaces

Applications can opt fields, sections, or root configurations into stage behavior through narrow Go interfaces without reflection or string-named hooks:

- **Custom String Decoding**:
  ```go
  type ConfigDecoder interface {
      DecodeConfig(val string) error
  }
  ```
  Types implementing standard `encoding.TextUnmarshaler` (`UnmarshalText([]byte) error`) are also automatically supported.

- **Sanitization & Normalization**:
  ```go
  type ConfigSanitizer interface {
      SanitizeConfig() error
  }
  ```

- **Validation**:
  ```go
  type ConfigValidator interface {
      ValidateConfig() error
  }
  ```

##### Fail-closed sensitive diagnostic redaction

When a field is marked `Sensitive: true` in the schema, validation or conversion errors are fail-closed and automatically redacted to avoid disclosing confidential credentials or keys in logs and diagnostics.

##### Isolated consumer verification gate (#10)

The CI test suite runs an exhaustive consumer gate (`TestConsumerGate` and `TestConsumerGateGoFirstNativeArchitecture` in `integration/consumer_gate_test.go`) across reviewable txtar scenarios (`integration/testdata/consumer-gate/*.txtar`) and Go-first domain models. For every scenario, the gate materializes a clean, independent consumer module with no `go.mod` dependencies on `github.com/arran4/gogenconf`, builds and runs the application, asserts exact expected outputs, and statically proves with `go list -deps ./...` that `gogenconf` does not appear anywhere in the runtime dependency graph (and that Go-first generated binders do not import `reflect`).

The gate scenarios cover:
1. `literal-default`: Literal and default-only scalar configuration binding (`string`, `int`, `bool`, `time.Duration`).
2. `nested-sources`: Dynamic nested resolution (`from_file(from_env("KEY_PATH"))`).
3. `json-source`: JSON file expression resolution (`from_json_file("db.json", ".credentials.password")`).
4. `repeated-sections`: Repeated named sections mapped to typed slice elements (`[]WorkerConfig`).
5. `sensitive-fields`: Sensitive fields with automated redaction in inspection and diagnostic error messages.
6. `input-runtime-only`: Acceptance of migration `InputOnly` fields and unpersisted `RuntimeOnly` fields.
7. `provider-backed`: Lazy, deferred resolution via `Provider[T]`.
8. `custom-hooks-and-types`: Custom types implementing `ConfigSanitizer`, `ConfigValidator`, and `ConfigDecoder`.
9. `unsupported-schema`: Fail-early generation errors for unsupported types before any output is emitted.
10. `address-shaped` / `go2gentoo-shaped` / `downloadsd-shaped`: Realistic multi-section, migration, custom parser, and provider-credential applications.
11. `TestConsumerGateGoFirstNativeArchitecture`: Go-first `DiscoverGoModel` + `GenerateFromModel` + `FullRuntimeCapabilities()` with field-first syntax, maps, anonymous slices, `Database` interface qualifiers, registered `net/url` parser, ordered composition, same-layer overwrite warnings, trusted `PolicyEnvelope` constraints, and sensitive redaction.

#### Production dogfooding

The shipped `gogenconf` syntax CLI now generates and checks in `internal/nativeconfig` through the repository-local `internal/runtimegen` driver. `format`, `validate`, `expr format`, and `expr validate` use that generated runtime in production. The root `gogenconf` parser and formatter remain the canonical public implementation and the differential-conformance oracle; they are not a normal fallback for the CLI syntax path. This demonstrates the dependency-free native parsing boundary from #5, while complete generated-binder dependency removal remains #6 and generator/product parity follow-up remains #12/#19.

#### Roadmap to build-time-only generation (#4)

- **#5**: Generate an application-owned native config runtime instead of importing gogenconf (completed in PR #11).
- **#6**: Generate static resolver and declarer code for dependency-free binders (completed in PR #30).
- **#7**: Generate application-owned provider support and emit only schema-required runtime features (completed in PR #30).
- **#9**: Generate a schema-specialized application config API (completed in PR #32).
- **#15**: Rich Go type mappings and lifecycle hooks without reflection (completed in PR #33).
- **#10**: Isolated consumer gate proving no gogenconf runtime dependency (completed in PR #34).
- **#8**: First-class `gogenconf generate` command and canonical project generation contract (Lane C).

## Defaults, examples, comments, and evolution

- `Default` is an unresolved expression inserted by `Schema.Seed`.
  `Examples` are documentation only. `Schema.Sample` illustrates optional fields
  and repeated sections as inactive comments; it never activates examples.
- `Schema.Enrich` adds missing fields/defaults and sections, refreshes managed
  documentation, and preserves explicit values, user comments, and unknown
  content. A changed default does not overwrite an existing override. Enrichment
  is idempotent; the [evolution goldens](testdata/evolution) make this visible.
- `#` is user-owned and `##` is managed documentation in versioned v1+ files.
  All unversioned/v0 comments are user-owned, even `##` or `###` headings. On
  upgrade, `## Heading` becomes `# # Heading` so a reload cannot claim it as managed.
- Registered consecutive `Migrations` operate transactionally on unresolved
  documents. They advance versions only on success; missing paths and unsupported
  future versions fail. Applications own semantic renames and compatibility
  transformations. Parsing and loading never implicitly save a file.
- `InputOnly` fields remain available through `Schema.Field` for compatibility,
  migration, inspection, and deliberate removal, but `WritableField` excludes them
  from normal editors. They generate no runtime member. `RuntimeOnly` does the
  converse: a concrete application member with no persisted input.
- `Required`, `Sensitive`, repeated sections, and eager/provider policy are explicit
  schema metadata, not inferred from the Go type.

For example, a credential field can have no Default but have an Example
`from_file(from_env(CREDENTIAL_FILE))`. `Seed()` leaves the field absent;
`Sample()` emits an inactive `##   credential from_file(...)` illustration.
`Enrich()` does not activate that example. Conversely, `Default: Literal{"3"}`
for retries inserts an active value when missing. Explicit values always win
over a changed schema default. Managed documentation is associated with fields
and section blocks; user comments never become schema property merely because
their prose resembles documentation.

`Schema` declares Version and ordered Sections. `SectionDefinition` gives Name,
GoName/GoType, Documentation, Fields, Repeated and ExampleNames. `Field` carries
Key, GoName/GoType, Default, Examples, Documentation, Required, Sensitive,
InputOnly, RuntimeOnly, Deprecated, Policy and legacy Environment fallback metadata.
Deprecated suppresses new sample/enrichment entries; InputOnly additionally blocks
normal editing/runtime targets. Required checks missing declarations, not arbitrary
application-specific value validation. Sensitive is inspection/error policy, not
encryption at rest. Applications must validate their domain constraints after binding.

## Migration walkthrough

The [migration example](examples/migration/main.go) registers `v1 → v2` and renames
`old_endpoint` on the unresolved AST. Then enrichment adds a default and docs:

```text
# Before (v1)
section service
    # Operator choice
    old_endpoint https://private.example.test
    extension retain
end

# After explicit migration and enrichment (v2)
section service
    # Operator choice
    extension retain
    ## Current endpoint documentation.
    endpoint https://private.example.test
    retries 3
end
```

Each real document also carries its root `config_version`. Register one step per
consecutive version with `Migrations.Register(from, func(*Document) error)` and
call `Apply(doc, target)`. Each successful step commits its cloned document and
version; a failed step leaves that step's input untouched. Earlier successful
steps remain committed. Wrap the whole operation in your own document clone if
you require all-or-nothing across several steps. Migrations never need resolution;
application migration functions must not perform source I/O. Enrichment does not
guess renames or removals, and neither operation silently writes a file.

## Sensitive inspection and providers

`Schema.Inspect` and `InspectionDocument` use `Sensitive` metadata to redact literals
and calls without an explicit display-safety contract. `StandardDisplayPolicy`
permits known source-only declarations without resolving them. Registering a custom
resolver does **not** authorize displaying its arguments. Underlying document
formatting preserves authored content; inspection is a separate redacted view.

Most fields resolve eagerly into ordinary Go values. A field with
`Policy: gogenconf.ProviderBacked` instead generates `gogenconf.Provider[T]`.
Binding captures the expression without resolving it; `Resolve(ctx)` later reads
the source, including later file changes. Document edits cannot retarget the
captured declaration. Caching, invalidation, and content lifecycle remain outside
the core; adapters can wrap the small interface. See the [generated provider
example](examples/generated/provider).

For a large template or refreshable local content file, choose ProviderBacked
on that schema field. Bind the ordinary endpoint eagerly while retaining
`Content gogenconf.Provider[[]byte]`. Later application code calls
`cfg.Service.Content.Resolve(ctx)`; it sees neither Document nor Expr. Each call
can read changed file data; environment arguments can also change at resolution
time. Only the declaration is snapshotted, not its source environment or bytes.

Inspection and persistence are deliberately different: `InspectionDocument` is
a redacted display copy, not a round-trip save representation. Formatting the
original document preserves even authored sensitive literals. A display-safe
source contract describes argument roles (locator versus secret content); an
unknown custom call fails closed even if its name begins with `from_`.

## Source spans, provenance, and contextual diagnostics

To support actionable configuration errors in real consumers (such as arran4/go2gentoo),
both the canonical `gogenconf` parser and generated application runtimes attach source
positioning and provenance metadata:

- **Source spans**: `Span{Source, Line, Column, Offset}` records the exact origin of authored
  sections, entries, and expressions. Use `ParseNamed(r, filename)` to attach file names.
- **Provenance tracking**: `Origin` explicitly distinguishes `OriginAuthored`, `OriginDefaulted`,
  `OriginEnriched`, and `OriginMigrated`. Defaulted entries have zero spans and `OriginDefaulted`,
  avoiding artificial positions for non-authored syntax.
- **Contextual errors**: Failures across lifecycle stages (`StageParse`, `StageValidate`,
  `StageResolve`, `StageConvert`) return `*ConfigError` wrappers:

```go
doc, err := gogenconf.ParseNamed(r, "app.conf")
if err != nil {
    var cfgErr *gogenconf.ConfigError
    if errors.As(err, &cfgErr) {
        // e.g. "configuration parse app.conf:4:9: invalid expression: missing call argument"
        log.Printf("stage=%s path=%s span=%s err=%v",
            cfgErr.Stage, cfgErr.Path, cfgErr.Source, cfgErr.Err)
    }
}
```

- **Unwrap compatibility**: `ConfigError.Unwrap()` preserves underlying error identity,
  supporting standard `errors.Is` and `errors.As` checks.
- **Sensitive redaction**: When resolution fails on a field marked `Sensitive: true`,
  underlying error messages (which may contain secret data or tokens) are redacted to
  `source resolution failed` to guarantee zero diagnostic leakage.

## Template layout, export, and customization

gogenconf embeds its code generation templates directly in the binary, emitting
application-owned runtime code with zero runtime dependency on `gogenconf`.
Projects can inspect built-in templates, export them, or customize generated code
through layered template overlays.

### Inspecting and exporting templates

```sh
# Display built-in template layout, target artifacts, and capabilities
gogenconf template layout

# Export the complete built-in template set to a directory
gogenconf template export --output ./my-templates

# Export templates as a portable txtar archive
gogenconf template export --as-txtar > templates.txtar
gogenconf template export --as-txtar --output templates.txtar
```

### Layered overlays in code generation

Template customization operates at code generation time. Custom overlays can be
provided as individual named templates, directories, `fs.FS` filesystems, or
portable `txtar` archives:

```go
plan, err := codegen.PlanRuntime(codegen.RuntimeOptions{
	Package: "myconfig",
	Overlays: []codegen.Overlay{
		codegen.OverlayFile("document.go.gotmpl", customDocTmpl),
		codegen.OverlayTxtar(txtarData),
	},
})
files, err := plan.Generate()
```

- **Precedence**: Built-in templates form the base layer. Earlier overlays apply;
  later overlays replace the same named template. Unrelated templates compose.
- **Validation**: Unknown template names and path traversal attempts (`../`, `/`)
  are rejected immediately with clear diagnostics.
- **Integrity**: Generated sources must produce `gofmt`-valid Go code or generation
  fails, preserving deterministic output and dependency-free application code.

## CLI reference

The CLI is schema-independent and never resolves declarations. Every command
supports `--help`/`-h`; root help describes the architecture and documentation.

| Command | Arguments / flags | Behavior |
| --- | --- | --- |
| `gogenconf generate [FILE]` | `--go`, `--root-type`, `--schema`, `--out`, `--pkg`, `--check`, `--clean`, `--runtime`, `--sample` | Generate strongly typed Go models, binders, and runtime artifacts from Go source or a schema. |
| `gogenconf plan [FILE]` | `--go`, `--root-type`, `--schema`, `--out`, `--pkg`, `--json`, `--runtime`, `--sample` | Inspect deterministic multi-file generation plan without modifying disk. |
| `gogenconf doc [FILE]` | `--go`, `--root-type`, `--schema`, `--out`, `--markdown`, `--man`, `--sample`, `--check`, `--app` | Generate Markdown reference docs, section 5 Unix man page, and canonical sample config (alias: `gogenconf schema doc`). |
| `gogenconf schema list [FILE]` | `--go`, `--root-type`, `--schema`, `--json` | Inspect schema sections, fields, Go types, defaults, and policies (alias: `gogenconf list`). |
| `gogenconf schema validate [FILE]` | `--go`, `--root-type`, `--schema` | Validate schema structure and Go mappings against generator constraints without emitting code. |
| `gogenconf schema plan [FILE]` | `--go`, `--root-type`, `--schema`, `--out`, `--pkg`, `--json`, `--runtime`, `--sample` | Inspect generation plan (alias for `gogenconf plan`). |
| `gogenconf format [FILE]` | FILE defaults to `-` (stdin); `--write`, `--check` default false | Canonical stdout, atomic in-place write, or noncanonical check. |
| `gogenconf validate [FILE]` | FILE defaults to stdin | Native syntax/structure only, silent success. |
| `gogenconf expr format [EXPRESSION]` | Omitted or `-` reads stdin | Canonical expression, no resolution. |
| `gogenconf expr validate [EXPRESSION]` | Omitted or `-` reads stdin | Expression grammar only, silent success. |
| `gogenconf template layout` | No flags | Display built-in template layout, capabilities, and target files. |
| `gogenconf template export` | `--output DIR`, `--as-txtar` | Export complete built-in template set to directory or portable txtar archive. |
| `gogenconf version` | No flags | Build version, commit, and date; dev/none/unknown for development builds. |

```sh
# Generate Go configuration package directly from Go types (Go-first):
gogenconf generate --go ./config --root-type Config --out ./configgen --runtime

# Or from an optional standalone schema document:
gogenconf generate --schema schema.conf --out ./config

# Verify generation is up to date in CI without writing files:
gogenconf generate --check --go ./config --out ./configgen

# Generate Markdown reference docs and section 5 man page:
gogenconf doc --go ./config --out ./docs --markdown --man --sample

# Verify documentation on disk is up to date:
gogenconf doc --check --go ./config --out ./docs --markdown --man

# Inspect schema fields, Go types, and defaults:
gogenconf schema list --schema schema.conf
gogenconf list schema.conf --json

# Validate schema structure without writing files:
gogenconf schema validate schema.conf

# Inspect planned files and capabilities:
gogenconf plan --go ./config --json

# Format and validate configuration document syntax:
gogenconf format service.conf
cat service.conf | gogenconf format
gogenconf format --check service.conf
gogenconf format --write service.conf
gogenconf validate service.conf
gogenconf expr format 'from_file(from_env(CREDENTIAL_FILE))'
gogenconf expr validate 'from_json_file(from_env(CONFIG_FILE), .auth.token)'
gogenconf template layout
gogenconf template export --output ./templates
gogenconf template export --as-txtar > templates.txtar
```

### Generated code ownership and warranty

`gogenconf` is a build-time code generator. The project claims **no ownership** over generated code produced by `gogenconf generate` or `codegen`. Generated output belongs entirely to the user and their application project to use, modify, and license as they see fit. Generated source files retain only a neutral provenance marker (`// Code generated by gogenconf. DO NOT EDIT.`) without embedding the generator's copyright or license header.

Consistent with the repository's license, both the generator and all generated output are provided **"AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR IMPLIED**, including but not limited to warranties of merchantability, fitness for a particular purpose, and noninfringement.

`--write` requires a regular input file, rejects symlinks/stdin, preserves its
permissions and uses a same-directory atomic replacement. `--check` and `--write`
are mutually exclusive. Syntax errors, I/O errors and noncanonical checks exit
nonzero. Do not pass secret literal contents on argv. Formatting is not redaction.
`validate` cannot check application fields, resolver registration, required values,
or supported schema versions; those require application schema/binding APIs.

CLI code, extended help, and per-command man pages are generated by pinned
go-subcommand **v0.0.30** from `internal/cli/commands.go`. The local `internal/cligen`
driver disables volatile provenance and the generated unpinned regeneration
shortcut via a main-template overlay. It aggregates generated command pages/help
into `gogenconf(1)` with deterministic gzip output. No go-subcommand runtime
dependency enters either the CLI or library.

## Installation and man pages

Tagged releases are pending. Until the first release, use current `main` or an
explicit commit in place of `REV`:

```sh
go get github.com/arran4/gogenconf@REV
go install github.com/arran4/gogenconf/cmd/gogenconf@REV
```

Once releases exist, the usual forms are:

```sh
go get github.com/arran4/gogenconf
go install github.com/arran4/gogenconf/cmd/gogenconf@latest
```

The release pipeline is configured for Linux/macOS/Windows on amd64/arm64,
tar.gz/Windows zip archives, checksums, and Linux deb/rpm/apk packages. Releases
will include README, license and man pages. None has been published by this PR.

```sh
gzip -dc man/man1/gogenconf.1.gz | man -l -
# Optional system installation from a checkout or release archive:
sudo install -Dm644 man/man1/gogenconf.1.gz /usr/local/share/man/man1/gogenconf.1.gz
man gogenconf
```

## Runnable examples

Run `go run ./examples/<name>` from this checkout; all examples are executed in CI:

- [basic](examples/basic/main.go): parse, format, and explicit typed resolution.
- [nested-sources](examples/nested-sources/main.go): env→file and exact string/bytes.
- [migration](examples/migration/main.go): unresolved rename and enrichment preserving custom content.
- [provider](examples/provider/main.go): deferred file content created after provider construction, then reloaded.
- [generated/basic](examples/generated/basic): application schema, local generator, concrete Config and separate binder.
- [generated/repeated](examples/generated/repeated): named/repeated sections become a typed slice.
- [generated/provider](examples/generated/provider): current library-assisted provider output and deferred loading.
- [generated/runtime](examples/generated/runtime): standalone generated native parser/formatter with no gogenconf runtime import.

Each generated example has a local `//go:generate` driver and checks in its
output so it is directly reviewable and runnable. `go generate ./...` refreshes
the full matrix; #6 and #7 remain responsible for removing the library-assisted
binder/provider boundary.

The integration suite copies codegen sources (not generated output) to a temporary
outside Go module, regenerates, compiles and executes it. A disposable local
replace tests the candidate library; published consumers use a normal module
version. Another test installs the CLI and exercises stdin, help, version,
canonicalization, validation, write permissions, and the compressed manual.

## Packages and development

- `github.com/arran4/gogenconf`: native format, ASTs, schema, migrations/enrichment,
  inspection, registry/resolvers, providers, and binding helpers.
- `github.com/arran4/gogenconf/codegen`: static model/binder generation.
- Generator regressions use embedded `codegen/testdata/*.txtar` scenarios;
  compilation behavior is proven in disposable modules rather than permanent
  generated fixture packages.

```sh
go generate ./...
gofmt -w .
go vet ./...
go test -count=1 ./...
go test -race ./...
go build ./cmd/gogenconf
go mod tidy
git diff --check
hugo --source docs --minify
```

The fixture test checks deterministic regeneration. Update a txtar expected tree
only with `go test ./codegen -run TestGenerationFixtures -update`; CI never does
so. CI also requires a clean generation/tidy diff. Repeat `go generate ./...`
and require no diff before a PR. README is the primary manual: `internal/docgen`
generates ignored Hugo content from it, so edit README rather than generated site
content. The compressed man page is likewise an ignored release artifact,
generated before integration and packaging. See [GENERATED.md](GENERATED.md) for
the complete ownership policy. The site uses local layouts, no vendored theme.
CLI help/man metadata stays in command comments.
CI runs lint, vet, all examples/integration/race tests, deterministic generation,
GoReleaser config checks, Hugo build and Pages deployment for validated main.

## Release and recovery

Do not create a tag manually. The release operator uses the
[first-release issue](https://github.com/arran4/gogenconf/issues/2) when the
maintainer decides the pre-v1 release candidate is ready.
In Actions, dispatch **CI/CD** at main with a `release-major`, `release-minor`,
`release-patch`, `release-test`, `release-rc`, or `release-alpha` mode. For the first
release choose a **pre-v1** candidate, preferably alpha/test, with an explicit
`release_version_override` if necessary. This PR creates no release or tag.

All code/docs/generation gates run first. `arran4/git-tag-inc-action@v1` selects a
version when no override is supplied. The tag script rejects dirty checkouts and
conflicting tags, verifies the exact validated commit, and safely reuses an
existing same-commit tag (including annotated tags). It never force-pushes.
The workflow explicitly dispatches `publish-tag` at the tag because GITHUB_TOKEN
tag pushes do not trigger another push workflow. External v-tag pushes also take
the validation/publication path. GoReleaser v2 builds archives, checksums, packages
and GitHub release notes; prerelease suffixes are recognized automatically.

For a failed tag/publication run, retain the validated commit. Retry release mode
with the **same explicit version override**, or dispatch `publish-tag` on that tag.
A conflicting tag is an error to investigate, not permission to move it. If a
partial GitHub Release already exists, inspect its assets/logs before retrying;
do not silently delete published artifacts. No Docker or token-dependent tap
publishing is required. CLI version/commit/date are injected using GoReleaser's
`-X main.version`, `-X main.commit`, `-X main.date` flags.

Actions account credit/capacity failures are infrastructure limitations. Record
local gate results accurately, but actual CI release execution requires restored
capacity; do not make empty commits to retrigger billing failures.

## Provenance and stability

This pre-v1 project was extracted from the architecture proven in Address PR #52,
merge `7ca592d9aae476169c568d0bd4ce75654a099e48`, with subtree history preserved.
See [PROVENANCE.md](PROVENANCE.md). Application-specific schemas and policy remain
outside this library. API stability is not yet promised; review migrations and
pin tested versions. No future declarers or release artifacts are implied to exist.

## Contributing and engineering guidance

Before changing public behaviour, tests, parsers or generation rules, see
[repository-specific agent/contributor guidance](AGENTS.md). The applicable
rationale is collected in [Suggested Coding Standards](https://arran4.github.io/blog/post/2026/055-suggested-coding-standards-for-repositories-and-agents/);
this is selective guidance, not a blanket rewrite policy. The [standards adoption issue](https://github.com/arran4/gogenconf/issues/27)
tracks the required implementation/test audit separately from documentation.

## License

GPL-3.0-only; see [LICENSE](LICENSE). Copyright (c) 2026 Arran Ubels.

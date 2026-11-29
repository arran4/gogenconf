package integration

import (
	"embed"
	"encoding/json"
	"go/importer"
	"os"
	"path/filepath"
	"strings"
	"testing"

	m "github.com/arran4/gogenconf"
	"github.com/arran4/gogenconf/codegen"
	"github.com/arran4/gogenconf/internal/testutil"
	"golang.org/x/tools/txtar"
)

//go:embed testdata/consumer-gate/*.txtar
var consumerGateCases embed.FS

type gateOptions struct {
	Scenario    string `json:"scenario"`
	Description string `json:"description"`
	ExpectError bool   `json:"expect_error"`
}

type schemaModel struct {
	Version  int            `json:"version"`
	Sections []sectionModel `json:"sections"`
}

type sectionModel struct {
	Name     string       `json:"name"`
	GoName   string       `json:"go_name"`
	GoType   string       `json:"go_type"`
	Repeated bool         `json:"repeated"`
	Fields   []fieldModel `json:"fields"`
}

type fieldModel struct {
	Key         string `json:"key"`
	GoName      string `json:"go_name"`
	GoType      string `json:"go_type"`
	Default     string `json:"default"`
	DefaultExpr string `json:"default_expr"`
	Required    bool   `json:"required"`
	Sensitive   bool   `json:"sensitive"`
	InputOnly   bool   `json:"input_only"`
	RuntimeOnly bool   `json:"runtime_only"`
	Policy      string `json:"policy"`
	Environment string `json:"environment"`
}

func parseSchema(data []byte) (m.Schema, error) {
	var sm schemaModel
	if err := json.Unmarshal(data, &sm); err != nil {
		return m.Schema{}, err
	}
	s := m.Schema{Version: sm.Version}
	for _, sec := range sm.Sections {
		sd := m.SectionDefinition{
			Name:     sec.Name,
			GoName:   sec.GoName,
			GoType:   sec.GoType,
			Repeated: sec.Repeated,
		}
		for _, f := range sec.Fields {
			fd := m.Field{
				Key:         f.Key,
				GoName:      f.GoName,
				GoType:      f.GoType,
				Required:    f.Required,
				Sensitive:   f.Sensitive,
				InputOnly:   f.InputOnly,
				RuntimeOnly: f.RuntimeOnly,
				Environment: f.Environment,
			}
			if f.Default != "" {
				fd.Default = m.Literal{Value: f.Default}
			} else if f.DefaultExpr != "" {
				parsed, err := m.ParseExpr(f.DefaultExpr)
				if err != nil {
					return m.Schema{}, err
				}
				fd.Default = parsed
			}
			if f.Policy == "provider" {
				fd.Policy = m.ProviderBacked
			}
			sd.Fields = append(sd.Fields, fd)
		}
		s.Sections = append(s.Sections, sd)
	}
	return s, nil
}

func fileData(ar *txtar.Archive, name string) []byte {
	for _, f := range ar.Files {
		if f.Name == name {
			return f.Data
		}
	}
	return nil
}

// TestConsumerGate executes the mandatory Issue #10 verification gate:
// proving zero gogenconf runtime dependency across the full consumer feature matrix.
func TestConsumerGate(t *testing.T) {
	cases, err := testutil.LoadCases(consumerGateCases, "testdata/consumer-gate")
	if err != nil {
		t.Fatal(err)
	}
	if len(cases) < 9 {
		t.Fatalf("expected at least 9 consumer gate scenarios, discovered %d", len(cases))
	}

	for _, tc := range cases {
		name := strings.TrimSuffix(filepath.Base(tc.Path), ".txtar")
		t.Run(name, func(t *testing.T) {
			optsData := fileData(tc.Archive, "options.json")
			if optsData == nil {
				t.Fatal("missing options.json in archive")
			}
			var opts gateOptions
			if err := json.Unmarshal(optsData, &opts); err != nil {
				t.Fatalf("unmarshal options.json: %v", err)
			}

			schemaData := fileData(tc.Archive, "schema.json")
			if schemaData == nil {
				t.Fatal("missing schema.json in archive")
			}
			schema, err := parseSchema(schemaData)
			if err != nil {
				t.Fatalf("parse schema: %v", err)
			}

			// Negative test case handling
			if opts.ExpectError {
				errExpected := strings.TrimSpace(string(fileData(tc.Archive, "expected/error.txt")))
				_, err := codegen.GenerateAppAPI(schema, codegen.Options{
					Package:       "appconfig",
					RuntimeImport: "consumer.test/app/internal/nativeconfig",
				})
				if err == nil {
					t.Fatalf("scenario %s expected generation error, got nil", opts.Scenario)
				}
				if !strings.Contains(err.Error(), errExpected) {
					t.Fatalf("scenario %s error mismatch: got %q, want substring %q", opts.Scenario, err.Error(), errExpected)
				}
				return
			}

			// 1. Setup isolated consumer workspace
			dir := t.TempDir()
			goMod := "module consumer.test/app\n\ngo 1.25.0\n"
			if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte(goMod), 0644); err != nil {
				t.Fatal(err)
			}

			// 2. Generate native runtime
			runtimeFiles, err := codegen.GenerateRuntime(codegen.RuntimeOptions{
				Package:      "nativeconfig",
				Capabilities: codegen.FullRuntimeCapabilities(),
			})
			if err != nil {
				t.Fatalf("GenerateRuntime failed: %v", err)
			}
			runtimeDir := filepath.Join(dir, "internal", "nativeconfig")
			if err := runtimeFiles.WriteToDir(runtimeDir); err != nil {
				t.Fatalf("WriteToDir runtime failed: %v", err)
			}

			// 3. Generate schema-specialized app configuration API
			appAPICode, err := codegen.GenerateAppAPI(schema, codegen.Options{
				Package:       "appconfig",
				RuntimeImport: "consumer.test/app/internal/nativeconfig",
			})
			if err != nil {
				t.Fatalf("GenerateAppAPI failed: %v", err)
			}
			appConfigDir := filepath.Join(dir, "appconfig")
			if err := os.MkdirAll(appConfigDir, 0755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(appConfigDir, "config_generated.go"), appAPICode, 0644); err != nil {
				t.Fatal(err)
			}

			// 4. Materialize input tree from txtar
			inputTree, err := testutil.Tree(tc.Archive, "input")
			if err != nil {
				t.Fatalf("Tree(input) failed: %v", err)
			}
			for path, file := range inputTree {
				dest := filepath.Join(dir, filepath.FromSlash(path))
				if err := os.MkdirAll(filepath.Dir(dest), 0755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(dest, file.Data, 0644); err != nil {
					t.Fatal(err)
				}
			}

			// 5. Assert generated runtime & appconfig contain ZERO gogenconf imports
			for _, rf := range runtimeFiles {
				if strings.Contains(string(rf.Content), "github.com/arran4/gogenconf") {
					t.Fatalf("runtime file %s illegally imports gogenconf", rf.Name)
				}
			}
			if strings.Contains(string(appAPICode), "github.com/arran4/gogenconf") {
				t.Fatalf("generated appconfig illegally imports gogenconf")
			}

			// 6. Assert go list -deps ./... contains NO github.com/arran4/gogenconf
			deps := run(t, dir, []string{"GOWORK=off"}, "", "go", "list", "-deps", "./...")
			if strings.Contains(deps, "github.com/arran4/gogenconf") {
				t.Fatalf("consumer module dependency graph illegally contains github.com/arran4/gogenconf:\n%s", deps)
			}

			// 7. Build and run consumer application
			run(t, dir, []string{"GOWORK=off"}, "", "go", "build", "./...")
			stdout := run(t, dir, []string{"GOWORK=off"}, "", "go", "run", ".")

			// 8. Compare stdout with expected
			expectedStdout := string(fileData(tc.Archive, "expected/stdout.txt"))
			if strings.TrimSpace(stdout) != strings.TrimSpace(expectedStdout) {
				t.Fatalf("stdout mismatch:\nGot:\n%s\nWant:\n%s", stdout, expectedStdout)
			}
		})
	}
}

// TestConsumerGateGoFirstNativeArchitecture verifies in an isolated consumer
// module that Go-first discovery + GenerateFromModel + FullRuntimeCapabilities
// compose ordered layers, enforce trusted policy constraints, emit same-layer
// warnings, support field-first syntax, maps, anonymous slices, interfaces, and
// custom URL parsers, redact sensitive fields, and have ZERO runtime dependency
// on github.com/arran4/gogenconf.
func TestConsumerGateGoFirstNativeArchitecture(t *testing.T) {
	dir := t.TempDir()
	goMod := "module consumer.test/gofirst\n\ngo 1.25.0\n"
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte(goMod), 0644); err != nil {
		t.Fatal(err)
	}

	// 1. Author Go domain configuration source with interfaces, maps, slices,
	// registered URL parser, initializer, and sensitive field.
	cfgDir := filepath.Join(dir, "cfgdomain")
	if err := os.MkdirAll(cfgDir, 0755); err != nil {
		t.Fatal(err)
	}
	domainSrc := `package cfgdomain

import "net/url"

// gogenconf:root identity=gofirstapp version=1
type Config struct {
	MaxParallel int                ` + "`gogenconf:\"default=2\"`" + `
	Mirrors     []*url.URL         ` + "`gogenconf:\"parser=ParseURL\"`" + `
	Services    map[string]Service
	Jobs        []Job
	Database    Database
	APIToken    string ` + "`gogenconf:\"sensitive\"`" + `
}

type Service struct {
	Enabled bool ` + "`gogenconf:\"alias=active\"`" + `
	Port    int
}

// gogenconf:initializer NewJob
type Job struct {
	Command string
	Retries int
}

func NewJob() Job {
	return Job{Retries: 3}
}

// gogenconf:impl MySQL as MySQL
// gogenconf:impl *SQLite as SQLite
type Database interface {
	Kind() string
}

type MySQL struct {
	Host string
	Port int
}

func (MySQL) Kind() string { return "mysql" }

type SQLite struct {
	Path string
}

func (SQLite) Kind() string { return "sqlite" }

func ParseURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, err
	}
	if u.Scheme == "" {
		u.Scheme = "https"
	}
	return u, nil
}
`
	if err := os.WriteFile(filepath.Join(cfgDir, "types.go"), []byte(domainSrc), 0644); err != nil {
		t.Fatal(err)
	}

	// 2. Run Go-first static schema discovery and code generation.
	model, err := m.DiscoverGoModel(m.GoDiscoveryOptions{
		Dir:      cfgDir,
		RootType: "Config",
		Importer: importer.Default(),
	})
	if err != nil {
		t.Fatalf("DiscoverGoModel failed: %v", err)
	}

	runtimeFiles, err := codegen.GenerateRuntime(codegen.RuntimeOptions{
		Package:      "nativeconfig",
		Capabilities: codegen.FullRuntimeCapabilities(),
	})
	if err != nil {
		t.Fatalf("GenerateRuntime failed: %v", err)
	}
	if err := runtimeFiles.WriteToDir(filepath.Join(dir, "internal", "nativeconfig")); err != nil {
		t.Fatalf("WriteToDir failed: %v", err)
	}

	binderCode, err := codegen.GenerateFromModel(model, codegen.Options{
		Package:       "appconfig",
		ConfigImport:  "consumer.test/gofirst/cfgdomain",
		RuntimeImport: "consumer.test/gofirst/internal/nativeconfig",
	})
	if err != nil {
		t.Fatalf("GenerateFromModel failed: %v", err)
	}
	if strings.Contains(string(binderCode), "github.com/arran4/gogenconf") {
		t.Fatalf("generated binder illegally imports github.com/arran4/gogenconf")
	}
	if strings.Contains(string(binderCode), `"reflect"`) {
		t.Fatalf("generated binder illegally imports reflect")
	}
	appDir := filepath.Join(dir, "appconfig")
	if err := os.MkdirAll(appDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(appDir, "config_model_generated.go"), binderCode, 0644); err != nil {
		t.Fatal(err)
	}

	// 3. Consumer main exercises ordered composition, policy constraints, same-layer warnings, and redaction.
	mainSrc := `package main

import (
	"context"
	"fmt"
	"strings"

	"consumer.test/gofirst/appconfig"
	"consumer.test/gofirst/internal/nativeconfig"
)

func main() {
	ctx := context.Background()

	defaultsDoc, err := nativeconfig.ParseNamed(strings.NewReader(` + "`" + `config for gofirstapp version 1

max_parallel 2
mirrors {
	https://default.example.test/
}
services web enabled true
services web port 8080
MySQL:database host db.internal
MySQL:database port 3306
` + "`" + `), "00-defaults.ggc")
	if err != nil {
		panic(err)
	}

	systemDoc, err := nativeconfig.ParseNamed(strings.NewReader(` + "`" + `config for gofirstapp version 1

api_token top-secret-token-value
services web port 8443
` + "`" + `), "10-system.ggc")
	if err != nil {
		panic(err)
	}

	userDoc, err := nativeconfig.ParseNamed(strings.NewReader(` + "`" + `config for gofirstapp version 1

mirrors {
	mirror-a.example.test/repo
	https://mirror-b.example.test/repo
}
jobs {
	{
		command sync
	}
}
max_parallel 3
max_parallel 4
` + "`" + `), "20-user.ggc")
	if err != nil {
		panic(err)
	}

	policy := nativeconfig.NewPolicyEnvelope()
	policy.MarkSystemOnly("api_token", "system")
	policy.MarkSensitive("api_token")
	policy.RequireMaxInt("max_parallel", 4, "system")

	layers := []nativeconfig.SourceLayer{
		{Name: "00-defaults.ggc", Layer: "defaults", Document: defaultsDoc, Trusted: true},
		{Name: "10-system.ggc", Layer: "system", Document: systemDoc, Trusted: true},
		{Name: "20-user.ggc", Layer: "user", Document: userDoc, Trusted: false},
	}

	res, err := nativeconfig.ComposeWithPolicyDetailed(layers, nativeconfig.CompositionOptions{
		ExpectedIdentity: "gofirstapp",
		MaxVersion:       1,
		SensitivePaths:   map[string]bool{"api_token": true},
	}, policy)
	if err != nil {
		panic(err)
	}

	cfg, err := appconfig.Bind(ctx, res.Document, nil, nil)
	if err != nil {
		panic(err)
	}

	// Verify untrusted modification of system-only api_token fails without leaking secret.
	badUserDoc, err := nativeconfig.ParseNamed(strings.NewReader("config for gofirstapp version 1\napi_token bad-override-secret\n"), "bad-user.ggc")
	if err != nil {
		panic(err)
	}
	_, policyErr := nativeconfig.ComposeWithPolicyDetailed([]nativeconfig.SourceLayer{
		{Name: "00-defaults.ggc", Layer: "defaults", Document: defaultsDoc, Trusted: true},
		{Name: "10-system.ggc", Layer: "system", Document: systemDoc, Trusted: true},
		{Name: "bad-user.ggc", Layer: "user", Document: badUserDoc, Trusted: false},
	}, nativeconfig.CompositionOptions{
		ExpectedIdentity: "gofirstapp",
		MaxVersion:       1,
		SensitivePaths:   map[string]bool{"api_token": true},
	}, policy)
	if policyErr == nil {
		panic("expected trusted policy violation for untrusted api_token override")
	}
	if strings.Contains(policyErr.Error(), "top-secret-token-value") || strings.Contains(policyErr.Error(), "bad-override-secret") {
		panic("sensitive value leaked in policy error: " + policyErr.Error())
	}

	fmt.Printf("parallel=%d mirrors=%d first_mirror=%s web=%t:%d jobs=%d retries=%d db=%s warnings=%d policy_blocked=true\n",
		cfg.MaxParallel,
		len(cfg.Mirrors),
		cfg.Mirrors[0].String(),
		cfg.Services["web"].Enabled,
		cfg.Services["web"].Port,
		len(cfg.Jobs),
		cfg.Jobs[0].Retries,
		cfg.Database.Kind(),
		len(res.Diagnostics),
	)
}
`
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte(mainSrc), 0644); err != nil {
		t.Fatal(err)
	}

	deps := run(t, dir, []string{"GOWORK=off"}, "", "go", "list", "-deps", "./...")
	if strings.Contains(deps, "github.com/arran4/gogenconf") {
		t.Fatalf("Go-first consumer module illegally depends on github.com/arran4/gogenconf:\n%s", deps)
	}

	run(t, dir, []string{"GOWORK=off"}, "", "go", "build", "./...")
	stdout := run(t, dir, []string{"GOWORK=off"}, "", "go", "run", ".")
	want := "parallel=4 mirrors=2 first_mirror=https://mirror-a.example.test/repo web=true:8443 jobs=1 retries=3 db=mysql warnings=1 policy_blocked=true"
	if strings.TrimSpace(stdout) != want {
		t.Fatalf("stdout mismatch:\ngot:  %s\nwant: %s", strings.TrimSpace(stdout), want)
	}
}

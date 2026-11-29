package codegen_test

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	m "github.com/arran4/gogenconf"
	"github.com/arran4/gogenconf/codegen"
)

const recursiveAppTypesSrc = `package appcfg

import "time"

// DB is a configurable database backend.
// gogenconf:impl MySQL as MySQL
// gogenconf:impl SQLite as SQLite
type DB interface {
	isDB()
}

type MySQL struct {
	Host string
	Port int
}

func (MySQL) isDB() {}

type SQLite struct {
	Path string
}

func (SQLite) isDB() {}

type Endpoint struct {
	Proto string
	Port  int
}

type Service struct {
	Enabled   bool
	Port      int
	Role      string
	Endpoints []Endpoint
}

type Job struct {
	Command string
	Retries int
}

// gogenconf:root myapp version 1
type AppConfig struct {
	Services    map[string]Service
	Mirrors     []string
	Jobs        []Job
	Labels      map[string]string
	Database    DB
	SecretToken string        ` + "`gogenconf:\"sensitive\"`" + `
	Timeout     time.Duration ` + "`gogenconf:\"default=5s\"`" + `
}
`

func discoverRecursiveAppModel(t *testing.T) *m.Model {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/testapp\n\ngo 1.25.0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "types.go"), []byte(recursiveAppTypesSrc), 0o600); err != nil {
		t.Fatal(err)
	}
	model, err := m.DiscoverGoModel(m.GoDiscoveryOptions{
		Dir: dir,
	})
	if err != nil {
		t.Fatalf("DiscoverGoModel failed: %v", err)
	}
	return model
}

func TestGenerateGrammarDeterministicAndComplete(t *testing.T) {
	model := discoverRecursiveAppModel(t)

	g1, err := codegen.GenerateGrammar(model)
	if err != nil {
		t.Fatalf("GenerateGrammar #1 failed: %v", err)
	}
	g2, err := codegen.GenerateGrammar(model)
	if err != nil {
		t.Fatalf("GenerateGrammar #2 failed: %v", err)
	}
	if g1 != g2 {
		t.Fatalf("GenerateGrammar output is non-deterministic")
	}

	wantSubs := []string{
		`config" "for" "myapp" "version"`,
		`mutation_op`,
		`[+~]`,
		`predicate`,
		`root_member`,
		`"services"`,
		`"mirrors"`,
		`"jobs"`,
		`"labels"`,
		`"database"`,
		`iface_DB`,
		`"MySQL" ":"`,
		`"SQLite" ":"`,
		`struct_Service`,
		`struct_Job`,
	}
	for _, sub := range wantSubs {
		if !strings.Contains(g1, sub) {
			t.Errorf("grammar missing expected production/token %q\nGrammar:\n%s", sub, g1)
		}
	}
}

func TestGenerateSchemaParserIsolatedConsumer(t *testing.T) {
	model := discoverRecursiveAppModel(t)

	// Re-point model root & named types to example.com/app/appcfg inside temp module.
	workDir := t.TempDir()
	appDir := filepath.Join(workDir, "appcfg")
	cfgDir := filepath.Join(workDir, "config")
	if err := os.MkdirAll(appDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workDir, "go.mod"), []byte("module example.com/app\n\ngo 1.25.0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(appDir, "types.go"), []byte(recursiveAppTypesSrc), 0o600); err != nil {
		t.Fatal(err)
	}

	localModel, err := m.DiscoverGoModel(m.GoDiscoveryOptions{
		Dir: appDir,
	})
	if err != nil {
		t.Fatalf("DiscoverGoModel on appcfg failed: %v", err)
	}

	rtFiles, err := codegen.GenerateRuntime(codegen.RuntimeOptions{
		Package:      "config",
		Capabilities: codegen.FullRuntimeCapabilities(),
	})
	if err != nil {
		t.Fatalf("GenerateRuntime failed: %v", err)
	}
	for _, rf := range rtFiles {
		if err := os.WriteFile(filepath.Join(cfgDir, rf.Name), rf.Content, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	parserSrc, err := codegen.GenerateSchemaParser(localModel, codegen.Options{
		Package:            "config",
		SamePackageRuntime: true,
		ConfigImport:       "example.com/app/appcfg",
		SkipModel:          true,
	})
	if err != nil {
		t.Fatalf("GenerateSchemaParser failed: %v\nModel: %+v", err, model.Identity)
	}
	if strings.Contains(string(parserSrc), `"github.com/arran4/gogenconf"`) {
		t.Fatalf("generated schema parser unexpectedly imports gogenconf")
	}
	if strings.Contains(string(parserSrc), `"reflect"`) {
		t.Fatalf("generated schema parser unexpectedly imports reflect")
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "schema_parser_generated.go"), parserSrc, 0o600); err != nil {
		t.Fatal(err)
	}

	consumerTest := `package config_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"example.com/app/appcfg"
	"example.com/app/config"
)

func TestSchemaParserEndToEndContracts(t *testing.T) {
	ctx := context.Background()
	if config.Grammar() == "" || !strings.Contains(config.Grammar(), "\"services\"") {
		t.Fatalf("unexpected Grammar() output: %s", config.Grammar())
	}

	sysFile := filepath.Join(t.TempDir(), "system.ggc")
	err := os.WriteFile(sysFile, []byte(` + "`" + `
config for myapp version 1

services {
	web {
		enabled true
		port 8080
		role frontend
		endpoints {
			{
				proto https
				port 443
			}
			{
				proto http
				port 80
			}
		}
	}
	api {
		enabled true
		port 9000
		role backend
	}
}

mirrors {
	https://a.example.test/
	https://b.example.test/
}

jobs {
	{
		command sync
		retries 3
	}
	{
		command cleanup
		retries 1
	}
}

labels {
	env prod
	team platform
}

MySQL:database {
	host localhost
	port 3306
}
` + "`" + `), 0o600)
	if err != nil {
		t.Fatal(err)
	}

	// Cross-layer composition with field-first paths, mutations, correlated queries, and interface traversal.
	res, err := config.LoadDetailed(ctx,
		config.Defaults(),
		config.File(sysFile),
		config.String(` + "`" + `
config for myapp version 1
services web port[=] 9090
services[?role="backend"][~*] {
	enabled false
}
services newservice[+] {
	enabled true
	port 7000
	role worker
}
services web[?role="frontend"][+~] {
	enabled false
}
mirrors[+] https://c.example.test/
mirrors[?="https://b.example.test/"][-]
jobs[+] {
	command verify
	retries 2
}
jobs[?command="sync"][~] {
	retries 5
}
jobs[?command="cleanup"][-]
MySQL:database host db.example.test
` + "`" + `),
	)
	if err != nil {
		t.Fatalf("LoadDetailed failed: %v", err)
	}

	cfg := res.Config
	if cfg.Timeout != 5*time.Second {
		t.Fatalf("expected default Timeout 5s, got %v", cfg.Timeout)
	}
	if cfg.Services["web"].Port != 9090 || cfg.Services["web"].Enabled {
		t.Fatalf("unexpected web service: %+v", cfg.Services["web"])
	}
	if cfg.Services["api"].Enabled {
		t.Fatalf("expected backend api service disabled, got %+v", cfg.Services["api"])
	}
	if !cfg.Services["newservice"].Enabled || cfg.Services["newservice"].Port != 7000 {
		t.Fatalf("unexpected newservice: %+v", cfg.Services["newservice"])
	}
	if !reflect.DeepEqual(cfg.Mirrors, []string{"https://a.example.test/", "https://c.example.test/"}) {
		t.Fatalf("unexpected mirrors: %#v", cfg.Mirrors)
	}
	if len(cfg.Jobs) != 2 || cfg.Jobs[0].Command != "sync" || cfg.Jobs[0].Retries != 5 || cfg.Jobs[1].Command != "verify" {
		t.Fatalf("unexpected jobs: %#v", cfg.Jobs)
	}
	db, ok := cfg.Database.(appcfg.MySQL)
	if !ok || db.Host != "db.example.test" || db.Port != 3306 {
		t.Fatalf("unexpected database: %T %+v", cfg.Database, cfg.Database)
	}
	if len(res.Warnings) != 0 {
		t.Fatalf("expected 0 same-layer overwrite warnings across layers, got %+v", res.Warnings)
	}

	// Same-layer complete overwrite warning (#24) vs slice clearing & map clearing rules.
	sameLayerRes, err := config.LoadDetailed(ctx,
		config.File(sysFile),
		config.NamedString("override.ggc", ` + "`" + `
config for myapp version 1
mirrors {}
labels[=] {}
timeout 10s
timeout 20s
SQLite:database[=] {
	path ./database.db
}
` + "`" + `),
	)
	if err != nil {
		t.Fatalf("same-layer load failed: %v", err)
	}
	if len(sameLayerRes.Config.Mirrors) != 0 {
		t.Fatalf("bare empty slice should clear inherited mirrors, got %#v", sameLayerRes.Config.Mirrors)
	}
	if len(sameLayerRes.Config.Labels) != 0 {
		t.Fatalf("explicit [=] {} should clear labels map, got %#v", sameLayerRes.Config.Labels)
	}
	sq, ok := sameLayerRes.Config.Database.(appcfg.SQLite)
	if !ok || sq.Path != "./database.db" {
		t.Fatalf("expected replaced SQLite database, got %T %+v", sameLayerRes.Config.Database, sameLayerRes.Config.Database)
	}
	if len(sameLayerRes.Warnings) != 1 || sameLayerRes.Warnings[0].Code != config.CodeSameLayerOverwrite || sameLayerRes.Warnings[0].Path != "timeout" {
		t.Fatalf("expected single timeout same-layer overwrite warning, got %+v", sameLayerRes.Warnings)
	}

	// Rejection matrix checks.
	failCases := []struct {
		name  string
		input string
	}{
		{
			name:  "bare empty map rejected",
			input: "labels {}\n",
		},
		{
			name:  "batch slice insertion rejected",
			input: "jobs[+] {\n\t{\n\t\tcommand a\n\t}\n}\n",
		},
		{
			name:  "keyed guard mismatch fails",
			input: "services web[?role=\"backend\"][+~] {\n\tenabled false\n}\n",
		},
		{
			name:  "guarded upsert absent key fails",
			input: "services absent[?role=\"frontend\"][+~] {\n\tenabled false\n}\n",
		},
		{
			name:  "incompatible interface merge fails",
			input: "SQLite:database path ./bad.db\n",
		},
		{
			name:  "missing interface qualifier on existing fails",
			input: "database host other\n",
		},
		{
			name:  "ancestor mutation followed by path traversal fails",
			input: "config for myapp version 1\nservices[~] web port 8081\n",
		},
	}
	for _, tc := range failCases {
		if _, err := config.Load(ctx, config.File(sysFile), config.String(tc.input)); err == nil {
			t.Errorf("%s: expected error, got nil", tc.name)
		}
	}

	// Single-statement headerless config.String(...) override also works seamlessly.
	fragCfg, fragErr := config.Load(ctx, config.Defaults(), config.String("timeout 7s"))
	if fragErr != nil || fragCfg.Timeout != 7*time.Second {
		t.Fatalf("headerless String override failed: %v, cfg=%+v", fragErr, fragCfg)
	}

	// Sensitive redaction check: SecretToken error must never leak raw secret value.
	badSecret := "super-secret-value-leak-check"
	_, err = config.Load(ctx, config.String("secret_token "+badSecret+"\nlabels[=] {}\n"), config.WithPolicy(func() *config.PolicyEnvelope {
		p := config.NewPolicyEnvelope()
		p.RequirePresent("services.web", "policy")
		return p
	}()))
	if err == nil {
		t.Fatal("expected policy error for missing services.web")
	}
	if strings.Contains(err.Error(), badSecret) {
		t.Fatalf("error leaked secret: %v", err)
	}
	_, sysErr := config.Load(ctx, config.TrustedDocumentSource("system", nil), config.String("config for myapp version 1\nsecret_token "+badSecret+"\n"), config.WithPolicy(func() *config.PolicyEnvelope {
		p := config.NewPolicyEnvelope()
		p.MarkSystemOnly("secret_token", "system")
		return p
	}()))
	if sysErr == nil {
		t.Fatal("expected system-only policy violation for untrusted secret_token")
	}
	if strings.Contains(sysErr.Error(), badSecret) {
		t.Fatalf("policy violation leaked secret: %v", sysErr)
	}

	// Check correlated nested predicate on Endpoints slice inside service.
	corrRes, err := config.Load(ctx, config.File(sysFile), config.String(` + "`" + `
config for myapp version 1
services[?endpoints[?proto="https"].port="443"][~] {
	port 8443
}
services[?endpoints[?proto="http"].port="443"][~*] {
	port 9999
}
` + "`" + `))
	if err != nil {
		t.Fatalf("correlated predicate test failed: %v", err)
	}
	if corrRes.Services["web"].Port != 8443 {
		t.Fatalf("correlated match should update web port to 8443 and non-correlated [proto=http].port=443 must not overwrite to 9999, got %+v", corrRes.Services["web"])
	}

	// ConfigError check without secret leakage.
	_, sensErr := config.Load(ctx, config.String("services web[?role=\"backend\"][-]"))
	var ce *config.ConfigError
	if !errors.As(sensErr, &ce) {
		t.Fatalf("expected *config.ConfigError, got %T: %v", sensErr, sensErr)
	}
}
`
	if err := os.WriteFile(filepath.Join(cfgDir, "parser_test.go"), []byte(consumerTest), 0o600); err != nil {
		t.Fatal(err)
	}

	// Verify GOWORK=off go list -deps ./config has ZERO gogenconf imports, and direct imports of schema parser have ZERO reflect.
	depsCmd := exec.Command("go", "list", "-deps", "./config")
	depsCmd.Dir = workDir
	depsCmd.Env = append(os.Environ(), "GOWORK=off")
	var depsOut bytes.Buffer
	depsCmd.Stdout = &depsOut
	depsCmd.Stderr = &depsOut
	if err := depsCmd.Run(); err != nil {
		t.Fatalf("go list -deps failed: %v\n%s", err, depsOut.String())
	}
	for _, line := range strings.Split(depsOut.String(), "\n") {
		pkg := strings.TrimSpace(line)
		if pkg == "" {
			continue
		}
		if strings.HasPrefix(pkg, "github.com/arran4/gogenconf") {
			t.Fatalf("isolated generated package unexpectedly depends on %s", pkg)
		}
	}

	testCmd := exec.Command("go", "test", "-v", "-count=1", "./config")
	testCmd.Dir = workDir
	testCmd.Env = append(os.Environ(), "GOWORK=off")
	out, err := testCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("isolated consumer test failed: %v\n%s", err, string(out))
	}
}

func TestSchemaParserDifferentialAgainstComposeModel(t *testing.T) {
	model := discoverRecursiveAppModel(t)
	parserSrc, err := codegen.GenerateSchemaParser(model, codegen.Options{
		Package:            "diffcfg",
		SamePackageRuntime: true,
	})
	if err != nil {
		t.Fatalf("GenerateSchemaParser failed: %v", err)
	}
	rtFiles, err := codegen.GenerateRuntime(codegen.RuntimeOptions{
		Package:      "diffcfg",
		Capabilities: codegen.FullRuntimeCapabilities(),
	})
	if err != nil {
		t.Fatalf("GenerateRuntime failed: %v", err)
	}

	// Also verify ComposeModel on matching docs in Go.
	layer1, err := m.Parse(strings.NewReader(`
config for myapp version 1
services {
	web {
		enabled true
		port 8080
		role frontend
	}
}
mirrors {
	https://a.example.test/
}
labels {
	env dev
}
`))
	if err != nil {
		t.Fatalf("parse layer1 failed: %v", err)
	}
	layer2, err := m.Parse(strings.NewReader(`
config for myapp version 1
services web port[=] 9090
mirrors[+] https://b.example.test/
`))
	if err != nil {
		t.Fatalf("parse layer2 failed: %v", err)
	}
	astRes, err := m.ComposeModel(model, []m.SourceLayer{
		{Name: "base", Layer: "base", Document: layer1},
		{Name: "override", Layer: "override", Document: layer2},
	}, m.CompositionOptions{ExpectedIdentity: "myapp", MaxVersion: 1})
	if err != nil {
		t.Fatalf("ComposeModel failed: %v", err)
	}
	webPortLit, ok := astRes.Value.PathValue("services", "web", "port").Scalar.(m.Literal)
	if !ok || webPortLit.Value != "9090" {
		t.Fatalf("ComposeModel unexpected web.port: %+v", astRes.Value.PathValue("services", "web", "port"))
	}

	// Compile & run generated parser in isolated temp module against exact same layers.
	workDir := t.TempDir()
	pkgDir := filepath.Join(workDir, "diffcfg")
	if err := os.MkdirAll(pkgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workDir, "go.mod"), []byte("module example.com/diff\n\ngo 1.25.0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, rf := range rtFiles {
		if err := os.WriteFile(filepath.Join(pkgDir, rf.Name), rf.Content, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(pkgDir, "schema_parser_generated.go"), parserSrc, 0o600); err != nil {
		t.Fatal(err)
	}
	diffTest := `package diffcfg
import (
	"context"
	"testing"
)
func TestDifferentialMatch(t *testing.T) {
	cfg, err := Load(context.Background(),
		String("config for myapp version 1\nservices {\n\tweb {\n\t\tenabled true\n\t\tport 8080\n\t\trole frontend\n\t}\n}\nmirrors {\n\thttps://a.example.test/\n}\nlabels {\n\tenv dev\n}\n"),
		String("config for myapp version 1\nservices web port[=] 9090\nmirrors[+] https://b.example.test/\n"),
	)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if cfg.Services["web"].Port != 9090 || len(cfg.Mirrors) != 2 || cfg.Labels["env"] != "dev" {
		t.Fatalf("unexpected decoded config: %+v", cfg)
	}
}
`
	if err := os.WriteFile(filepath.Join(pkgDir, "diff_test.go"), []byte(diffTest), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("go", "test", "-count=1", "./diffcfg")
	cmd.Dir = workDir
	cmd.Env = append(os.Environ(), "GOWORK=off")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("differential isolated run failed: %v\n%s", err, string(out))
	}
}

func BenchmarkSchemaParserVsGenericBind(b *testing.B) {
	dir := b.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/benchapp\n\ngo 1.25.0\n"), 0o600); err != nil {
		b.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "types.go"), []byte(recursiveAppTypesSrc), 0o600); err != nil {
		b.Fatal(err)
	}
	model, err := m.DiscoverGoModel(m.GoDiscoveryOptions{Dir: dir})
	if err != nil {
		b.Fatalf("DiscoverGoModel failed: %v", err)
	}
	input := `
config for myapp version 1
services {
	web {
		enabled true
		port 8080
		role frontend
	}
}
mirrors {
	https://a.example.test/
	https://b.example.test/
}
labels {
	env prod
}
`
	b.Run("GenerateSchemaParser", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			src, err := codegen.GenerateSchemaParser(model, codegen.Options{
				Package:            "benchcfg",
				SamePackageRuntime: true,
			})
			if err != nil || len(src) == 0 {
				b.Fatalf("GenerateSchemaParser failed: %v", err)
			}
		}
	})
	b.Run("GenericComposeModel", func(b *testing.B) {
		ctx := context.Background()
		_ = ctx
		for i := 0; i < b.N; i++ {
			doc, err := m.Parse(strings.NewReader(input))
			if err != nil {
				b.Fatal(err)
			}
			if _, err := m.ComposeModel(model, []m.SourceLayer{{Name: "mem", Layer: "mem", Document: doc}}, m.CompositionOptions{}); err != nil {
				b.Fatal(err)
			}
		}
	})
}

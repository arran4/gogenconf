package codegen_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	m "github.com/arran4/gogenconf"
	"github.com/arran4/gogenconf/codegen"
)

// TestCurrentPathStaticVsBinderParity verifies behavioral parity between
// GenerateBinder (legacy library-backed resolver) and GenerateAppAPI (standalone
// static decoder + native runtime) across scalars, defaults, slices, maps,
// repeated sections, missing required fields, and sensitive error redaction,
// while ensuring staticapp has zero runtime dependency on gogenconf.
func TestCurrentPathStaticVsBinderParity(t *testing.T) {
	schema := m.Schema{
		Version: 1,
		Sections: []m.SectionDefinition{
			{
				Name:   "service",
				GoName: "Service",
				GoType: "ServiceConfig",
				Fields: []m.Field{
					{Key: "endpoint", GoName: "Endpoint", GoType: "string", Default: m.Literal{Value: "http://localhost:8080"}},
					{Key: "retries", GoName: "Retries", GoType: "int", Default: m.Literal{Value: "3"}},
					{Key: "tags", GoName: "Tags", GoType: "[]string"},
					{Key: "headers", GoName: "Headers", GoType: "map[string]string"},
					{Key: "credential", GoName: "Credential", GoType: "[]byte", Sensitive: true},
				},
			},
			{
				Name:     "worker",
				GoName:   "Workers",
				GoType:   "WorkerConfig",
				Repeated: true,
				Fields: []m.Field{
					{Key: "concurrency", GoName: "Concurrency", GoType: "int", Required: true},
				},
			},
		},
	}

	modelBytes, err := codegen.GenerateModel(schema, codegen.Options{Package: "appconfig"})
	if err != nil {
		t.Fatalf("GenerateModel: %v", err)
	}
	binderBytes, err := codegen.GenerateBinder(schema, codegen.Options{
		Package:       "binding",
		RuntimeImport: "github.com/arran4/gogenconf",
		ConfigImport:  "example.test/diff/appconfig",
	})
	if err != nil {
		t.Fatalf("GenerateBinder: %v", err)
	}
	staticAppBytes, err := codegen.GenerateAppAPI(schema, codegen.Options{
		Package:       "staticapp",
		RuntimeImport: "example.test/diff/nativeconfig",
	})
	if err != nil {
		t.Fatalf("GenerateAppAPI: %v", err)
	}
	runtimeFiles, err := codegen.GenerateRuntime(codegen.RuntimeOptions{
		Package:      "nativeconfig",
		Capabilities: codegen.FullRuntimeCapabilities(),
	})
	if err != nil {
		t.Fatalf("GenerateRuntime: %v", err)
	}

	dir := t.TempDir()
	repoRoot, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	goMod := "module example.test/diff\n\ngo 1.25.0\n\nrequire github.com/arran4/gogenconf v0.0.0\n\nreplace github.com/arran4/gogenconf => " + repoRoot + "\n"
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte(goMod), 0644); err != nil {
		t.Fatal(err)
	}

	appDir := filepath.Join(dir, "appconfig")
	if err := os.MkdirAll(appDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(appDir, "config_generated.go"), modelBytes, 0644); err != nil {
		t.Fatal(err)
	}

	bindingDir := filepath.Join(dir, "binding")
	if err := os.MkdirAll(bindingDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bindingDir, "binding_generated.go"), binderBytes, 0644); err != nil {
		t.Fatal(err)
	}

	if err := runtimeFiles.WriteToDir(filepath.Join(dir, "nativeconfig")); err != nil {
		t.Fatal(err)
	}

	staticDir := filepath.Join(dir, "staticapp")
	if err := os.MkdirAll(staticDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(staticDir, "config_generated.go"), staticAppBytes, 0644); err != nil {
		t.Fatal(err)
	}

	const harness = `package main

import (
	"bytes"
	"context"
	"fmt"
	"reflect"
	"strings"

	"github.com/arran4/gogenconf"
	"example.test/diff/binding"
	"example.test/diff/nativeconfig"
	"example.test/diff/staticapp"
)

func main() {
	ctx := context.Background()

	// 1. Populated scalars, slices, maps, and repeated sections parity
	{
		input := "config_version 1\n" +
			"section service\n" +
			"    endpoint https://api.prod.example.com\n" +
			"    retries 5\n" +
			"    tags [ web, primary ]\n" +
			"    headers { Authorization: bearer_token, X-Tier: gold }\n" +
			"    credential \"secret-token-12345\"\n" +
			"end\n" +
			"section worker w1\n" +
			"    concurrency 16\n" +
			"end\n" +
			"section worker w2\n" +
			"    concurrency 32\n" +
			"end\n"

		docHist, err := gogenconf.Parse(strings.NewReader(input))
		if err != nil {
			panic(err)
		}
		regHist, err := gogenconf.NewStandardRegistry()
		if err != nil {
			panic(err)
		}
		cfgHist, err := binding.Resolve(ctx, docHist, regHist, nil)
		if err != nil {
			panic(fmt.Sprintf("binder resolve failed: %v", err))
		}

		docStatic, err := nativeconfig.Parse(strings.NewReader(input))
		if err != nil {
			panic(err)
		}
		cfgStatic, err := staticapp.LoadDocument(ctx, docStatic)
		if err != nil {
			panic(fmt.Sprintf("static load failed: %v", err))
		}

		if cfgHist.Service.Endpoint != cfgStatic.Service.Endpoint {
			panic(fmt.Sprintf("Endpoint mismatch: binder=%q, static=%q", cfgHist.Service.Endpoint, cfgStatic.Service.Endpoint))
		}
		if cfgHist.Service.Retries != cfgStatic.Service.Retries {
			panic(fmt.Sprintf("Retries mismatch: binder=%d, static=%d", cfgHist.Service.Retries, cfgStatic.Service.Retries))
		}
		if !reflect.DeepEqual(cfgHist.Service.Tags, cfgStatic.Service.Tags) {
			panic(fmt.Sprintf("Tags mismatch: binder=%v, static=%v", cfgHist.Service.Tags, cfgStatic.Service.Tags))
		}
		if !reflect.DeepEqual(cfgHist.Service.Headers, cfgStatic.Service.Headers) {
			panic(fmt.Sprintf("Headers mismatch: binder=%v, static=%v", cfgHist.Service.Headers, cfgStatic.Service.Headers))
		}
		if !bytes.Equal(cfgHist.Service.Credential, cfgStatic.Service.Credential) {
			panic("Credential mismatch")
		}
		if len(cfgHist.Workers) != len(cfgStatic.Workers) {
			panic(fmt.Sprintf("Workers count mismatch: binder=%d, static=%d", len(cfgHist.Workers), len(cfgStatic.Workers)))
		}
		for i := range cfgHist.Workers {
			if cfgHist.Workers[i].Name != cfgStatic.Workers[i].Name || cfgHist.Workers[i].Concurrency != cfgStatic.Workers[i].Concurrency {
				panic(fmt.Sprintf("Worker[%d] mismatch: binder=%+v, static=%+v", i, cfgHist.Workers[i], cfgStatic.Workers[i]))
			}
		}
	}

	// 2. Canonical brace containers decoded by staticapp
	{
		braceInput := "config_version 1\nworker w1 {\n  concurrency 24\n}\n"
		docStatic, err := nativeconfig.Parse(strings.NewReader(braceInput))
		if err != nil {
			panic(err)
		}
		cfgStatic, err := staticapp.LoadDocument(ctx, docStatic)
		if err != nil {
			panic(err)
		}
		if len(cfgStatic.Workers) != 1 || cfgStatic.Workers[0].Name != "w1" || cfgStatic.Workers[0].Concurrency != 24 {
			panic(fmt.Sprintf("unexpected brace worker: %+v", cfgStatic.Workers))
		}
	}

	// 3. Missing required field error parity
	{
		input := "config_version 1\nsection worker bad\nend\n"
		docHist, _ := gogenconf.Parse(strings.NewReader(input))
		regHist, _ := gogenconf.NewStandardRegistry()
		_, errHist := binding.Resolve(ctx, docHist, regHist, nil)
		docStatic, _ := nativeconfig.Parse(strings.NewReader(input))
		_, errStatic := staticapp.LoadDocument(ctx, docStatic)
		if errHist == nil || errStatic == nil {
			panic("expected missing required field errors from both paths")
		}
		if !strings.Contains(errHist.Error(), "concurrency") || !strings.Contains(errStatic.Error(), "concurrency") {
			panic(fmt.Sprintf("expected concurrency error in both: binder=%v, static=%v", errHist, errStatic))
		}
	}

	// 4. Sensitive declarer error redaction parity
	{
		secretPayload := "SUPER_SECRET_PASSWORD_99999"
		input := "config_version 1\nsection service\n  credential fail_secret()\nend\n"

		docHist, _ := gogenconf.Parse(strings.NewReader(input))
		regHist := gogenconf.NewRegistry()
		_ = regHist.Register("fail_secret", []byte{}, func(ctx context.Context, r *gogenconf.Registry, args []gogenconf.Expr) (any, error) {
			return nil, fmt.Errorf("internal failure with secret: %s", secretPayload)
		})
		_, errHist := binding.Resolve(ctx, docHist, regHist, nil)

		docStatic, _ := nativeconfig.Parse(strings.NewReader(input))
		regStatic := nativeconfig.NewRegistry()
		_ = regStatic.Register("fail_secret", []byte{}, func(ctx context.Context, r *nativeconfig.Registry, args []nativeconfig.Expr) (any, error) {
			return nil, fmt.Errorf("internal failure with secret: %s", secretPayload)
		})
		_, errStatic := staticapp.LoadDocument(ctx, docStatic, staticapp.WithRegistry(regStatic))

		if errHist == nil || errStatic == nil {
			panic("expected sensitive errors from both paths")
		}
		if strings.Contains(errHist.Error(), secretPayload) || strings.Contains(errStatic.Error(), secretPayload) {
			panic("sensitive secret payload leaked in error message")
		}
		if !strings.Contains(errHist.Error(), "source resolution failed") || !strings.Contains(errStatic.Error(), "source resolution failed") {
			panic(fmt.Sprintf("expected redacted 'source resolution failed': binder=%v, static=%v", errHist, errStatic))
		}
	}
}
`
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte(harness), 0644); err != nil {
		t.Fatal(err)
	}

	cmd := exec.CommandContext(context.Background(), "go", "run", ".")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOWORK=off")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("differential harness execution failed: %v\n%s", err, output)
	}

	// Verify staticapp has zero dependencies on github.com/arran4/gogenconf
	depsCmd := exec.CommandContext(context.Background(), "go", "list", "-deps", "./staticapp")
	depsCmd.Dir = dir
	depsCmd.Env = append(os.Environ(), "GOWORK=off")
	depsOut, err := depsCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("go list -deps failed: %v\n%s", err, depsOut)
	}
	for _, line := range strings.Split(string(depsOut), "\n") {
		if strings.Contains(line, "github.com/arran4/gogenconf") {
			t.Fatalf("staticapp must not depend on github.com/arran4/gogenconf, found %s", line)
		}
	}
}

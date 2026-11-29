package gogenconf_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/arran4/gogenconf"
	"github.com/arran4/gogenconf/codegen"
)

func buildComposeTestGo2GentooModel(t *testing.T) *gogenconf.Model {
	t.Helper()
	src := `// gogenconf:identity go2gentoo
// gogenconf:version 1
// gogenconf:type-parser *url.URL net/url.Parse
package appcfg

import "net/url"

type PolicyRule struct {
	ID   string
	Role string
}

type Service struct {
	Enabled bool
	Port    int
	Role    string
	Tags    []string
	APIKey  string ` + "`gogenconf:\"sensitive\"`" + `
	Policy  []PolicyRule
}

type Job struct {
	Command string
	Retries int
}

type Database interface {
	DSN() string
}

type MySQL struct {
	Host string
	Port int
}

func (MySQL) DSN() string { return "mysql" }

type SQLite struct {
	Path string
}

func (SQLite) DSN() string { return "sqlite" }

type Config struct {
	Mirrors []*url.URL
	// gogenconf:alias srv
	Services map[string]Service
	Labels   map[string]string
	Jobs     []Job
	// gogenconf:impl MySQL
	// gogenconf:impl SQLite
	Database Database
}
`
	m, err := gogenconf.DiscoverGoModel(gogenconf.GoDiscoveryOptions{
		Files: map[string]string{"config.go": src},
	})
	if err != nil {
		t.Fatalf("DiscoverGoModel failed: %v", err)
	}
	return m
}

func parseDoc(t *testing.T, src, name string) *gogenconf.Document {
	t.Helper()
	doc, err := gogenconf.ParseNamed(strings.NewReader(src), name)
	if err != nil {
		t.Fatalf("ParseNamed %s failed: %v", name, err)
	}
	return doc
}

func TestComposeCallerOrderedAndPriorityLayers(t *testing.T) {
	defaultsText := `config for downloadsd version 1

section service
    host "127.0.0.1"
    port 8080
    timeout "30s"

    section storage
        driver "local"
        path "/var/lib/downloadsd"
    end
end

section network
    routes { default: "192.168.1.1", internal: "10.0.0.1" }
end
`
	sysFrag1Text := `config for downloadsd version 1

section service
    port 9090
end
`
	sysFrag2Text := `config for downloadsd version 1

section service
    section storage
        path "/mnt/storage/downloadsd"
    end
end

section network
    routes { fallback: "10.0.0.254" }
end
`
	userText := `config for downloadsd version 1

section service
    host "0.0.0.0"

    section storage
        max_size "500GB"
    end
end
`

	defDoc := parseDoc(t, defaultsText, "00-defaults.conf")
	sys1Doc := parseDoc(t, sysFrag1Text, "10-sys-port.conf")
	sys2Doc := parseDoc(t, sysFrag2Text, "20-sys-storage.conf")
	userDoc := parseDoc(t, userText, "99-user.conf")

	// 1. Caller-ordered (zero Priority/Order): compose strictly in slice order.
	callerOrdered := []gogenconf.SourceLayer{
		{Name: "defaults", Document: defDoc},
		{Name: "sys1", Document: sys1Doc},
		{Name: "sys2", Document: sys2Doc},
		{Name: "user", Document: userDoc},
	}
	effCaller, err := gogenconf.Compose(callerOrdered, gogenconf.CompositionOptions{
		ExpectedIdentity: "downloadsd",
		MaxVersion:       1,
	})
	if err != nil {
		t.Fatalf("Compose caller order failed: %v", err)
	}

	// 2. Shuffled priority-sorted layers produce identical result.
	shuffled := []gogenconf.SourceLayer{
		{Name: "user", Document: userDoc, Priority: gogenconf.PriorityUser, Order: 0},
		{Name: "sys2", Document: sys2Doc, Priority: gogenconf.PrioritySystem, Order: 2},
		{Name: "defaults", Document: defDoc, Priority: gogenconf.PriorityDefault, Order: 0},
		{Name: "sys1", Document: sys1Doc, Priority: gogenconf.PrioritySystem, Order: 1},
	}
	effective, err := gogenconf.Compose(shuffled, gogenconf.CompositionOptions{
		ExpectedIdentity: "downloadsd",
		MaxVersion:       1,
	})
	if err != nil {
		t.Fatalf("Compose failed: %v", err)
	}
	if gogenconf.Format(effCaller) != gogenconf.Format(effective) {
		t.Fatalf("caller order vs priority order mismatch:\n%s\nvs\n%s", gogenconf.Format(effCaller), gogenconf.Format(effective))
	}

	hostExpr := effective.PathValue("service", "host")
	if lit, ok := hostExpr.(gogenconf.Literal); !ok || lit.Value != "0.0.0.0" {
		t.Errorf("host = %v; want 0.0.0.0", hostExpr)
	}
	if span := gogenconf.SpanOf(hostExpr); span.Source != "99-user.conf" {
		t.Errorf("host provenance = %q; want 99-user.conf", span.Source)
	}
	portExpr := effective.PathValue("service", "port")
	if lit, ok := portExpr.(gogenconf.Literal); !ok || lit.Value != "9090" {
		t.Errorf("port = %v; want 9090", portExpr)
	}
	if span := gogenconf.SpanOf(portExpr); span.Source != "10-sys-port.conf" {
		t.Errorf("port provenance = %q; want 10-sys-port.conf", span.Source)
	}
	// Source docs remain unmutated.
	if lit, ok := defDoc.PathValue("service", "host").(gogenconf.Literal); !ok || lit.Value != "127.0.0.1" {
		t.Fatalf("defaults document mutated: got %v", lit)
	}

	// Single-layer composition succeeds without requiring system/user layers.
	single, err := gogenconf.Compose([]gogenconf.SourceLayer{{Name: "only", Document: defDoc}}, gogenconf.CompositionOptions{})
	if err != nil {
		t.Fatalf("single-layer compose failed: %v", err)
	}
	if lit, ok := single.PathValue("service", "port").(gogenconf.Literal); !ok || lit.Value != "8080" {
		t.Fatalf("single-layer port = %v; want 8080", lit)
	}
}

func TestComposeSameLayerWarningsVsCrossLayerSilence(t *testing.T) {
	model := buildComposeTestGo2GentooModel(t)

	sameLayerDoc := parseDoc(t, `config for go2gentoo version 1

services web enabled true
services web port 8080
services {
    web {
        port 9090
    }
}
services web api_key "super-secret-1"
services web api_key "super-secret-2"
`, "user.conf")

	otherLayerDoc := parseDoc(t, `config for go2gentoo version 1

services web enabled false
services api port 3000
`, "override.conf")

	var diags []gogenconf.Diagnostic
	res, err := gogenconf.ComposeModel(model, []gogenconf.SourceLayer{
		{Name: "user", Layer: "user", Document: sameLayerDoc},
		{Name: "override", Layer: "override", Document: otherLayerDoc},
	}, gogenconf.CompositionOptions{
		Diagnostics: &diags,
	})
	if err != nil {
		t.Fatalf("ComposeModel failed: %v", err)
	}

	// Only same-layer complete overwrites (services.web.port and services.web.api_key) warn;
	// cross-layer override (services.web.enabled) and complementary entries (services.api) must NOT warn.
	if len(diags) != 2 {
		t.Fatalf("expected 2 same-layer overwrite diagnostics, got %d: %+v", len(diags), diags)
	}
	if diags[0].Code != gogenconf.CodeSameLayerOverwrite || diags[0].Path != "services.web.port" || diags[0].Layer != "user" {
		t.Errorf("unexpected diagnostic 0: %+v", diags[0])
	}
	if len(diags[0].SupersededSpans) != 1 || diags[0].SupersededSpans[0].Line != 4 {
		t.Errorf("expected superseded span at line 4, got %+v", diags[0].SupersededSpans)
	}
	if diags[1].Path != "services.web.api_key" {
		t.Errorf("expected diagnostic 1 for api_key, got %+v", diags[1])
	}
	if strings.Contains(diags[1].Message, "super-secret") {
		t.Fatalf("diagnostic leaked sensitive secret value: %s", diags[1].Message)
	}
	if res.Value.PathValue("services", "web", "enabled").Scalar.(gogenconf.Literal).Value != "false" {
		t.Fatalf("expected cross-layer enabled override to win")
	}
}

func TestComposeModelFieldFirstEquivalenceMapsAndSlices(t *testing.T) {
	model := buildComposeTestGo2GentooModel(t)

	// Whitespace paths + alias 'srv' + slice replacement + bare empty slice clear.
	base := parseDoc(t, `config for go2gentoo version 1

srv web enabled true
services {
    web {
        port 8080
        role frontend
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
}
`, "base.conf")

	overlay := parseDoc(t, `config for go2gentoo version 1

mirrors {
    https://c.example.test/
}
labels {
    region ap-southeast
}
`, "overlay.conf")

	res, err := gogenconf.ComposeModel(model, []gogenconf.SourceLayer{
		{Name: "base", Document: base},
		{Name: "overlay", Document: overlay},
	}, gogenconf.CompositionOptions{})
	if err != nil {
		t.Fatalf("ComposeModel failed: %v", err)
	}

	// Struct/map merge retains omitted fields and complementary map keys.
	if res.Value.PathValue("services", "web", "enabled").Scalar.(gogenconf.Literal).Value != "true" {
		t.Errorf("expected alias srv.web.enabled=true")
	}
	if res.Value.PathValue("services", "web", "port").Scalar.(gogenconf.Literal).Value != "8080" {
		t.Errorf("expected web.port=8080")
	}
	if res.Value.PathValue("labels", "env").Scalar.(gogenconf.Literal).Value != "prod" {
		t.Errorf("expected labels.env inherited")
	}
	if res.Value.PathValue("labels", "region").Scalar.(gogenconf.Literal).Value != "ap-southeast" {
		t.Errorf("expected labels.region added")
	}

	// Slice replaces entire inherited contents (mirrors has ONLY c.example.test).
	mirrors := res.Value.PathValue("mirrors")
	if len(mirrors.Elements) != 1 || mirrors.Elements[0].Scalar.(gogenconf.Literal).Value != "https://c.example.test/" {
		t.Fatalf("expected slice replacement with 1 element, got %+v", mirrors.Elements)
	}

	// Bare empty slice clears inherited slice cleanly.
	clearMirrors := parseDoc(t, `config for go2gentoo version 1
mirrors {}
`, "clear.conf")
	resCleared, err := gogenconf.ComposeModel(model, []gogenconf.SourceLayer{
		{Name: "base", Document: base},
		{Name: "clear", Document: clearMirrors},
	}, gogenconf.CompositionOptions{})
	if err != nil {
		t.Fatalf("empty slice clear failed: %v", err)
	}
	if len(resCleared.Value.PathValue("mirrors").Elements) != 0 {
		t.Fatalf("expected mirrors to be cleared, got %d items", len(resCleared.Value.PathValue("mirrors").Elements))
	}

	// Bare empty map is INVALID, whereas explicit labels[=] {} clears it.
	bareEmptyMap := parseDoc(t, `config for go2gentoo version 1
labels {}
`, "bad-empty-map.conf")
	if _, err := gogenconf.ComposeModel(model, []gogenconf.SourceLayer{
		{Name: "base", Document: base},
		{Name: "bad", Document: bareEmptyMap},
	}, gogenconf.CompositionOptions{}); err == nil || !strings.Contains(err.Error(), "bare empty map") {
		t.Fatalf("expected bare empty map rejection, got %v", err)
	}

	replaceEmptyMap := parseDoc(t, `config for go2gentoo version 1
labels[=] {}
`, "clear-map.conf")
	resMapCleared, err := gogenconf.ComposeModel(model, []gogenconf.SourceLayer{
		{Name: "base", Document: base},
		{Name: "clear-map", Document: replaceEmptyMap},
	}, gogenconf.CompositionOptions{})
	if err != nil {
		t.Fatalf("labels[=] {} failed: %v", err)
	}
	if len(resMapCleared.Value.PathValue("labels").Entries) != 0 {
		t.Fatalf("expected labels[=] {} to empty map")
	}
}

func TestComposeModelOperatorsGuardsPredicatesAndAtomicity(t *testing.T) {
	model := buildComposeTestGo2GentooModel(t)

	base := parseDoc(t, `config for go2gentoo version 1

services {
    web {
        enabled true
        port 8080
        role frontend
        policy {
            {
                id "1"
                role frontend
            }
            {
                id "2"
                role backend
            }
        }
    }
    api {
        enabled true
        port 8081
        role backend
        policy {
            {
                id "1"
                role backend
            }
        }
    }
    legacy {
        enabled false
        port 7000
        role deprecated
    }
}

mirrors {
    https://a.example.test/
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
`, "base.conf")

	patch := parseDoc(t, `config for go2gentoo version 1

services web[~] {
    enabled false
}

services web port[=] 9090

services newservice[+] {
    enabled true
    role worker
}

services[?role="backend"][~*] {
    enabled false
}

mirrors[+] https://c.example.test/

jobs[+] {
    command verify
    retries 2
}

jobs[?command="sync"][~] {
    retries 5
}

services legacy[-]

services nonexistent[-*]
`, "patch.conf")

	res, err := gogenconf.ComposeModel(model, []gogenconf.SourceLayer{
		{Name: "base", Document: base},
		{Name: "patch", Document: patch},
	}, gogenconf.CompositionOptions{})
	if err != nil {
		t.Fatalf("ComposeModel patch failed: %v", err)
	}

	if res.Value.PathValue("services", "web", "enabled").Scalar.(gogenconf.Literal).Value != "false" {
		t.Errorf("web.enabled != false")
	}
	if res.Value.PathValue("services", "web", "port").Scalar.(gogenconf.Literal).Value != "9090" {
		t.Errorf("web.port != 9090")
	}
	if res.Value.PathValue("services", "newservice", "role").Scalar.(gogenconf.Literal).Value != "worker" {
		t.Errorf("newservice.role != worker")
	}
	if res.Value.PathValue("services", "api", "enabled").Scalar.(gogenconf.Literal).Value != "false" {
		t.Errorf("api.enabled != false")
	}
	if res.Value.PathValue("services", "legacy") != nil {
		t.Errorf("legacy should have been deleted")
	}
	if len(res.Value.PathValue("mirrors").Elements) != 2 {
		t.Errorf("mirrors count = %d; want 2", len(res.Value.PathValue("mirrors").Elements))
	}
	jobs := res.Value.PathValue("jobs").Elements
	if len(jobs) != 3 || jobs[0].PathValue("retries").Scalar.(gogenconf.Literal).Value != "5" {
		t.Errorf("jobs update/insert mismatch: %+v", jobs)
	}

	// Keyed guard Q7: present+true succeeds, present+false FAILS without overwriting, absent+guard REJECTED.
	guardOK := parseDoc(t, `config for go2gentoo version 1
services web[?role="frontend"][+~] {
    enabled false
}
`, "guard-ok.conf")
	resGuardOK, err := gogenconf.ComposeModel(model, []gogenconf.SourceLayer{
		{Name: "base", Document: base},
		{Name: "guard-ok", Document: guardOK},
	}, gogenconf.CompositionOptions{})
	if err != nil || resGuardOK.Value.PathValue("services", "web", "enabled").Scalar.(gogenconf.Literal).Value != "false" {
		t.Fatalf("keyed guard true failed: %v", err)
	}

	guardConflict := parseDoc(t, `config for go2gentoo version 1
services web[?role="backend"][+~] {
    enabled false
}
`, "guard-fail.conf")
	if _, err := gogenconf.ComposeModel(model, []gogenconf.SourceLayer{
		{Name: "base", Document: base},
		{Name: "guard-fail", Document: guardConflict},
	}, gogenconf.CompositionOptions{}); err == nil || !strings.Contains(err.Error(), "guard") {
		t.Fatalf("expected keyed guard conflict error, got %v", err)
	}

	guardAbsent := parseDoc(t, `config for go2gentoo version 1
services missing[?role="frontend"][+~] {
    enabled false
}
`, "guard-absent.conf")
	if _, err := gogenconf.ComposeModel(model, []gogenconf.SourceLayer{
		{Name: "base", Document: base},
		{Name: "guard-absent", Document: guardAbsent},
	}, gogenconf.CompositionOptions{}); err == nil {
		t.Fatalf("expected conservative rejection for absent guarded upsert")
	}

	// Correlated nested predicate: web has id="1" on role="frontend" and id="2" on role="backend";
	// must NOT satisfy policy[?id="1"].role="backend" across different elements! Only api matches!
	correlated := parseDoc(t, `config for go2gentoo version 1
services[?policy[?id="1"].role="backend"][~] {
    port 9999
}
`, "correlated.conf")
	resCorr, err := gogenconf.ComposeModel(model, []gogenconf.SourceLayer{
		{Name: "base", Document: base},
		{Name: "correlated", Document: correlated},
	}, gogenconf.CompositionOptions{})
	if err != nil {
		t.Fatalf("correlated nested predicate failed: %v", err)
	}
	if resCorr.Value.PathValue("services", "web", "port").Scalar.(gogenconf.Literal).Value != "8080" {
		t.Errorf("web should not have matched cross-element policy predicate")
	}
	if resCorr.Value.PathValue("services", "api", "port").Scalar.(gogenconf.Literal).Value != "9999" {
		t.Errorf("api should have matched correlated policy predicate")
	}

	// SelfValuePredicate [?=value] fails on custom parsed type *url.URL.
	customEq := parseDoc(t, `config for go2gentoo version 1
mirrors[?="https://a.example.test/"][-]
`, "custom-eq.conf")
	if _, err := gogenconf.ComposeModel(model, []gogenconf.SourceLayer{
		{Name: "base", Document: base},
		{Name: "custom-eq", Document: customEq},
	}, gogenconf.CompositionOptions{}); err == nil || !strings.Contains(err.Error(), "custom/non-primitive") {
		t.Fatalf("expected custom self-value equality rejection, got %v", err)
	}

	// Batch insertion rejected for [+].
	batchInsert := parseDoc(t, `config for go2gentoo version 1
mirrors[+] [ "https://b.example.test/", "https://c.example.test/" ]
`, "batch.conf")
	if _, err := gogenconf.ComposeModel(model, []gogenconf.SourceLayer{
		{Name: "base", Document: base},
		{Name: "batch", Document: batchInsert},
	}, gogenconf.CompositionOptions{}); err == nil || !strings.Contains(err.Error(), "batch insertion") {
		t.Fatalf("expected batch insertion rejection, got %v", err)
	}

	// Strict target failure when 0 matches.
	strictMiss := parseDoc(t, `config for go2gentoo version 1
jobs[?command="doesnotexist"][~] {
    retries 9
}
`, "strict-miss.conf")
	if _, err := gogenconf.ComposeModel(model, []gogenconf.SourceLayer{
		{Name: "base", Document: base},
		{Name: "miss", Document: strictMiss},
	}, gogenconf.CompositionOptions{}); err == nil {
		t.Fatalf("expected strict 1-target error on 0 matches")
	}
}

func TestComposeModelInterfacesAndRefinements(t *testing.T) {
	model := buildComposeTestGo2GentooModel(t)

	mysqlBase := parseDoc(t, `config for go2gentoo version 1
MySQL:database {
    host localhost
    port 3306
}
`, "base.conf")

	mysqlNested := parseDoc(t, `config for go2gentoo version 1
MySQL:database host db.example.test
`, "nested.conf")

	res, err := gogenconf.ComposeModel(model, []gogenconf.SourceLayer{
		{Name: "base", Document: mysqlBase},
		{Name: "nested", Document: mysqlNested},
	}, gogenconf.CompositionOptions{})
	if err != nil {
		t.Fatalf("nested interface update failed: %v", err)
	}
	if res.Value.PathValue("database").ConcreteType != "MySQL" || res.Value.PathValue("database", "host").Scalar.(gogenconf.Literal).Value != "db.example.test" {
		t.Fatalf("unexpected mysql nested result: %+v", res.Value.PathValue("database"))
	}

	// Whole-interface replacement switches implementation & discards old MySQL fields.
	sqliteSwitch := parseDoc(t, `config for go2gentoo version 1
SQLite:database[=] {
    path ./database.db
}
`, "switch.conf")
	resSwitched, err := gogenconf.ComposeModel(model, []gogenconf.SourceLayer{
		{Name: "base", Document: mysqlBase},
		{Name: "switch", Document: sqliteSwitch},
	}, gogenconf.CompositionOptions{})
	if err != nil {
		t.Fatalf("whole-interface replacement failed: %v", err)
	}
	dbVal := resSwitched.Value.PathValue("database")
	if dbVal.ConcreteType != "SQLite" || dbVal.PathValue("path").Scalar.(gogenconf.Literal).Value != "./database.db" {
		t.Fatalf("expected switched SQLite state, got %+v", dbVal)
	}
	if dbVal.Fields["host"] != nil || dbVal.Fields["port"] != nil {
		t.Fatalf("replaced MySQL fields must be discarded, got %+v", dbVal.Fields)
	}

	// Reject bare incompatible switch, missing qualifier, and nonexistent concrete field.
	badCases := []struct {
		name string
		src  string
	}{
		{"incompatible partial switch", `config for go2gentoo version 1
SQLite:database path ./db.sqlite
`},
		{"missing concrete qualifier on nested access", `config for go2gentoo version 1
database host db2.example.test
`},
		{"nonexistent concrete field", `config for go2gentoo version 1
MySQL:database path ./wrong.db
`},
	}
	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			badDoc := parseDoc(t, tc.src, tc.name+".conf")
			if _, err := gogenconf.ComposeModel(model, []gogenconf.SourceLayer{
				{Name: "base", Document: mysqlBase},
				{Name: "bad", Document: badDoc},
			}, gogenconf.CompositionOptions{}); err == nil {
				t.Fatalf("expected error for %s, got nil", tc.name)
			}
		})
	}
}

func TestComposeCanonicalDocumentASTOperations(t *testing.T) {
	base := parseDoc(t, `config for go2gentoo version 1

project {
    lxa {
        module_path github.com/arran4/lxa
        build {
            target ./cmd/lxa
            cgo false
        }
    }
    runner {
        module_path github.com/arran4/runner
    }
}
`, "base.conf")

	override := parseDoc(t, `config for go2gentoo version 1

project lxa[~] {
    build[~] {
        target[=] ./cmd/lxa-v2
    }
}

project runner[-]

project worker[+] {
    module_path github.com/arran4/worker
}
`, "override.conf")

	eff, err := gogenconf.Compose([]gogenconf.SourceLayer{
		{Name: "base", Document: base},
		{Name: "override", Document: override},
	}, gogenconf.CompositionOptions{ExpectedIdentity: "go2gentoo", MaxVersion: 1})
	if err != nil {
		t.Fatalf("Compose failed: %v", err)
	}
	if lit, ok := eff.PathValue("project", "lxa", "build", "target").(gogenconf.Literal); !ok || lit.Value != "./cmd/lxa-v2" {
		t.Errorf("build.target = %v; want ./cmd/lxa-v2", eff.PathValue("project", "lxa", "build", "target"))
	}
	if lit, ok := eff.PathValue("project", "lxa", "build", "cgo").(gogenconf.Literal); !ok || lit.Value != "false" {
		t.Errorf("build.cgo = %v; want false", eff.PathValue("project", "lxa", "build", "cgo"))
	}
	if eff.SectionPath("project", "runner") != nil {
		t.Errorf("project runner should be deleted")
	}
	if eff.SectionPath("project", "worker") == nil {
		t.Errorf("project worker should be inserted")
	}
}

func TestGeneratedRuntimeComposeZeroGogenconfDependency(t *testing.T) {
	dir := t.TempDir()
	files, err := codegen.GenerateRuntime(codegen.RuntimeOptions{
		Package: "appcfg",
		Capabilities: []codegen.Capability{
			codegen.CapabilityDocument,
			codegen.CapabilityExpr,
			codegen.CapabilityParser,
			codegen.CapabilityFormatter,
			codegen.CapabilityCompose,
		},
	})
	if err != nil {
		t.Fatalf("GenerateRuntime failed: %v", err)
	}
	if err := files.WriteToDir(dir); err != nil {
		t.Fatalf("WriteToDir failed: %v", err)
	}
	goMod := "module example.com/runtimecomposetest\n\ngo 1.25.0\n"
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte(goMod), 0644); err != nil {
		t.Fatal(err)
	}
	testSrc := `package appcfg_test

import (
	"strings"
	"testing"

	"example.com/runtimecomposetest"
)

func TestRuntimeComposeStandalone(t *testing.T) {
	d1, err := appcfg.ParseNamed(strings.NewReader("config for demo version 1\nsection svc\n    port 8080\nend\n"), "a.conf")
	if err != nil {
		t.Fatal(err)
	}
	d2, err := appcfg.ParseNamed(strings.NewReader("config for demo version 1\nsection svc\n    port 9090\nend\n"), "b.conf")
	if err != nil {
		t.Fatal(err)
	}
	eff, err := appcfg.Compose([]appcfg.SourceLayer{
		{Name: "a", Document: d1},
		{Name: "b", Document: d2},
	}, appcfg.CompositionOptions{ExpectedIdentity: "demo", MaxVersion: 1})
	if err != nil {
		t.Fatal(err)
	}
	if lit, ok := eff.PathValue("svc", "port").(appcfg.Literal); !ok || lit.Value != "9090" {
		t.Fatalf("got port %v", lit)
	}
}
`
	if err := os.WriteFile(filepath.Join(dir, "compose_standalone_test.go"), []byte(testSrc), 0644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("go", "test", "-count=1", "./...")
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("standalone runtime compose test failed: %v\n%s", err, out)
	}
}

func TestComposeModelAtomicityAndComplexPredicates(t *testing.T) {
	model := buildComposeTestGo2GentooModel(t)

	base := parseDoc(t, `config for go2gentoo version 1

services {
    web {
        enabled true
        port 8080
        role frontend
    }
    api {
        enabled true
        port 8081
        role backend
    }
    worker {
        enabled false
        port 8082
        role worker
    }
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
`, "base.conf")

	complexPreds := parseDoc(t, `config for go2gentoo version 1

services[?role="backend"][?enabled="true"][~*] {
    port 8443
}

services[?or[?role="frontend"][?role="worker"]][~*] {
    enabled true
}

services[?![?role="backend"]][~*] {
    port 9000
}

jobs[?command="cleanup"][-]
`, "complex.conf")

	res, err := gogenconf.ComposeModel(model, []gogenconf.SourceLayer{
		{Name: "base", Document: base},
		{Name: "complex", Document: complexPreds},
	}, gogenconf.CompositionOptions{})
	if err != nil {
		t.Fatalf("ComposeModel complex predicates failed: %v", err)
	}
	if res.Value.PathValue("services", "api", "port").Scalar.(gogenconf.Literal).Value != "8443" {
		t.Errorf("expected adjacent AND to set api.port=8443")
	}
	if res.Value.PathValue("services", "worker", "enabled").Scalar.(gogenconf.Literal).Value != "true" {
		t.Errorf("expected OR predicate to set worker.enabled=true")
	}
	if res.Value.PathValue("services", "worker", "port").Scalar.(gogenconf.Literal).Value != "9000" {
		t.Errorf("expected NOT predicate to set worker.port=9000")
	}
	if len(res.Value.PathValue("jobs").Elements) != 1 || res.Value.PathValue("jobs").Elements[0].PathValue("command").Scalar.(gogenconf.Literal).Value != "sync" {
		t.Errorf("expected cleanup job deleted, leaving only sync")
	}

	// Atomicity + ComposeDetailed same-layer overwrite warning on document-level AST.
	dupDoc := parseDoc(t, `config for go2gentoo version 1
services web port 8080
services web port 9090
`, "same.conf")
	var astDiags []gogenconf.Diagnostic
	astRes, err := gogenconf.ComposeDetailed([]gogenconf.SourceLayer{
		{Name: "same", Document: dupDoc},
	}, gogenconf.CompositionOptions{Diagnostics: &astDiags})
	if err != nil {
		t.Fatalf("ComposeDetailed failed: %v", err)
	}
	if len(astDiags) != 1 || astDiags[0].Code != gogenconf.CodeSameLayerOverwrite {
		t.Fatalf("expected 1 same_layer_overwrite AST diagnostic, got %+v", astDiags)
	}
	if lit, ok := astRes.Document.PathValue("services", "web", "port").(gogenconf.Literal); !ok || lit.Value != "9090" {
		t.Fatalf("expected 9090 in AST result, got %v", lit)
	}

	// Atomicity rollback on multi-statement failing patch: base remains untouched.
	failingPatch := parseDoc(t, `config for go2gentoo version 1
services web port 7777
services[?role="backend"][~*] {
    port not_an_int
}
`, "fail.conf")
	if _, err := gogenconf.ComposeModel(model, []gogenconf.SourceLayer{
		{Name: "base", Document: base},
		{Name: "fail", Document: failingPatch},
	}, gogenconf.CompositionOptions{}); err == nil {
		t.Fatalf("expected invalid integer port error")
	}
	if base.PathValue("services", "web", "port").(gogenconf.Literal).Value != "8080" {
		t.Fatalf("base document was mutated on failed composition")
	}
}

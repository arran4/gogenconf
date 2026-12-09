package gogenconf_test

import (
	"reflect"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/arran4/gogenconf"
)

func TestDiscoverGoModelComprehensiveGo2GentooShaped(t *testing.T) {
	src := `// Package appcfg configures go2gentoo-shaped services.
// gogenconf:identity go2gentoo
// gogenconf:version 1
// gogenconf:type-parser *url.URL net/url.Parse
// gogenconf:type-formatter *url.URL FormatURL
package appcfg

import (
	"fmt"
	"net/url"
	"time"
)

type Port uint16

func ParsePort(s string) (Port, error) {
	return 8080, nil
}

func FormatURL(u *url.URL) string {
	if u == nil {
		return ""
	}
	return u.String()
}

type Database interface {
	DSN() string
}

type MySQL struct {
	// gogenconf:default "localhost"
	Host string
	// gogenconf:default 3306
	Port int
	// gogenconf:sensitive
	// gogenconf:env MYSQL_PASS
	Password string
}

func (m *MySQL) DSN() string { return fmt.Sprintf("%s:%d", m.Host, m.Port) }

type SQLite struct {
	// gogenconf:required
	Path string
}

func (s SQLite) DSN() string { return s.Path }

func NewDefaultJob() Job {
	return Job{Retries: 3}
}

// gogenconf:initializer NewDefaultJob
type Job struct {
	Command string
	Retries int
}

type Service struct {
	Enabled bool
	Port    int
	Role    string
	MaxConnections int
	APIKey         string ` + "`gogenconf:\"sensitive,env=SERVICE_API_KEY\"`" + `
	ignoredField   string
	Hidden         string ` + "`gogenconf:\"-\"`" + `
}

// Config is the root configuration contract.
// gogenconf:root
type Config struct {
	// Upstream package mirror URLs.
	// gogenconf:parser net/url.Parse
	// gogenconf:example "https://a.example.test/"
	Mirrors []*url.URL

	// Secondary homepage reusing package type-parser.
	Homepage *url.URL

	// Service definitions keyed by name.
	// gogenconf:alias srv
	Services map[string]Service

	// Anonymous ordered job list.
	Jobs []Job

	// Optional retry limit distinguishing omitted from zero.
	MaxRetries *int

	// Sync timeout duration.
	Timeout time.Duration

	// Primary database backend.
	// gogenconf:impl MySQL
	// gogenconf:impl SQLite
	Database Database

	// Custom typed map keys.
	// gogenconf:key-parser ParsePort
	PortBindings map[Port]string
}
`

	m, err := gogenconf.DiscoverGoModel(gogenconf.GoDiscoveryOptions{
		Files: map[string]string{"config.go": src},
	})
	if err != nil {
		t.Fatalf("DiscoverGoModel failed: %v", err)
	}

	if m.Identity != "go2gentoo" || m.Version != 1 {
		t.Fatalf("unexpected model identity/version: %q v%d", m.Identity, m.Version)
	}
	if m.Package != "appcfg" {
		t.Fatalf("expected package appcfg, got %q", m.Package)
	}
	if m.Root == nil || m.Root.Kind != gogenconf.KindStruct || m.Root.GoName != "Config" {
		t.Fatalf("unexpected Root: %+v", m.Root)
	}

	// Verify snake_case conversion & alias lookup.
	services := m.Root.LookupField("services")
	if services == nil || services.GoName != "Services" {
		t.Fatalf("expected services field, got %+v", services)
	}
	if m.Root.LookupField("srv") != services {
		t.Fatalf("expected LookupField(\"srv\") alias to resolve to services")
	}
	if services.Type.Kind != gogenconf.KindMap || services.Type.KeyType.GoType != "string" || services.Type.ElemType.Kind != gogenconf.KindStruct {
		t.Fatalf("expected services map[string]struct, got %+v", services.Type)
	}
	if maxConn := services.Type.ElemType.LookupField("max_connections"); maxConn == nil || maxConn.GoName != "MaxConnections" {
		t.Fatalf("expected snake_case field max_connections, got %+v", maxConn)
	}
	if apiKey := services.Type.ElemType.LookupField("api_key"); apiKey == nil || !apiKey.Sensitive || apiKey.Environment != "SERVICE_API_KEY" {
		t.Fatalf("expected api_key sensitive/env metadata, got %+v", apiKey)
	}
	if services.Type.ElemType.LookupField("hidden") != nil || services.Type.ElemType.LookupField("ignored_field") != nil {
		t.Fatalf("unexported or gogenconf:\"-\" fields must be excluded")
	}

	// Mirrors: field-level parser overrides type-level parser.
	mirrors := m.Root.LookupField("mirrors")
	if mirrors == nil || mirrors.Type.Kind != gogenconf.KindSlice || mirrors.Type.ElemType.GoType != "*url.URL" {
		t.Fatalf("unexpected mirrors field: %+v", mirrors)
	}
	effMirrorParser := m.EffectiveParser(mirrors, mirrors.Type.ElemType)
	if effMirrorParser == nil || effMirrorParser != mirrors.Parser || effMirrorParser.FuncName != "Parse" || !effMirrorParser.ReturnsError {
		t.Fatalf("expected field-level net/url.Parse parser, got %+v", effMirrorParser)
	}
	if len(mirrors.Examples) != 1 {
		t.Fatalf("expected 1 example on mirrors, got %d", len(mirrors.Examples))
	}

	// Homepage: falls back to type-level parser & formatter.
	homepage := m.Root.LookupField("homepage")
	if homepage == nil || homepage.Type.Kind != gogenconf.KindScalar || homepage.Type.GoType != "*url.URL" {
		t.Fatalf("unexpected homepage field: %+v", homepage)
	}
	effHomepageParser := m.EffectiveParser(homepage, homepage.Type)
	if effHomepageParser == nil || effHomepageParser.ImportPath != "net/url" || effHomepageParser.FuncName != "Parse" {
		t.Fatalf("expected type-level *url.URL parser on homepage, got %+v", effHomepageParser)
	}
	effHomepageFmt := m.EffectiveFormatter(homepage, homepage.Type)
	if effHomepageFmt == nil || effHomepageFmt.FuncName != "FormatURL" || effHomepageFmt.ReturnsError {
		t.Fatalf("expected type-level FormatURL formatter, got %+v", effHomepageFmt)
	}

	// Jobs: slice of struct with initializer.
	jobs := m.Root.LookupField("jobs")
	if jobs == nil || jobs.Type.Kind != gogenconf.KindSlice || jobs.Type.ElemType.Kind != gogenconf.KindStruct {
		t.Fatalf("unexpected jobs field: %+v", jobs)
	}
	effJobInit := m.EffectiveInitializer(jobs, jobs.Type.ElemType)
	if effJobInit == nil || effJobInit.FuncName != "NewDefaultJob" || effJobInit.ReturnsError {
		t.Fatalf("expected NewDefaultJob initializer on Job, got %+v", effJobInit)
	}

	// MaxRetries: pointer to scalar int.
	maxRetries := m.Root.LookupField("max_retries")
	if maxRetries == nil || maxRetries.Type.Kind != gogenconf.KindPointer || maxRetries.Type.ElemType.GoType != "int" {
		t.Fatalf("unexpected max_retries field: %+v", maxRetries)
	}

	// Timeout: stdlib time.Duration builtin scalar.
	timeout := m.Root.LookupField("timeout")
	if timeout == nil || timeout.Type.Kind != gogenconf.KindScalar || timeout.Type.GoType != "time.Duration" {
		t.Fatalf("unexpected timeout field: %+v", timeout)
	}

	// Database interface with MySQL (pointer receiver) & SQLite (value receiver).
	db := m.Root.LookupField("database")
	if db == nil || db.Type.Kind != gogenconf.KindInterface || len(db.Type.Implementations) != 2 {
		t.Fatalf("unexpected database interface field: %+v", db)
	}
	mysql := db.Type.LookupImpl("MySQL")
	if mysql == nil || mysql.GoType != "*MySQL" || mysql.Type.LookupField("password") == nil || !mysql.Type.LookupField("password").Sensitive {
		t.Fatalf("unexpected MySQL impl: %+v", mysql)
	}
	sqlite := db.Type.LookupImpl("SQLite")
	if sqlite == nil || sqlite.GoType != "SQLite" || !sqlite.Type.LookupField("path").Required {
		t.Fatalf("unexpected SQLite impl: %+v", sqlite)
	}

	// PortBindings: custom typed map key with key-parser.
	pb := m.Root.LookupField("port_bindings")
	if pb == nil || pb.Type.Kind != gogenconf.KindMap || pb.Type.KeyType.GoType != "Port" || pb.KeyParser == nil || pb.KeyParser.FuncName != "ParsePort" {
		t.Fatalf("unexpected port_bindings map: %+v", pb)
	}
}

func TestDiscoverGoModelRejectsUnregisteredExternalTypes(t *testing.T) {
	cases := []struct {
		name string
		src  string
	}{
		{
			name: "unregistered *url.URL slice",
			src: `package cfg
import "net/url"
type Config struct {
	Mirrors []*url.URL
}
`,
		},
		{
			name: "unregistered *regexp.Regexp field",
			src: `package cfg
import "regexp"
type Config struct {
	Pattern *regexp.Regexp
}
`,
		},
		{
			name: "unregistered time.Time field",
			src: `package cfg
import "time"
type Config struct {
	CreatedAt time.Time
}
`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := gogenconf.DiscoverGoModel(gogenconf.GoDiscoveryOptions{
				Files: map[string]string{"config.go": tc.src},
			})
			if err == nil {
				t.Fatalf("expected error for %s, got nil", tc.name)
			}
			if !strings.Contains(err.Error(), "requires an explicit registered parser") {
				t.Fatalf("unexpected error for %s: %v", tc.name, err)
			}
		})
	}
}

func TestDiscoverGoModelFieldParserPrecedenceOverTypeParser(t *testing.T) {
	src := `// gogenconf:type-parser CustomID ParseGlobalID
package cfg

type CustomID string

func ParseGlobalID(s string) CustomID { return CustomID("global:" + s) }
func ParseFieldID(s string) (CustomID, error) { return CustomID("field:" + s), nil }

type Config struct {
	Global CustomID
	// gogenconf:parser ParseFieldID
	Override CustomID
}
`
	m, err := gogenconf.DiscoverGoModel(gogenconf.GoDiscoveryOptions{
		Files: map[string]string{"config.go": src},
	})
	if err != nil {
		t.Fatalf("DiscoverGoModel failed: %v", err)
	}

	globalF := m.Root.LookupField("global")
	overrideF := m.Root.LookupField("override")
	if p := m.EffectiveParser(globalF, globalF.Type); p == nil || p.FuncName != "ParseGlobalID" {
		t.Fatalf("expected global field to inherit ParseGlobalID, got %+v", p)
	}
	if p := m.EffectiveParser(overrideF, overrideF.Type); p == nil || p.FuncName != "ParseFieldID" {
		t.Fatalf("expected override field to prefer field-level ParseFieldID, got %+v", p)
	}
}

func TestDiscoverGoModelValidationErrors(t *testing.T) {
	cases := []struct {
		name   string
		src    string
		errSub string
	}{
		{
			name: "invalid parser parameter type",
			src: `package cfg
func BadParser(n int) string { return "" }
type Config struct {
	// gogenconf:parser BadParser
	Name string
}
`,
			errSub: "must accept a single string argument",
		},
		{
			name: "invalid parser return type mismatch",
			src: `package cfg
func WrongRet(s string) int { return 0 }
type Config struct {
	// gogenconf:parser WrongRet
	Name string
}
`,
			errSub: "not assignable",
		},
		{
			name: "invalid parser second return not error",
			src: `package cfg
func WrongErr(s string) (string, int) { return s, 0 }
type Config struct {
	// gogenconf:parser WrongErr
	Name string
}
`,
			errSub: "second return value must be error",
		},
		{
			name: "unknown parser function",
			src: `package cfg
type Config struct {
	// gogenconf:parser MissingFunc
	Name string
}
`,
			errSub: "not found",
		},
		{
			name: "invalid formatter signature",
			src: `package cfg
func BadFmt(x string) int { return 1 }
type Config struct {
	// gogenconf:formatter BadFmt
	Name string
}
`,
			errSub: "first return value must be string",
		},
		{
			name: "invalid initializer signature",
			src: `package cfg
func BadInit(x string) string { return x }
type Config struct {
	// gogenconf:initializer BadInit
	Name string
}
`,
			errSub: "must take zero parameters",
		},
		{
			name: "non-implementing interface candidate",
			src: `package cfg
type Backend interface { Run() }
type Valid struct{}
func (Valid) Run() {}
type Invalid struct{}
type Config struct {
	// gogenconf:impl Valid
	// gogenconf:impl Invalid
	Backend Backend
}
`,
			errSub: "does not implement interface Backend",
		},
		{
			name: "interface without registered implementations",
			src: `package cfg
type Backend interface { Run() }
type Config struct {
	Backend Backend
}
`,
			errSub: "requires at least one registered concrete implementation",
		},
		{
			name: "unknown directive",
			src: `package cfg
type Config struct {
	// gogenconf:nonexistent_directive foo
	Name string
}
`,
			errSub: "unknown field directive gogenconf:nonexistent_directive",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := gogenconf.DiscoverGoModel(gogenconf.GoDiscoveryOptions{
				Files: map[string]string{"config.go": tc.src},
			})
			if err == nil {
				t.Fatalf("expected error for %s, got nil", tc.name)
			}
			if !strings.Contains(err.Error(), tc.errSub) {
				t.Fatalf("expected error containing %q for %s, got %v", tc.errSub, tc.name, err)
			}
		})
	}
}

func TestDiscoverGoModelDeterminismAndFS(t *testing.T) {
	fsys := fstest.MapFS{
		"a.go": &fstest.MapFile{Data: []byte(`package cfg
type Config struct {
	Host string
	Port int
}
`)},
		"a_test.go": &fstest.MapFile{Data: []byte(`package cfg
// Must be ignored even if containing other types.
type Helper struct{}
`)},
	}

	m1, err := gogenconf.DiscoverGoModel(gogenconf.GoDiscoveryOptions{FS: fsys})
	if err != nil {
		t.Fatalf("DiscoverGoModel FS failed: %v", err)
	}
	m2, err := gogenconf.DiscoverGoModel(gogenconf.GoDiscoveryOptions{FS: fsys})
	if err != nil {
		t.Fatalf("DiscoverGoModel FS second run failed: %v", err)
	}
	if !reflect.DeepEqual(m1, m2) {
		t.Fatalf("expected deterministic models across runs")
	}
}

func TestSchemaToModelAndParseSchemaModelParity(t *testing.T) {
	schemaSrc := `config for downloadsd-schema version 1

version 1

section service
    go_type ServiceConfig

    section field host string
        default "127.0.0.1"
        required true
    end

    section field tags []string
        default [ "fast" ]
    end
end

section worker
    repeated true
    example_names [ "w1" ]

    section field threads int
        default 4
    end
end
`
	m, err := gogenconf.ParseSchemaModel(strings.NewReader(schemaSrc), "downloadsd.schema")
	if err != nil {
		t.Fatalf("ParseSchemaModel failed: %v", err)
	}
	if m.Identity != "downloadsd" || m.Version != 1 {
		t.Fatalf("unexpected schema model header: %q v%d", m.Identity, m.Version)
	}
	svc := m.Root.LookupField("service")
	if svc == nil || svc.Type.Kind != gogenconf.KindStruct || svc.Type.LookupField("tags").Type.Kind != gogenconf.KindSlice {
		t.Fatalf("unexpected service struct conversion: %+v", svc)
	}
	worker := m.Root.LookupField("worker")
	if worker == nil || worker.Type.Kind != gogenconf.KindMap || !worker.Type.Repeated || worker.Type.ElemType.LookupField("threads") == nil {
		t.Fatalf("unexpected repeated worker conversion: %+v", worker)
	}
}

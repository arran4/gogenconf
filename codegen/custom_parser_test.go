package codegen_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	m "github.com/arran4/gogenconf"
	"github.com/arran4/gogenconf/codegen"
)

func TestGeneratedCollectionParserAdapters(t *testing.T) {
	schema := m.Schema{
		Version: 1,
		RootFields: []m.Field{
			{Key: "rules", GoName: "Rules", GoType: "[]RuleExpression", Parser: "custom_rule_ast"},
			{Key: "mapped_rules", GoName: "MappedRules", GoType: "map[string]RuleExpression", Parser: "custom_rule_ast"},
			{Key: "secret_rules", GoName: "SecretRules", GoType: "[]RuleExpression", Parser: "custom_rule_ast", Sensitive: true},
			{Key: "bracket_rules", GoName: "BracketRules", GoType: "[$]RuleExpression", Parser: "custom_rule_ast"},
		},
		Sections: []m.SectionDefinition{
			{
				Name:   "policy",
				GoName: "Policy",
				GoType: "PolicyConfig",
				Fields: []m.Field{
					{Key: "rule_list", GoName: "RuleList", GoType: "[]RuleExpression", Parser: "custom_rule_ast"},
					{Key: "rule_map", GoName: "RuleMap", GoType: "map[string]RuleExpression", Parser: "custom_rule_ast"},
				},
			},
		},
	}

	generated, err := codegen.GenerateAppAPI(schema, codegen.Options{
		Package:       "appconfig",
		RuntimeImport: "example.test/generated/nativeconfig",
	})
	if err != nil {
		t.Fatalf("GenerateAppAPI: %v", err)
	}
	src := string(generated)

	for _, want := range []string{
		"type CustomRuleAstFunc func(raw string, span nativeconfig.Span) (RuleExpression, error)",
		"func WithCustomRuleAst(parse CustomRuleAstFunc) LoadOption",
		"func FormatCustomRuleAst(value RuleExpression) (string, error)",
		"func FormatCustomRuleAstSlice(values []RuleExpression) ([]string, error)",
		"func FormatCustomRuleAstMap(values map[string]RuleExpression) (map[string]string, error)",
		"decodeRootRulesElement",
		"decodeRootMappedRulesElement",
		"decodeRootSecretRulesElement",
		"decodeRootBracketRulesElement",
		"decodePolicyRuleListElement",
		"decodePolicyRuleMapElement",
	} {
		if !strings.Contains(src, want) {
			t.Fatalf("generated code missing %q", want)
		}
	}

	if strings.Contains(src, "reflect.") {
		t.Fatal("generated parser adapter uses reflection")
	}

	runtime, err := codegen.GenerateRuntime(codegen.RuntimeOptions{
		Package:      "nativeconfig",
		Capabilities: codegen.FullRuntimeCapabilities(),
	})
	if err != nil {
		t.Fatalf("GenerateRuntime: %v", err)
	}

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.test/generated\n\ngo 1.25.0\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := runtime.WriteToDir(filepath.Join(dir, "nativeconfig")); err != nil {
		t.Fatal(err)
	}
	appDir := filepath.Join(dir, "appconfig")
	if err := os.MkdirAll(appDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(appDir, "config_generated.go"), generated, 0644); err != nil {
		t.Fatal(err)
	}

	const extension = `package appconfig

import "example.test/generated/nativeconfig"

type RuleExpression interface {
	Text() string
}

type rule string

func (r rule) Text() string { return string(r) }
func (r rule) FormatConfig() (string, error) { return string(r), nil }

func ParseRule(raw string, span nativeconfig.Span) (RuleExpression, error) {
	return rule(raw), nil
}
`
	if err := os.WriteFile(filepath.Join(appDir, "rule.go"), []byte(extension), 0644); err != nil {
		t.Fatal(err)
	}

	const main = `package main

import (
	"context"
	"fmt"
	"strings"

	"example.test/generated/appconfig"
	"example.test/generated/nativeconfig"
)

func main() {
	parse := appconfig.ParseRule

	validInput := []byte("config for generated version 1\n\n" +
		"rules [ CustomerParser(4 > a && b <= 9), CustomerParser(x == 1) ]\n" +
		"mapped_rules { first: CustomerParser(a > 1), second: CustomerParser(b < 2) }\n" +
		"secret_rules [ CustomerParser(secret_token_123) ]\n" +
		"bracket_rules { item: CustomerParser(y > 5) }\n" +
		"policy {\n" +
		"  rule_list [ CustomerParser(p > 0) ]\n" +
		"  rule_map { k: CustomerParser(q > 0) }\n" +
		"}\n")

	// 1. Missing required parser
	if _, _, err := appconfig.LoadBytes(context.Background(), validInput); err == nil {
		panic("missing parser accepted")
	}

	// 2. Nil parser option
	var nilParse appconfig.CustomRuleAstFunc
	if _, _, err := appconfig.LoadBytes(context.Background(), validInput, appconfig.WithCustomRuleAst(nilParse)); err == nil {
		panic("nil parser accepted")
	}

	// 3. Duplicate parser registration
	if _, _, err := appconfig.LoadBytes(context.Background(), validInput, appconfig.WithCustomRuleAst(parse), appconfig.WithCustomRuleAst(parse)); err == nil {
		panic("duplicate parser accepted")
	}

	// 4. Successful load
	cfg, _, err := appconfig.LoadBytes(context.Background(), validInput, appconfig.WithCustomRuleAst(parse))
	if err != nil {
		panic(fmt.Sprintf("load failed: %v", err))
	}

	if len(cfg.Rules) != 2 || cfg.Rules[0].Text() != "4 > a && b <= 9" || cfg.Rules[1].Text() != "x == 1" {
		panic(fmt.Sprintf("unexpected cfg.Rules: %v", cfg.Rules))
	}
	if len(cfg.MappedRules) != 2 || cfg.MappedRules["first"].Text() != "a > 1" || cfg.MappedRules["second"].Text() != "b < 2" {
		panic(fmt.Sprintf("unexpected cfg.MappedRules: %v", cfg.MappedRules))
	}
	if len(cfg.SecretRules) != 1 || cfg.SecretRules[0].Text() != "secret_token_123" {
		panic(fmt.Sprintf("unexpected cfg.SecretRules: %v", cfg.SecretRules))
	}
	if len(cfg.BracketRules) != 1 || cfg.BracketRules["item"].Text() != "y > 5" {
		panic(fmt.Sprintf("unexpected cfg.BracketRules: %v", cfg.BracketRules))
	}
	if len(cfg.Policy.RuleList) != 1 || cfg.Policy.RuleList[0].Text() != "p > 0" {
		panic(fmt.Sprintf("unexpected cfg.Policy.RuleList: %v", cfg.Policy.RuleList))
	}
	if len(cfg.Policy.RuleMap) != 1 || cfg.Policy.RuleMap["k"].Text() != "q > 0" {
		panic(fmt.Sprintf("unexpected cfg.Policy.RuleMap: %v", cfg.Policy.RuleMap))
	}

	// 5. Parser/formatter round trips
	formattedSlice, err := appconfig.FormatCustomRuleAstSlice(cfg.Rules)
	if err != nil {
		panic(fmt.Sprintf("FormatCustomRuleAstSlice failed: %v", err))
	}
	if len(formattedSlice) != 2 || formattedSlice[0] != "4 > a && b <= 9" || formattedSlice[1] != "x == 1" {
		panic(fmt.Sprintf("unexpected formattedSlice: %v", formattedSlice))
	}

	formattedMap, err := appconfig.FormatCustomRuleAstMap(cfg.MappedRules)
	if err != nil {
		panic(fmt.Sprintf("FormatCustomRuleAstMap failed: %v", err))
	}
	if len(formattedMap) != 2 || formattedMap["first"] != "a > 1" || formattedMap["second"] != "b < 2" {
		panic(fmt.Sprintf("unexpected formattedMap: %v", formattedMap))
	}

	// 6. Parser error inside collection element
	failParse := func(raw string, span nativeconfig.Span) (appconfig.RuleExpression, error) {
		if raw == "bad_element" {
			return nil, fmt.Errorf("invalid rule syntax: %s", raw)
		}
		return appconfig.ParseRule(raw, span)
	}
	errInput := []byte("config for generated version 1\n\nrules [ CustomerParser(good), CustomerParser(bad_element) ]\n")
	_, _, err = appconfig.LoadBytes(context.Background(), errInput, appconfig.WithCustomRuleAst(failParse))
	if err == nil {
		panic("expected error for bad collection element")
	}
	if !strings.Contains(err.Error(), "bad_element") {
		panic(fmt.Sprintf("expected error to mention bad_element: %v", err))
	}

	// 7. Sensitive collection failure redaction
	failSensitiveParse := func(raw string, span nativeconfig.Span) (appconfig.RuleExpression, error) {
		return nil, fmt.Errorf("top_secret_token_leaked")
	}
	sensInput := []byte("config for generated version 1\n\nsecret_rules [ CustomerParser(secret_value) ]\n")
	_, _, err = appconfig.LoadBytes(context.Background(), sensInput, appconfig.WithCustomRuleAst(failSensitiveParse))
	if err == nil {
		panic("expected error for sensitive parser failure")
	}
	if strings.Contains(err.Error(), "top_secret_token_leaked") || strings.Contains(err.Error(), "secret_value") {
		panic(fmt.Sprintf("sensitive error leaked: %v", err))
	}
	if !strings.Contains(err.Error(), "value conversion failed") {
		panic(fmt.Sprintf("expected value conversion failed: %v", err))
	}

	// 8. Single element fallback for slices
	singleInput := []byte("config for generated version 1\n\nrules CustomerParser(single_val)\n")
	cfgSingle, _, err := appconfig.LoadBytes(context.Background(), singleInput, appconfig.WithCustomRuleAst(parse))
	if err != nil {
		panic(fmt.Sprintf("single element load failed: %v", err))
	}
	if len(cfgSingle.Rules) != 1 || cfgSingle.Rules[0].Text() != "single_val" {
		panic(fmt.Sprintf("unexpected single rules: %v", cfgSingle.Rules))
	}
}
`
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte(main), 0644); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command("go", "run", ".")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOWORK=off")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("generated collection parser module failed: %v\n%s", err, output)
	}
}

const customGoFirstTypesSrc = `// gogenconf:type-parser CustomID ParseGlobalID
// gogenconf:type-parser BoundedRange ParseBoundedRange
// gogenconf:type-formatter BoundedRange FormatBoundedRange
package appcfg

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

type CustomID string

func ParseGlobalID(s string) CustomID { return CustomID("global:" + s) }
func ParseFieldID(s string) (CustomID, error) { return CustomID("field:" + s), nil }

type BoundedRange struct {
	Start int64
	End   int64
}

func ParseBoundedRange(raw string) (BoundedRange, error) {
	parts := strings.Split(raw, "...")
	if len(parts) != 2 {
		return BoundedRange{}, fmt.Errorf("range must be start...end")
	}
	start, err := strconv.ParseInt(strings.TrimSpace(parts[0]), 10, 64)
	if err != nil {
		return BoundedRange{}, fmt.Errorf("range start: %w", err)
	}
	end, err := strconv.ParseInt(strings.TrimSpace(parts[1]), 10, 64)
	if err != nil {
		return BoundedRange{}, fmt.Errorf("range end: %w", err)
	}
	if end < start {
		return BoundedRange{}, fmt.Errorf("range end precedes start")
	}
	return BoundedRange{Start: start, End: end}, nil
}

func FormatBoundedRange(r BoundedRange) (string, error) {
	if r.End < r.Start {
		return "", fmt.Errorf("range end precedes start")
	}
	return fmt.Sprintf("%d...%d", r.Start, r.End), nil
}

type RuleExpr string

func ParseRuleExpr(raw string) (RuleExpr, error) {
	if raw == "secret-fail" {
		return "", fmt.Errorf("leaked-custom-secret: %s", raw)
	}
	return RuleExpr(strings.TrimSpace(raw)), nil
}

// gogenconf:initializer NewJob
type Job struct {
	Command string
	Retries int
}

func NewJob() Job {
	return Job{Retries: 3}
}

// gogenconf:root customapp version 1
type AppConfig struct {
	// gogenconf:parser net/url.Parse
	BaseURL *url.URL

	GlobalID CustomID

	// gogenconf:parser ParseFieldID
	OverrideID CustomID

	Window BoundedRange

	// gogenconf:parser ParseRuleExpr
	SecretRule RuleExpr ` + "`gogenconf:\"sensitive\"`" + `

	// gogenconf:parser ParseRuleExpr
	Rules []RuleExpr

	// gogenconf:key-parser ParseBoundedRange
	// gogenconf:parser ParseRuleExpr
	Schedule map[BoundedRange]RuleExpr

	Tags []string
	Jobs []Job
}
`

func TestGenerateSchemaParserCustomAdaptersAndRangeFixture(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/customapp\n\ngo 1.25.0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	appDir := filepath.Join(dir, "appcfg")
	if err := os.MkdirAll(appDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(appDir, "types.go"), []byte(customGoFirstTypesSrc), 0o600); err != nil {
		t.Fatal(err)
	}

	model, err := m.DiscoverGoModel(m.GoDiscoveryOptions{
		Dir: appDir,
	})
	if err != nil {
		t.Fatalf("DiscoverGoModel failed: %v", err)
	}

	parserSrc, err := codegen.GenerateSchemaParser(model, codegen.Options{
		Package:            "config",
		SamePackageRuntime: true,
		ConfigImport:       "example.com/customapp/appcfg",
		SkipModel:          true,
	})
	if err != nil {
		t.Fatalf("GenerateSchemaParser failed: %v", err)
	}
	if strings.Contains(string(parserSrc), `"github.com/arran4/gogenconf"`) {
		t.Fatal("generated schema parser unexpectedly imports gogenconf")
	}
	if strings.Contains(string(parserSrc), `"reflect"`) {
		t.Fatal("generated schema parser unexpectedly imports reflect")
	}
	if !strings.Contains(string(parserSrc), "Format_root_window(") {
		t.Fatalf("expected generated explicit formatter Format_root_window in schema parser")
	}

	cfgDir := filepath.Join(dir, "config")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatal(err)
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
	if err := os.WriteFile(filepath.Join(cfgDir, "schema_parser_generated.go"), parserSrc, 0o600); err != nil {
		t.Fatal(err)
	}

	const consumerTest = `package config_test

import (
	"context"
	"strings"
	"testing"

	"example.com/customapp/appcfg"
	"example.com/customapp/config"
)

func TestCustomAdaptersAndRangeFixture(t *testing.T) {
	ctx := context.Background()
	cfg, err := config.Load(ctx, config.String(` + "`" + `
config for customapp version 1

base_url https://example.test/api
global_id alpha
override_id beta
window 0...100

rules {
	rule_one
	rule_two
}

schedule { "0...50": fast, "50...100": slow }

tags {
	alpha
	beta
}

jobs {
	{
		command sync
	}
}
` + "`" + `))
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if cfg.BaseURL == nil || cfg.BaseURL.String() != "https://example.test/api" {
		t.Fatalf("unexpected BaseURL: %v", cfg.BaseURL)
	}
	if cfg.GlobalID != "global:alpha" {
		t.Fatalf("expected global parser result, got %q", cfg.GlobalID)
	}
	if cfg.OverrideID != "field:beta" {
		t.Fatalf("expected field-level parser precedence over type-level parser, got %q", cfg.OverrideID)
	}
	if cfg.Window.Start != 0 || cfg.Window.End != 100 {
		t.Fatalf("unexpected Window range: %+v", cfg.Window)
	}
	formatted, err := config.Format_root_window(cfg.Window)
	if err != nil || formatted != "0...100" {
		t.Fatalf("Format_root_window = %q, %v", formatted, err)
	}
	if len(cfg.Rules) != 2 || cfg.Rules[0] != "rule_one" || cfg.Rules[1] != "rule_two" {
		t.Fatalf("unexpected Rules: %v", cfg.Rules)
	}
	if len(cfg.Schedule) != 2 || cfg.Schedule[appcfg.BoundedRange{Start: 0, End: 50}] != "fast" || cfg.Schedule[appcfg.BoundedRange{Start: 50, End: 100}] != "slow" {
		t.Fatalf("unexpected Schedule entries: %+v", cfg.Schedule)
	}
	if len(cfg.Jobs) != 1 || cfg.Jobs[0].Command != "sync" || cfg.Jobs[0].Retries != 3 {
		t.Fatalf("expected NewJob initializer default Retries=3, got %+v", cfg.Jobs)
	}

	// Primitive self-value predicate succeeds
	resPrim, err := config.LoadDetailed(ctx, config.String(` + "`" + `
config for customapp version 1

tags {
	alpha
	beta
}
tags[?="alpha"][-]
` + "`" + `))
	if err != nil {
		t.Fatalf("primitive self-value predicate failed: %v", err)
	}
	if len(resPrim.Config.Tags) != 1 || resPrim.Config.Tags[0] != "beta" {
		t.Fatalf("expected alpha removed from Tags, got %v", resPrim.Config.Tags)
	}

	// Custom-parsed slice rejects [?=...] equality
	if _, err := config.Load(ctx, config.String(` + "`" + `
config for customapp version 1

rules {
	rule_one
}
rules[?="rule_one"][-]
` + "`" + `)); err == nil {
		t.Fatal("expected [?=...] on custom-parsed slice to be rejected")
	}

	// 65536-byte limit enforced before invoking custom parser
	oversize := strings.Repeat("a", 65537)
	if _, err := config.Load(ctx, config.String("config for customapp version 1\n\noverride_id "+oversize+"\n")); err == nil || !strings.Contains(err.Error(), "65536") {
		t.Fatalf("expected 65536-byte bound error, got %v", err)
	}

	// Sensitive custom-parsed field redacts parser error
	if _, err := config.Load(ctx, config.String("config for customapp version 1\n\nsecret_rule secret-fail\n")); err == nil || strings.Contains(err.Error(), "leaked-custom-secret") {
		t.Fatalf("sensitive custom parser error leaked details: %v", err)
	}
}
`
	if err := os.WriteFile(filepath.Join(cfgDir, "custom_adapters_test.go"), []byte(consumerTest), 0o600); err != nil {
		t.Fatal(err)
	}

	depsCmd := exec.Command("go", "list", "-deps", "./config")
	depsCmd.Dir = dir
	depsCmd.Env = append(os.Environ(), "GOWORK=off")
	depsOut, err := depsCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("go list -deps failed: %v\n%s", err, depsOut)
	}
	for _, line := range strings.Split(string(depsOut), "\n") {
		if strings.Contains(line, "github.com/arran4/gogenconf") {
			t.Fatalf("generated config package must not depend on github.com/arran4/gogenconf, found %s", line)
		}
	}

	cmd := exec.Command("go", "test", "-v", "./config")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOWORK=off")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("isolated custom adapter Go-first consumer tests failed: %v\n%s", err, out)
	}
}

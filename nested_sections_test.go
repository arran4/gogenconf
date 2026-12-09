package gogenconf_test

import (
	"strings"
	"testing"

	"github.com/arran4/gogenconf"
	"github.com/arran4/gogenconf/internal/nativeconfig"
)

func TestParseNestedSections(t *testing.T) {
	input := `config for myapp version 1

section server
    host "127.0.0.1"
    port 8080

    section tls
        enabled true
        cert_file "/etc/ssl/cert.pem"

        section advanced
            cipher "ECDHE-RSA-AES128-GCM-SHA256"
        end
    end

    section logging
        level "debug"
    end
end

section worker
    concurrency 10

    section tls
        enabled false
    end
end
`

	doc, err := gogenconf.ParseNamed(strings.NewReader(input), "test.conf")
	if err != nil {
		t.Fatalf("ParseNamed failed: %v", err)
	}

	if doc.Identity != "myapp" || doc.Version != 1 {
		t.Fatalf("unexpected header: %s v%d", doc.Identity, doc.Version)
	}

	// Root sections
	server := doc.Section("server")
	if server == nil {
		t.Fatal("missing server section")
	}
	worker := doc.Section("worker")
	if worker == nil {
		t.Fatal("missing worker section")
	}

	// Path lookup
	tlsSec := doc.SectionPath("server", "tls")
	if tlsSec == nil {
		t.Fatal("missing server.tls section")
	}

	advSec := doc.SectionPath("server", "tls", "advanced")
	if advSec == nil {
		t.Fatal("missing server.tls.advanced section")
	}

	// PathValue lookup
	val := doc.PathValue("server", "host")
	if lit, ok := val.(gogenconf.Literal); !ok || lit.Value != "127.0.0.1" {
		t.Errorf("expected server.host '127.0.0.1', got %v", val)
	}

	cipherVal := doc.PathValue("server", "tls", "advanced", "cipher")
	if lit, ok := cipherVal.(gogenconf.Literal); !ok || lit.Value != "ECDHE-RSA-AES128-GCM-SHA256" {
		t.Errorf("expected server.tls.advanced.cipher, got %v", cipherVal)
	}

	// Distinct sub-sections with same name in different scopes
	serverTLS := doc.PathValue("server", "tls", "enabled")
	if lit, ok := serverTLS.(gogenconf.Literal); !ok || lit.Value != "true" {
		t.Errorf("expected server.tls.enabled true, got %v", serverTLS)
	}
	workerTLS := doc.PathValue("worker", "tls", "enabled")
	if lit, ok := workerTLS.(gogenconf.Literal); !ok || lit.Value != "false" {
		t.Errorf("expected worker.tls.enabled false, got %v", workerTLS)
	}

	// Non-existent paths return nil
	if doc.SectionPath("server", "missing") != nil {
		t.Error("expected nil for non-existent section path")
	}
	if doc.PathValue("server", "tls", "nonexistent") != nil {
		t.Error("expected nil for non-existent path value")
	}
}

func TestNestedSectionDuplicatePreservedInAST(t *testing.T) {
	input := `config for myapp version 1

section server
    section tls
        enabled true
    end
    section tls
        enabled false
    end
end
`
	doc, err := gogenconf.ParseNamed(strings.NewReader(input), "dup.conf")
	if err != nil {
		t.Fatalf("unexpected error parsing duplicate nested sections: %v", err)
	}
	server := doc.Section("server")
	if server == nil {
		t.Fatal("missing server section")
	}
	tlsSections := server.SectionsNamed("tls")
	if len(tlsSections) != 2 {
		t.Fatalf("expected 2 duplicate 'tls' sections preserved in AST, got %d", len(tlsSections))
	}
	if lit, ok := tlsSections[0].Value("enabled").(gogenconf.Literal); !ok || lit.Value != "true" {
		t.Errorf("tls 0 enabled mismatch: %v", tlsSections[0].Value("enabled"))
	}
	if lit, ok := tlsSections[1].Value("enabled").(gogenconf.Literal); !ok || lit.Value != "false" {
		t.Errorf("tls 1 enabled mismatch: %v", tlsSections[1].Value("enabled"))
	}
}

func TestNestedSectionUnterminated(t *testing.T) {
	input := `config for myapp version 1

section server
    section tls
        enabled true
end
`
	_, err := gogenconf.ParseNamed(strings.NewReader(input), "unterminated.conf")
	if err == nil {
		t.Fatal("expected error on unterminated nested section")
	}
	if !strings.Contains(err.Error(), "unterminated section") {
		t.Fatalf("unexpected error message: %v", err)
	}
}

func TestNestedSectionUnexpectedEnd(t *testing.T) {
	input := `config for myapp version 1

section server
end
end
`
	_, err := gogenconf.ParseNamed(strings.NewReader(input), "extra_end.conf")
	if err == nil {
		t.Fatal("expected error on unexpected end")
	}
	if !strings.Contains(err.Error(), "unexpected end") {
		t.Fatalf("unexpected error message: %v", err)
	}
}

func TestNestedSectionClone(t *testing.T) {
	input := `config for myapp version 1

section server
    section tls
        cert "old.pem"
    end
end
`
	doc, err := gogenconf.ParseNamed(strings.NewReader(input), "test.conf")
	if err != nil {
		t.Fatal(err)
	}

	cloned := doc.Clone()

	// Mutate original
	origTLS := doc.SectionPath("server", "tls")
	origTLS.Set("cert", gogenconf.Literal{Value: "new.pem"})

	// Cloned should remain untouched
	clonedVal := cloned.PathValue("server", "tls", "cert")
	if lit, ok := clonedVal.(gogenconf.Literal); !ok || lit.Value != "old.pem" {
		t.Fatalf("clone was mutated: expected old.pem, got %v", clonedVal)
	}
}

func TestNestedSectionFormatRoundTrip(t *testing.T) {
	input := `config for myapp version 1

section server
    host 127.0.0.1
    section tls
        enabled true
        section advanced
            cipher "AES-GCM"
        end
    end
end
`
	doc, err := gogenconf.ParseNamed(strings.NewReader(input), "test.conf")
	if err != nil {
		t.Fatal(err)
	}

	formatted := gogenconf.Format(doc)

	doc2, err := gogenconf.ParseNamed(strings.NewReader(formatted), "formatted.conf")
	if err != nil {
		t.Fatalf("parsing formatted output failed: %v\nFormatted content:\n%s", err, formatted)
	}

	v1 := doc.PathValue("server", "tls", "advanced", "cipher")
	v2 := doc2.PathValue("server", "tls", "advanced", "cipher")
	lit1, ok1 := v1.(gogenconf.Literal)
	lit2, ok2 := v2.(gogenconf.Literal)
	if !ok1 || !ok2 || lit1.Value != lit2.Value {
		t.Fatalf("round-trip mismatch: %v vs %v", v1, v2)
	}

	// Check indentation in formatted output
	if !strings.Contains(formatted, "    section tls\n") {
		t.Errorf("expected 4 spaces indentation for nested section tls:\n%s", formatted)
	}
	if !strings.Contains(formatted, "        section advanced\n") {
		t.Errorf("expected 8 spaces indentation for doubly nested section advanced:\n%s", formatted)
	}
	if !strings.Contains(formatted, "        end\n") {
		t.Errorf("expected 8 spaces indentation for advanced end:\n%s", formatted)
	}
	if !strings.Contains(formatted, "    end\n") {
		t.Errorf("expected 4 spaces indentation for tls end:\n%s", formatted)
	}
	if !strings.Contains(formatted, "end\n") {
		t.Errorf("expected 0 spaces indentation for server end:\n%s", formatted)
	}
}

func TestCanonicalBraceSyntax(t *testing.T) {
	input := `config for myapp version 1

project lxa {
    module_path github.com/arran4/lxa

    build {
        target ./cmd/lxa
    }
}
`
	doc, err := gogenconf.ParseNamed(strings.NewReader(input), "brace.conf")
	if err != nil {
		t.Fatalf("ParseNamed failed: %v", err)
	}

	modVal := doc.PathValue("project", "lxa", "module_path")
	if lit, ok := modVal.(gogenconf.Literal); !ok || lit.Value != "github.com/arran4/lxa" {
		t.Errorf("expected module_path github.com/arran4/lxa, got %v", modVal)
	}

	targetVal := doc.PathValue("project", "lxa", "build", "target")
	if lit, ok := targetVal.(gogenconf.Literal); !ok || lit.Value != "./cmd/lxa" {
		t.Errorf("expected build target ./cmd/lxa, got %v", targetVal)
	}
}

func TestCompactStructuralPathsEquivalence(t *testing.T) {
	compactInput := `config for testapp version 1

a b c {
    target linux
}
`
	expandedInput := `config for testapp version 1

a {
    b {
        c {
            target linux
        }
    }
}
`
	compactDoc, err := gogenconf.ParseNamed(strings.NewReader(compactInput), "compact.conf")
	if err != nil {
		t.Fatalf("compact parse failed: %v", err)
	}

	expandedDoc, err := gogenconf.ParseNamed(strings.NewReader(expandedInput), "expanded.conf")
	if err != nil {
		t.Fatalf("expanded parse failed: %v", err)
	}

	compactVal := compactDoc.PathValue("a", "b", "c", "target")
	expandedVal := expandedDoc.PathValue("a", "b", "c", "target")

	lit1, ok1 := compactVal.(gogenconf.Literal)
	lit2, ok2 := expandedVal.(gogenconf.Literal)
	if !ok1 || !ok2 || lit1.Value != lit2.Value || lit1.Value != "linux" {
		t.Fatalf("structural equivalence failure: compact=%v, expanded=%v", compactVal, expandedVal)
	}
}

func TestLiteralQuotedPathComponents(t *testing.T) {
	input := `config for testapp version 1

package "sys-apps/portage" {
    slot 0
}

a "b c" d {
    target "value with spaces"
}
`
	doc, err := gogenconf.ParseNamed(strings.NewReader(input), "quoted.conf")
	if err != nil {
		t.Fatalf("ParseNamed failed: %v", err)
	}

	slotVal := doc.PathValue("package", "sys-apps/portage", "slot")
	if lit, ok := slotVal.(gogenconf.Literal); !ok || lit.Value != "0" {
		t.Errorf("expected slot 0, got %v", slotVal)
	}

	targetVal := doc.PathValue("a", "b c", "d", "target")
	if lit, ok := targetVal.(gogenconf.Literal); !ok || lit.Value != "value with spaces" {
		t.Errorf("expected target 'value with spaces', got %v", targetVal)
	}
}

func TestAnonymousNestedObjects(t *testing.T) {
	input := `config for testapp version 1

server {
    {
        listen 8080
    }
}
`
	doc, err := gogenconf.ParseNamed(strings.NewReader(input), "anon.conf")
	if err != nil {
		t.Fatalf("ParseNamed failed: %v", err)
	}

	server := doc.Section("server")
	if server == nil {
		t.Fatal("missing server section")
	}
	if len(server.Sections) != 1 {
		t.Fatalf("expected 1 child section, got %d", len(server.Sections))
	}
	anon := server.Sections[0]
	if anon.Name != "" {
		t.Fatalf("expected anonymous section with empty name, got %q", anon.Name)
	}
	listenVal := anon.Value("listen")
	if lit, ok := listenVal.(gogenconf.Literal); !ok || lit.Value != "8080" {
		t.Errorf("expected listen 8080, got %v", listenVal)
	}
}

func TestBraceSyntaxRoundTrip(t *testing.T) {
	input := `config for myapp version 1

project lxa {
    module_path github.com/arran4/lxa

    build {
        target ./cmd/lxa
    }
}
`
	doc, err := gogenconf.ParseNamed(strings.NewReader(input), "brace.conf")
	if err != nil {
		t.Fatal(err)
	}

	formatted := gogenconf.Format(doc)
	doc2, err := gogenconf.ParseNamed(strings.NewReader(formatted), "formatted.conf")
	if err != nil {
		t.Fatalf("re-parse formatted failed: %v\nFormatted:\n%s", err, formatted)
	}

	v1 := doc.PathValue("project", "lxa", "build", "target")
	v2 := doc2.PathValue("project", "lxa", "build", "target")
	lit1, ok1 := v1.(gogenconf.Literal)
	lit2, ok2 := v2.(gogenconf.Literal)
	if !ok1 || !ok2 || lit1.Value != lit2.Value {
		t.Fatalf("round trip mismatch: %v vs %v", v1, v2)
	}
}

func TestMalformedBracesQuotesAndNesting(t *testing.T) {
	cases := []struct {
		name    string
		input   string
		wantErr string
	}{
		{
			name:    "mismatched brace with end",
			input:   "project lxa {\n    end\n",
			wantErr: "unexpected 'end', expected '}'",
		},
		{
			name:    "mismatched section with brace",
			input:   "section server\n}\n",
			wantErr: "unexpected '}', expected 'end'",
		},
		{
			name:    "unexpected brace at root",
			input:   "}\n",
			wantErr: "unexpected '}'",
		},
		{
			name:    "unterminated brace block",
			input:   "project lxa {\n    module_path test\n",
			wantErr: "unterminated block, missing '}'",
		},
		{
			name:    "unterminated quoted path component",
			input:   "project \"unclosed {\n    module test\n}\n",
			wantErr: "unterminated quote",
		},
		{
			name:    "unexpected tokens after brace",
			input:   "project lxa {\n} extra\n",
			wantErr: "unexpected token after '}'",
		},
		{
			name:    "invalid path component",
			input:   "a @ b {\n}\n",
			wantErr: "invalid path component",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := gogenconf.ParseNamed(strings.NewReader(tc.input), "test.conf")
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.wantErr)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("expected error containing %q, got %v", tc.wantErr, err)
			}
		})
	}
}

func TestDeclarationAttachedMutationSyntax(t *testing.T) {
	canonicalInput := `config for lxa version 1

project lxa[~] {
    build {
        target[=] ./cmd/lxa
    }
    arch[+] "riscv64"
    deprecated[-]
}
`

	doc, err := gogenconf.ParseNamed(strings.NewReader(canonicalInput), "test_canonical.conf")
	if err != nil {
		t.Fatalf("failed to parse canonical attached mutation syntax: %v", err)
	}

	proj := doc.Section("project")
	if proj == nil {
		t.Fatal("expected section 'project'")
	}
	if proj.Mutation != gogenconf.MutationNone {
		t.Fatalf("expected project namespace to remain unmodified, got %v", proj.Mutation)
	}

	lxa := proj.Section("lxa")
	if lxa == nil {
		t.Fatal("expected section 'lxa' inside 'project'")
	}
	if lxa.Mutation != gogenconf.MutationMutate {
		t.Fatalf("expected lxa mutation to be MutationMutate ([~]), got %v", lxa.Mutation)
	}

	build := lxa.Section("build")
	if build == nil {
		t.Fatal("expected section 'build' inside 'lxa'")
	}
	targetEntry, _, ok := build.Entry("target")
	if !ok {
		t.Fatal("expected entry 'target' in 'build'")
	}
	if targetEntry.Mutation != gogenconf.MutationReplace {
		t.Fatalf("expected target mutation to be MutationReplace ([=]), got %v", targetEntry.Mutation)
	}

	archEntry, _, ok := lxa.Entry("arch")
	if !ok {
		t.Fatal("expected entry 'arch' in 'lxa'")
	}
	if archEntry.Mutation != gogenconf.MutationAdd {
		t.Fatalf("expected arch mutation to be MutationAdd ([+]), got %v", archEntry.Mutation)
	}

	depEntry, _, ok := lxa.Entry("deprecated")
	if !ok {
		t.Fatal("expected entry 'deprecated' in 'lxa'")
	}
	if depEntry.Mutation != gogenconf.MutationDelete || !depEntry.Bodyless {
		t.Fatalf("expected deprecated bodyless delete, got mut=%v bodyless=%v", depEntry.Mutation, depEntry.Bodyless)
	}
	if depEntry.Value != nil {
		t.Fatalf("expected deprecated entry value to be nil, got %v", depEntry.Value)
	}

	formatted := gogenconf.Format(doc)
	for _, want := range []string{"lxa[~] {", "target[=] ./cmd/lxa", "arch[+] riscv64", "deprecated[-]"} {
		if !strings.Contains(formatted, want) {
			t.Errorf("expected formatted output to contain %q, got:\n%s", want, formatted)
		}
	}

	docRoundTrip, err := gogenconf.ParseNamed(strings.NewReader(formatted), "roundtrip.conf")
	if err != nil {
		t.Fatalf("failed to re-parse formatted output: %v", err)
	}
	rtProj := docRoundTrip.Section("project")
	if rtProj == nil || rtProj.Section("lxa") == nil || rtProj.Section("lxa").Mutation != gogenconf.MutationMutate {
		t.Fatalf("roundtrip mutation mismatch on lxa: got %v", rtProj)
	}

	rtDoc, err := nativeconfig.ParseNamed(strings.NewReader(canonicalInput), "test_canonical.conf")
	if err != nil {
		t.Fatalf("nativeconfig ParseNamed failed: %v", err)
	}
	if nativeconfig.Format(rtDoc) != formatted {
		t.Fatalf("runtime Format mismatch:\ngot:\n%s\nwant:\n%s", nativeconfig.Format(rtDoc), formatted)
	}
}

func TestAcceptedMutationPredicatesQualifiersAndWhitespacePaths(t *testing.T) {
	input := `config for app version 1

services web[~] {
    enabled false
}

services web port[=] 9090

services newservice[+] {
    enabled true
}

services[?role="backend"][~*] {
    enabled false
}

services web[?role="frontend"][+~] {
    enabled false
}

services web[?role="frontend"][+=] {
    enabled true
}

services[?or[?role="backend"][?![?enabled=false]]][-*]

mirrors[+] https://c.example.test/

jobs[?policy[?id="1"].role="backend"][~] {
    retries 5
}

tags[?=deprecated][-]

MySQL:database {
    host localhost
    port 3306
}

MySQL:database host db.example.test

SQLite:database[=] {
    path ./database.db
}

rules {
    Regex: {
        pattern ` + "`^/api/`" + `
    }
    Size: {
        minimum 10485760
    }
}

services web[-]

mirrors {}
`

	doc, err := gogenconf.ParseNamed(strings.NewReader(input), "mutations.ggc")
	if err != nil {
		t.Fatalf("ParseNamed failed: %v", err)
	}

	formatted := gogenconf.Format(doc)
	reparsed, err := gogenconf.ParseNamed(strings.NewReader(formatted), "roundtrip.ggc")
	if err != nil {
		t.Fatalf("round-trip ParseNamed failed: %v\nformatted:\n%s", err, formatted)
	}
	if gogenconf.Format(reparsed) != formatted {
		t.Fatalf("non-idempotent Format:\nfirst:\n%s\nsecond:\n%s", formatted, gogenconf.Format(reparsed))
	}

	// Verify runtime parser and formatter parity
	rtDoc, err := nativeconfig.ParseNamed(strings.NewReader(input), "mutations.ggc")
	if err != nil {
		t.Fatalf("nativeconfig.ParseNamed failed: %v", err)
	}
	if nativeconfig.Format(rtDoc) != formatted {
		t.Fatalf("runtime format mismatch:\ngot:\n%s\nwant:\n%s", nativeconfig.Format(rtDoc), formatted)
	}

	// Verify MySQL:database host db.example.test preserved tokens & path
	var foundHostEntry bool
	for _, item := range doc.Items {
		if e, ok := item.(gogenconf.Entry); ok && e.Key == "host" && e.TypeQualifier == "" && len(e.Path) == 2 {
			if e.Path[0].TypeQualifier == "MySQL" && e.Path[0].Name == "database" && e.Path[1].Name == "host" {
				foundHostEntry = true
			}
		}
	}
	if !foundHostEntry {
		t.Fatalf("expected MySQL:database host entry with Path[0].TypeQualifier=MySQL")
	}

	// Verify mirrors {} preserved EmptyBrace
	mirrorsSec := doc.Section("mirrors")
	if mirrorsSec == nil || !mirrorsSec.EmptyBrace {
		t.Fatalf("expected mirrors section with EmptyBrace=true, got %#v", mirrorsSec)
	}
}

func TestMultilineBacktickColumnZeroInsideNestedBraceBlock(t *testing.T) {
	input := "config for app version 1\n\nservices web {\n    banner `\n        line one\n        line two\n`\n    enabled true\n}\n"
	doc, err := gogenconf.ParseNamed(strings.NewReader(input), "nested_bt.ggc")
	if err != nil {
		t.Fatalf("ParseNamed failed: %v", err)
	}
	val := doc.PathValue("services", "web", "banner")
	lit, ok := val.(gogenconf.Literal)
	if !ok {
		t.Fatalf("expected Literal, got %T", val)
	}
	want := "        line one\n        line two\n"
	if lit.Value != want {
		t.Fatalf("got %q, want %q", lit.Value, want)
	}
	if enabled := doc.PathValue("services", "web", "enabled"); enabled != (gogenconf.Literal{Value: "true", Span: enabled.(gogenconf.Literal).Span}) {
		t.Fatalf("expected enabled true after multiline backtick, got %#v", enabled)
	}
}

func TestRejectedInvalidGrammarAndOperatorCombinations(t *testing.T) {
	rejected := []struct {
		name string
		src  string
	}{
		{"ancestor_mutation_block", "config for app version 1\nservices[~] web {\n    enabled false\n}\n"},
		{"ancestor_mutation_project_lxa", "config for app version 1\nproject[~] lxa {\n}\n"},
		{"prefix_mutation_block", "config for app version 1\n[~] project lxa {\n}\n"},
		{"prefix_mutation_entry", "config for app version 1\n[+] arch riscv64\n"},
		{"infix_space_operator", "config for app version 1\ntarget [=] ./cmd/lxa\n"},
		{"operation_before_query_attached", "config for app version 1\nservices[~*][?role=\"backend\"] {\n    enabled false\n}\n"},
		{"operation_before_query_separated", "config for app version 1\nservices[~*] [?role=\"backend\"] {\n    enabled false\n}\n"},
		{"multiple_mutation_operators", "config for app version 1\nservices web[+][~] {\n    enabled false\n}\n"},
		{"intermediate_path_selector_block", "config for app version 1\njobs[?command=\"sync\"] retries {\n    value 5\n}\n"},
		{"intermediate_path_selector_entry", "config for app version 1\njobs[?command=\"sync\"] retries[=] 5\n"},
		{"query_only_payload_block", "config for app version 1\njobs[?command=\"sync\"] {\n    retries 5\n}\n"},
		{"query_only_entry", "config for app version 1\njobs[?command=\"sync\"] 5\n"},
		{"css_child_operator_block", "config for app version 1\nservices > web {\n    enabled false\n}\n"},
		{"css_child_operator_entry", "config for app version 1\nservices > web port 8080\n"},
		{"delete_with_block_body", "config for app version 1\nservices web[-] {\n}\n"},
		{"delete_with_payload_value", "config for app version 1\nservices web[-] extra\n"},
		{"question_outside_brackets", "config for app version 1\nservices ?[role=\"backend\"][~] {\n}\n"},
		{"reserved_copy_operator", "config for app version 1\nservices web[~+] {\n}\n"},
		{"unsupported_double_equals_op", "config for app version 1\nservices web[==] {\n}\n"},
		{"unsupported_double_tilde_op", "config for app version 1\nservices web[~~] {\n}\n"},
		{"unsupported_double_plus_op", "config for app version 1\nservices web[++] {\n}\n"},
		{"reserved_reduction_op", "config for app version 1\nservices[>] {\n}\n"},
		{"unsupported_starred_upsert", "config for app version 1\nservices[+=*] {\n}\n"},
		{"positional_hash_selector", "config for app version 1\njobs[?#1][~] {\n    retries 2\n}\n"},
		{"ancestor_mutation_on_line", "config for app version 1\nservices[~] web port 8080\n"},
	}

	for _, tc := range rejected {
		t.Run(tc.name, func(t *testing.T) {
			if doc, err := gogenconf.ParseNamed(strings.NewReader(tc.src), tc.name+".ggc"); err == nil {
				t.Fatalf("canonical parser unexpectedly accepted %s:\n%s\nAST: %#v", tc.name, tc.src, doc)
			}
			if _, err := nativeconfig.ParseNamed(strings.NewReader(tc.src), tc.name+".ggc"); err == nil {
				t.Fatalf("runtime parser unexpectedly accepted %s:\n%s", tc.name, tc.src)
			}
		})
	}
}

package gogenconf_test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/arran4/gogenconf"
	"github.com/arran4/gogenconf/codegen"
)

func TestTrustedMaxIntConstraint(t *testing.T) {
	sysDoc, err := gogenconf.ParseNamed(strings.NewReader(`config for downloadsd version 1
section service
    max_parallel 5
end
`), "10-system.conf")
	if err != nil {
		t.Fatal(err)
	}

	userDoc, err := gogenconf.ParseNamed(strings.NewReader(`config for downloadsd version 1
section service
    max_parallel 100
end
`), "99-user.conf")
	if err != nil {
		t.Fatal(err)
	}

	layers := []gogenconf.SourceLayer{
		{Name: "system", Document: sysDoc, Priority: gogenconf.PrioritySystem, Trusted: true},
		{Name: "user", Document: userDoc, Priority: gogenconf.PriorityUser, Trusted: false},
	}

	policy := gogenconf.NewPolicyEnvelope()
	policy.RequireMaxInt("service.max_parallel", 16, "system-policy")

	// 1. User requests 100 which exceeds max 16 -> must fail
	_, err = gogenconf.ComposeWithPolicy(layers, gogenconf.CompositionOptions{
		ExpectedIdentity: "downloadsd",
		MaxVersion:       1,
	}, policy)
	if err == nil {
		t.Fatal("expected policy violation error for max_parallel, got nil")
	}
	if !strings.Contains(err.Error(), "exceeds trusted maximum limit 16") {
		t.Fatalf("unexpected error message: %v", err)
	}
	if !strings.Contains(err.Error(), "enforced by system-policy") {
		t.Fatalf("error missing enforcing authority: %v", err)
	}

	// 2. User requests 8 which is within max 16 -> must succeed
	userDocValid, err := gogenconf.ParseNamed(strings.NewReader(`config for downloadsd version 1
section service
    max_parallel 8
end
`), "99-user.conf")
	if err != nil {
		t.Fatal(err)
	}
	layers[1].Document = userDocValid

	effective, err := gogenconf.ComposeWithPolicy(layers, gogenconf.CompositionOptions{
		ExpectedIdentity: "downloadsd",
		MaxVersion:       1,
	}, policy)
	if err != nil {
		t.Fatalf("expected valid config to succeed, got %v", err)
	}
	if lit, ok := effective.PathValue("service", "max_parallel").(gogenconf.Literal); !ok || lit.Value != "8" {
		t.Errorf("effective max_parallel = %v; want 8", effective.PathValue("service", "max_parallel"))
	}
}

func TestTrustedAllowlistConstraint(t *testing.T) {
	sysDoc, err := gogenconf.ParseNamed(strings.NewReader(`config for downloadsd version 1
section service
    allowed_roots [ "/var/downloads", "/mnt/shared" ]
end
`), "10-system.conf")
	if err != nil {
		t.Fatal(err)
	}

	userDocIllegal, err := gogenconf.ParseNamed(strings.NewReader(`config for downloadsd version 1
section service
    target_dir "/etc/shadow"
end
`), "99-user.conf")
	if err != nil {
		t.Fatal(err)
	}

	layers := []gogenconf.SourceLayer{
		{Name: "system", Document: sysDoc, Priority: gogenconf.PrioritySystem, Trusted: true},
		{Name: "user", Document: userDocIllegal, Priority: gogenconf.PriorityUser, Trusted: false},
	}

	policy := gogenconf.NewPolicyEnvelope()
	policy.RequireAllowedStrings("service.target_dir", []string{"/var/downloads", "/mnt/shared"}, "machine-security")

	_, err = gogenconf.ComposeWithPolicy(layers, gogenconf.CompositionOptions{
		ExpectedIdentity: "downloadsd",
		MaxVersion:       1,
	}, policy)
	if err == nil {
		t.Fatal("expected allowlist violation error, got nil")
	}
	if !strings.Contains(err.Error(), "not in trusted allowlist") {
		t.Fatalf("unexpected error message: %v", err)
	}
}

func TestUntrustedLayerSystemOnlyFieldRejected(t *testing.T) {
	sysDoc, err := gogenconf.ParseNamed(strings.NewReader(`config for downloadsd version 1
section service
    name "downloadsd-daemon"
end
`), "10-system.conf")
	if err != nil {
		t.Fatal(err)
	}

	// Untrusted user configuration attempts to declare a system-only token file
	userDoc, err := gogenconf.ParseNamed(strings.NewReader(`config for downloadsd version 1
section service
    privileged_token_file "/tmp/fake_root.token"
end
`), "99-user.conf")
	if err != nil {
		t.Fatal(err)
	}

	layers := []gogenconf.SourceLayer{
		{Name: "system", Document: sysDoc, Priority: gogenconf.PrioritySystem, Trusted: true},
		{Name: "user", Document: userDoc, Priority: gogenconf.PriorityUser, Trusted: false},
	}

	policy := gogenconf.NewPolicyEnvelope()
	policy.MarkSystemOnly("service.privileged_token_file", "root-daemon")

	_, err = gogenconf.ComposeWithPolicy(layers, gogenconf.CompositionOptions{
		ExpectedIdentity: "downloadsd",
		MaxVersion:       1,
	}, policy)
	if err == nil {
		t.Fatal("expected system-only field rejection for untrusted layer, got nil")
	}
	if !strings.Contains(err.Error(), `untrusted layer "user" cannot configure system-only field "service.privileged_token_file"`) {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestSensitiveConstraintValueRedaction(t *testing.T) {
	userDoc, err := gogenconf.ParseNamed(strings.NewReader(`config for downloadsd version 1
section auth
    api_key "super_secret_forbidden_token"
end
`), "99-user.conf")
	if err != nil {
		t.Fatal(err)
	}

	layers := []gogenconf.SourceLayer{
		{Name: "user", Document: userDoc, Priority: gogenconf.PriorityUser, Trusted: false},
	}

	policy := gogenconf.NewPolicyEnvelope()
	policy.MarkSensitive("auth.api_key")
	policy.RequireAllowedStrings("auth.api_key", []string{"safe_token_1", "safe_token_2"}, "auth-policy")

	_, err = gogenconf.ComposeWithPolicy(layers, gogenconf.CompositionOptions{
		ExpectedIdentity: "downloadsd",
		MaxVersion:       1,
	}, policy)
	if err == nil {
		t.Fatal("expected allowlist failure, got nil")
	}

	errMsg := err.Error()
	if strings.Contains(errMsg, "super_secret_forbidden_token") {
		t.Fatalf("sensitive credential was leaked in error message: %s", errMsg)
	}
	if !strings.Contains(errMsg, "[REDACTED]") {
		t.Fatalf("error message missing [REDACTED] marker: %s", errMsg)
	}
}

func TestCustomApplicationValidator(t *testing.T) {
	doc, err := gogenconf.ParseNamed(strings.NewReader(`config for downloadsd version 1
section scheduler
    queue_mode "fifo"
end
`), "app.conf")
	if err != nil {
		t.Fatal(err)
	}

	layers := []gogenconf.SourceLayer{
		{Name: "app", Document: doc, Priority: gogenconf.PriorityUser, Trusted: false},
	}

	policy := gogenconf.NewPolicyEnvelope()
	policy.AddValidator(func(effective *gogenconf.Document) error {
		mode := effective.PathValue("scheduler", "queue_mode")
		if lit, ok := mode.(gogenconf.Literal); ok && lit.Value == "fifo" {
			return nil
		}
		return fmt.Errorf("unsupported queue mode")
	})

	effective, err := gogenconf.ComposeWithPolicy(layers, gogenconf.CompositionOptions{
		ExpectedIdentity: "downloadsd",
		MaxVersion:       1,
	}, policy)
	if err != nil {
		t.Fatalf("custom validator failed unexpectedly: %v", err)
	}
	if effective == nil {
		t.Fatal("expected non-nil effective document")
	}
}

func TestFailClosedUnsupportedExpressionShape(t *testing.T) {
	doc := &gogenconf.Document{
		Identity:   "downloadsd",
		Version:    1,
		HasVersion: true,
	}
	sec := &gogenconf.Section{Name: "network"}
	sec.Items = append(sec.Items, gogenconf.Entry{
		Key:   "allowed_host",
		Value: gogenconf.Call{Name: "unresolved_call", Args: []gogenconf.Expr{gogenconf.Literal{Value: "foo"}}},
	})
	doc.AddSection(sec)

	layers := []gogenconf.SourceLayer{
		{Name: "app.conf", Document: doc, Priority: gogenconf.PriorityUser, Order: 0, Trusted: false},
	}

	policy := gogenconf.NewPolicyEnvelope()
	policy.RequireAllowedStrings("network.allowed_host", []string{"example.com"}, "net-policy")

	_, err := gogenconf.ComposeWithPolicy(layers, gogenconf.CompositionOptions{
		ExpectedIdentity: "downloadsd",
		MaxVersion:       1,
	}, policy)
	if err == nil {
		t.Fatal("expected policy rejection on unsupported expression shape, got nil")
	}
	if !strings.Contains(err.Error(), "unsupported expression shape") {
		t.Fatalf("unexpected error message: %v", err)
	}
}

func TestPolicyConstraintsWithNativeMutationEngine(t *testing.T) {
	sysText := `config for app version 1

service storage {
    quota 200
    driver "local"
    root_mount "/var/data"
}
`
	sysDoc, err := gogenconf.ParseNamed(strings.NewReader(sysText), "10-system.conf")
	if err != nil {
		t.Fatal(err)
	}

	policy := gogenconf.NewPolicyEnvelope()
	policy.RequireMaxInt("service.storage.quota", 500, "storage-guard")
	policy.RequireAllowedStrings("service.storage.driver", []string{"local", "s3"}, "storage-guard")
	policy.RequireDeniedStrings("service.storage.api_key", []string{"forbidden-secret-token"}, "secret-policy")
	policy.MarkSensitive("service.storage.api_key")
	policy.MarkSystemOnly("service.storage.root_mount", "storage-admin")

	// Case A: User attempts [=] with value exceeding max limit (quota 1000)
	userTextExcess := `config for app version 1

service storage {
    quota[=] 1000
}
`
	userDocExcess, err := gogenconf.ParseNamed(strings.NewReader(userTextExcess), "99-user.conf")
	if err != nil {
		t.Fatal(err)
	}
	_, err = gogenconf.ComposeWithPolicy([]gogenconf.SourceLayer{
		{Name: "system", Document: sysDoc, Priority: gogenconf.PrioritySystem, Trusted: true},
		{Name: "user", Document: userDocExcess, Priority: gogenconf.PriorityUser, Trusted: false},
	}, gogenconf.CompositionOptions{ExpectedIdentity: "app", MaxVersion: 1}, policy)
	if err == nil || !strings.Contains(err.Error(), "exceeds trusted maximum limit 500") {
		t.Fatalf("expected max limit rejection, got %v", err)
	}

	// Case B: User attempts [~] with disallowed driver using canonical suffix syntax
	userTextDisallowed := `config for app version 1

service storage {
    driver[~] "ftp"
}
`
	userDocDisallowed, err := gogenconf.ParseNamed(strings.NewReader(userTextDisallowed), "99-user.conf")
	if err != nil {
		t.Fatal(err)
	}
	_, err = gogenconf.ComposeWithPolicy([]gogenconf.SourceLayer{
		{Name: "system", Document: sysDoc, Priority: gogenconf.PrioritySystem, Trusted: true},
		{Name: "user", Document: userDocDisallowed, Priority: gogenconf.PriorityUser, Trusted: false},
	}, gogenconf.CompositionOptions{ExpectedIdentity: "app", MaxVersion: 1}, policy)
	if err == nil || !strings.Contains(err.Error(), "not in trusted allowlist") {
		t.Fatalf("expected allowlist rejection, got %v", err)
	}

	// Case C: User attempts system-only override via canonical path / ancestor replace / delete
	for _, sysOnlyText := range []string{
		`config for app version 1
service storage root_mount[=] "/mnt/user"
`,
		`config for app version 1
service storage root_mount[-]
`,
		`config for app version 1
service storage[=] {
    quota 10
}
`,
	} {
		userDocSysOnly, err := gogenconf.ParseNamed(strings.NewReader(sysOnlyText), "99-user.conf")
		if err != nil {
			t.Fatal(err)
		}
		_, err = gogenconf.ComposeWithPolicy([]gogenconf.SourceLayer{
			{Name: "system", Document: sysDoc, Priority: gogenconf.PrioritySystem, Trusted: true},
			{Name: "user", Document: userDocSysOnly, Priority: gogenconf.PriorityUser, Trusted: false},
		}, gogenconf.CompositionOptions{ExpectedIdentity: "app", MaxVersion: 1}, policy)
		if err == nil || !strings.Contains(err.Error(), "cannot configure system-only field") {
			t.Fatalf("expected system-only rejection for %q, got %v", sysOnlyText, err)
		}
	}

	// Case D: Zero secret leakage on denied sensitive string
	userTextSecret := `config for app version 1

service storage {
    api_key[+] "forbidden-secret-token"
}
`
	userDocSecret, err := gogenconf.ParseNamed(strings.NewReader(userTextSecret), "99-user.conf")
	if err != nil {
		t.Fatal(err)
	}
	_, err = gogenconf.ComposeWithPolicy([]gogenconf.SourceLayer{
		{Name: "system", Document: sysDoc, Priority: gogenconf.PrioritySystem, Trusted: true},
		{Name: "user", Document: userDocSecret, Priority: gogenconf.PriorityUser, Trusted: false},
	}, gogenconf.CompositionOptions{ExpectedIdentity: "app", MaxVersion: 1}, policy)
	if err == nil {
		t.Fatal("expected secret rejection, got nil")
	}
	if strings.Contains(err.Error(), "forbidden-secret-token") {
		t.Fatalf("sensitive token leaked in error message: %s", err.Error())
	}
	if !strings.Contains(err.Error(), "[REDACTED]") {
		t.Fatalf("expected [REDACTED] in error, got: %s", err.Error())
	}

	// Case E: User deletion tombstone cannot remove trusted system limit
	userTextDeleteQuota, err := gogenconf.ParseNamed(strings.NewReader(`config for app version 1
service storage {
    quota[-]
}
`), "99-user-delete.conf")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := gogenconf.ComposeWithPolicy([]gogenconf.SourceLayer{
		{Name: "system", Document: sysDoc, Priority: gogenconf.PrioritySystem, Trusted: true},
		{Name: "user", Document: userTextDeleteQuota, Priority: gogenconf.PriorityUser, Trusted: false},
	}, gogenconf.CompositionOptions{ExpectedIdentity: "app", MaxVersion: 1}, policy); err == nil {
		t.Fatalf("expected untrusted deletion of constrained path to fail")
	}

	// Case F: Valid mutation within bounds succeeds
	userTextValid := `config for app version 1

service storage {
    quota[=] 400
    driver[=] "s3"
}
`
	userDocValid, err := gogenconf.ParseNamed(strings.NewReader(userTextValid), "99-user.conf")
	if err != nil {
		t.Fatal(err)
	}
	effective, err := gogenconf.ComposeWithPolicy([]gogenconf.SourceLayer{
		{Name: "system", Document: sysDoc, Priority: gogenconf.PrioritySystem, Trusted: true},
		{Name: "user", Document: userDocValid, Priority: gogenconf.PriorityUser, Trusted: false},
	}, gogenconf.CompositionOptions{ExpectedIdentity: "app", MaxVersion: 1}, policy)
	if err != nil {
		t.Fatalf("expected valid mutation to pass policy, got: %v", err)
	}
	qVal := effective.PathValue("service", "storage", "quota")
	if lit, ok := qVal.(gogenconf.Literal); !ok || lit.Value != "400" {
		t.Errorf("service.storage.quota = %v; want 400", qVal)
	}
}

func TestCombinePoliciesAndBlockSliceAndModelPolicy(t *testing.T) {
	p1 := gogenconf.NewPolicyEnvelope()
	p1.RequireMaxInt("service.max_parallel", 16, "system-defaults")
	p1.RequireAllowedStrings("service.allowed_roots", []string{"/var/dl", "/srv/dl"}, "system-fs")

	p2 := gogenconf.NewPolicyEnvelope()
	p2.RequireMaxInt("service.max_parallel", 8, "dropin-limit")
	p2.RequireMinInt("service.max_parallel", 2, "dropin-limit")

	// Combining fragments in either order keeps strict upper bound 8 and lower bound 2.
	for _, combined := range []*gogenconf.PolicyEnvelope{
		gogenconf.CombinePolicies(p1, p2),
		gogenconf.CombinePolicies(p2, p1),
	} {
		doc, err := gogenconf.ParseNamed(strings.NewReader(`config for downloadsd version 1
service {
    max_parallel 12
    allowed_roots {
        /var/dl
    }
}
`), "user.conf")
		if err != nil {
			t.Fatal(err)
		}
		_, err = gogenconf.ComposeWithPolicy([]gogenconf.SourceLayer{{Name: "user", Document: doc}}, gogenconf.CompositionOptions{ExpectedIdentity: "downloadsd", MaxVersion: 1}, combined)
		if err == nil || !strings.Contains(err.Error(), "exceeds trusted maximum limit 8") {
			t.Fatalf("expected combined max 8 failure, got %v", err)
		}
	}

	// Block-form slice violating allowlist fails closed.
	badSliceDoc, err := gogenconf.ParseNamed(strings.NewReader(`config for downloadsd version 1
service {
    max_parallel 4
    allowed_roots {
        /var/dl
        /etc/forbidden
    }
}
`), "user.conf")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := gogenconf.ComposeWithPolicy([]gogenconf.SourceLayer{{Name: "user", Document: badSliceDoc}}, gogenconf.CompositionOptions{ExpectedIdentity: "downloadsd", MaxVersion: 1}, gogenconf.CombinePolicies(p1, p2)); err == nil || !strings.Contains(err.Error(), "not in trusted allowlist") {
		t.Fatalf("expected block slice allowlist rejection, got %v", err)
	}

	// ComposeModelWithPolicy automatically propagates Sensitive model field redaction.
	model, err := gogenconf.DiscoverGoModel(gogenconf.GoDiscoveryOptions{
		Files: map[string]string{
			"cfg.go": `// gogenconf:identity downloadsd
// gogenconf:version 1
package cfg
type Auth struct {
	APIToken string ` + "`gogenconf:\"sensitive\"`" + `
}
type Service struct {
	MaxParallel int
}
type Config struct {
	Service Service
	Auth    Auth
}
`,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	modelPolicy := gogenconf.NewPolicyEnvelope()
	modelPolicy.RequireDeniedStrings("auth.api_token", []string{"secret-leak-999"}, "auth-guard")
	secretDoc, err := gogenconf.ParseNamed(strings.NewReader(`config for downloadsd version 1
auth api_token "secret-leak-999"
`), "user.conf")
	if err != nil {
		t.Fatal(err)
	}
	_, err = gogenconf.ComposeModelWithPolicy(model, []gogenconf.SourceLayer{{Name: "user", Document: secretDoc}}, gogenconf.CompositionOptions{}, modelPolicy)
	if err == nil || strings.Contains(err.Error(), "secret-leak-999") || !strings.Contains(err.Error(), "[REDACTED]") {
		t.Fatalf("expected automatic redacted error from ComposeModelWithPolicy, got %v", err)
	}
}

func TestGeneratedRuntimeConstraintsZeroGogenconfDependency(t *testing.T) {
	dir := t.TempDir()
	files, err := codegen.GenerateRuntime(codegen.RuntimeOptions{
		Package: "appcfg",
		Capabilities: []codegen.Capability{
			codegen.CapabilityDocument,
			codegen.CapabilityExpr,
			codegen.CapabilityParser,
			codegen.CapabilityFormatter,
			codegen.CapabilityCompose,
			codegen.CapabilityConstraints,
		},
	})
	if err != nil {
		t.Fatalf("GenerateRuntime failed: %v", err)
	}
	if err := files.WriteToDir(dir); err != nil {
		t.Fatalf("WriteToDir failed: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/downloadsdconsumer\n\ngo 1.25.0\n"), 0644); err != nil {
		t.Fatal(err)
	}
	consumerTest := `package appcfg_test

import (
	"strings"
	"testing"

	"example.com/downloadsdconsumer"
)

func TestDownloadsdPolicyIsolation(t *testing.T) {
	defaultsDoc, err := appcfg.ParseNamed(strings.NewReader("config for downloadsd version 1\nservice {\n    max_parallel 4\n    tier standard\n}\n"), "00-defaults.ggc")
	if err != nil {
		t.Fatal(err)
	}
	sysDoc, err := appcfg.ParseNamed(strings.NewReader("config for downloadsd version 1\nservice max_parallel 8\n"), "10-system.ggc")
	if err != nil {
		t.Fatal(err)
	}
	userBadDoc, err := appcfg.ParseNamed(strings.NewReader("config for downloadsd version 1\nservice max_parallel 32\n"), "99-user.ggc")
	if err != nil {
		t.Fatal(err)
	}

	policy := appcfg.NewPolicyEnvelope()
	policy.RequireMaxInt("service.max_parallel", 16, "system-policy")

	_, err = appcfg.ComposeWithPolicy([]appcfg.SourceLayer{
		{Name: "defaults", Document: defaultsDoc, Trusted: true},
		{Name: "system", Document: sysDoc, Trusted: true},
		{Name: "user", Document: userBadDoc, Trusted: false},
	}, appcfg.CompositionOptions{ExpectedIdentity: "downloadsd", MaxVersion: 1}, policy)
	if err == nil || !strings.Contains(err.Error(), "99-user.ggc") || !strings.Contains(err.Error(), "exceeds trusted maximum limit 16") {
		t.Fatalf("expected source-aware policy failure from untrusted user layer, got %v", err)
	}
}
`
	if err := os.WriteFile(filepath.Join(dir, "policy_consumer_test.go"), []byte(consumerTest), 0644); err != nil {
		t.Fatal(err)
	}

	depsCmd := exec.Command("go", "list", "-deps", "./...")
	depsCmd.Dir = dir
	depsOut, err := depsCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("go list -deps failed: %v\n%s", err, depsOut)
	}
	if strings.Contains(string(depsOut), "github.com/arran4/gogenconf") {
		t.Fatalf("standalone consumer illegally depends on gogenconf:\n%s", depsOut)
	}

	testCmd := exec.Command("go", "test", "-count=1", "./...")
	testCmd.Dir = dir
	if out, err := testCmd.CombinedOutput(); err != nil {
		t.Fatalf("standalone consumer test failed: %v\n%s", err, out)
	}
}

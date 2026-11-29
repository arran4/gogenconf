package codegen_test

import (
	"context"
	"fmt"
	"strings"
	"testing"

	appconfig_static "github.com/arran4/gogenconf/examples/generated/appconfig/appconfig"
	nativeconfig_static "github.com/arran4/gogenconf/examples/generated/appconfig/nativeconfig"
)

const prodScalarInput = `config_version 2

service {
    endpoint "https://api.internal.net"
    api_key "secret-service-token-12345"
}
`

var prodScalarBytes = []byte(prodScalarInput)

func makeProdRepeatedInput(count int) string {
	var sb strings.Builder
	sb.WriteString("config_version 2\n\nservice {\n    endpoint \"https://api.internal.net\"\n    api_key \"secret-service-token-12345\"\n}\n")
	for i := 0; i < count; i++ {
		sb.WriteString(fmt.Sprintf("worker worker-%02d {\n    concurrency 8\n}\n", i))
	}
	return sb.String()
}

var prodRepeatedInput = makeProdRepeatedInput(50)
var prodRepeatedBytes = []byte(prodRepeatedInput)

// BenchmarkProductionStatic_Parse_Scalars measures standalone native parser throughput on scalar sections.
func BenchmarkProductionStatic_Parse_Scalars(b *testing.B) {
	b.ReportAllocs()
	b.SetBytes(int64(len(prodScalarBytes)))
	for i := 0; i < b.N; i++ {
		doc, err := nativeconfig_static.Parse(strings.NewReader(prodScalarInput))
		if err != nil {
			b.Fatal(err)
		}
		_ = doc
	}
}

// BenchmarkProductionStatic_DecodeOnly_Scalars measures static typed decoding from pre-parsed AST.
func BenchmarkProductionStatic_DecodeOnly_Scalars(b *testing.B) {
	doc, err := nativeconfig_static.Parse(strings.NewReader(prodScalarInput))
	if err != nil {
		b.Fatal(err)
	}
	ctx := context.Background()
	b.ResetTimer()
	b.ReportAllocs()

	for i := 0; i < b.N; i++ {
		cfg, err := appconfig_static.Resolve(ctx, doc, nil, nil)
		if err != nil {
			b.Fatal(err)
		}
		_ = cfg
	}
}

// BenchmarkProductionStatic_EndToEnd_Scalars measures complete configuration loading including
// parsing, transactional document copy, and validation.
func BenchmarkProductionStatic_EndToEnd_Scalars(b *testing.B) {
	ctx := context.Background()
	b.ReportAllocs()
	b.SetBytes(int64(len(prodScalarBytes)))

	for i := 0; i < b.N; i++ {
		cfg, _, err := appconfig_static.LoadBytes(ctx, prodScalarBytes)
		if err != nil {
			b.Fatal(err)
		}
		_ = cfg
	}
}

// BenchmarkProductionStatic_Parse_Repeated_50 measures parsing of 50 repeated worker sections.
func BenchmarkProductionStatic_Parse_Repeated_50(b *testing.B) {
	b.ReportAllocs()
	b.SetBytes(int64(len(prodRepeatedBytes)))
	for i := 0; i < b.N; i++ {
		doc, err := nativeconfig_static.Parse(strings.NewReader(prodRepeatedInput))
		if err != nil {
			b.Fatal(err)
		}
		_ = doc
	}
}

// BenchmarkProductionStatic_DecodeOnly_Repeated_50 measures static typed decoding of 50 repeated objects.
func BenchmarkProductionStatic_DecodeOnly_Repeated_50(b *testing.B) {
	doc, err := nativeconfig_static.Parse(strings.NewReader(prodRepeatedInput))
	if err != nil {
		b.Fatal(err)
	}
	ctx := context.Background()
	b.ResetTimer()
	b.ReportAllocs()

	for i := 0; i < b.N; i++ {
		cfg, err := appconfig_static.Resolve(ctx, doc, nil, nil)
		if err != nil {
			b.Fatal(err)
		}
		_ = cfg
	}
}

// BenchmarkProductionStatic_EndToEnd_Repeated_50 measures complete configuration loading of 50 repeated objects.
func BenchmarkProductionStatic_EndToEnd_Repeated_50(b *testing.B) {
	ctx := context.Background()
	b.ReportAllocs()
	b.SetBytes(int64(len(prodRepeatedBytes)))

	for i := 0; i < b.N; i++ {
		cfg, _, err := appconfig_static.LoadBytes(ctx, prodRepeatedBytes)
		if err != nil {
			b.Fatal(err)
		}
		_ = cfg
	}
}

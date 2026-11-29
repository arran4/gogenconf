package codegen

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"strconv"
	"strings"
	"time"

	m "github.com/arran4/gogenconf"
)

// TypeKind identifies the category of Go type configured in the schema.
type TypeKind string

const (
	TypeKindString   TypeKind = "string"
	TypeKindBool     TypeKind = "bool"
	TypeKindInt      TypeKind = "int"
	TypeKindUint     TypeKind = "uint"
	TypeKindFloat    TypeKind = "float"
	TypeKindDuration TypeKind = "duration"
	TypeKindBytes    TypeKind = "bytes"
	TypeKindCustom   TypeKind = "custom"
)

// TypeInfo provides parsed metadata about a schema field's Go type.
type TypeInfo struct {
	GoType   string
	Kind     TypeKind
	ElemType string
	KeyType  string
	IsSlice  bool
	IsMap    bool
	IsPtr    bool
	// Element retains the complete type-directed shape of a collection member.
	Element *TypeInfo
}

// ClassifyType inspects and categorizes a Go type expression for code generation.
func ClassifyType(goType string) (TypeInfo, error) {
	if keyType, elemType, ok := m.ParseMapType(goType); ok {
		if _, err := ClassifyType(keyType); err != nil {
			return TypeInfo{}, fmt.Errorf("invalid map key type in %q: %w", goType, err)
		}
		elemInfo, err := ClassifyType(elemType)
		if err != nil {
			return TypeInfo{}, fmt.Errorf("invalid map value type in %q: %w", goType, err)
		}
		return TypeInfo{
			GoType:   "map[" + keyType + "]" + elemType,
			Kind:     elemInfo.Kind,
			ElemType: elemType,
			KeyType:  keyType,
			IsMap:    true,
			Element:  &elemInfo,
		}, nil
	}

	expr, err := parser.ParseExpr(goType)
	if err != nil {
		return TypeInfo{}, fmt.Errorf("invalid Go type %q: %w", goType, err)
	}

	return classifyExpr(expr, goType)
}

func classifyExpr(expr ast.Expr, goType string) (TypeInfo, error) {
	if star, ok := expr.(*ast.StarExpr); ok {
		child, err := classifyExpr(star.X, typeExprString(star.X))
		if err != nil {
			return TypeInfo{}, err
		}
		child.GoType, child.IsPtr = goType, true
		return child, nil
	}

	if arr, ok := expr.(*ast.ArrayType); ok {
		if arr.Len != nil {
			return TypeInfo{}, fmt.Errorf("unsupported fixed-length array %q", goType)
		}
		// Special case: []byte
		if ident, ok := arr.Elt.(*ast.Ident); ok && ident.Name == "byte" {
			return TypeInfo{GoType: goType, Kind: TypeKindBytes, ElemType: "byte"}, nil
		}
		elemGoType := typeExprString(arr.Elt)
		elemInfo, err := classifyExpr(arr.Elt, elemGoType)
		if err != nil {
			return TypeInfo{}, err
		}
		return TypeInfo{
			GoType:   goType,
			Kind:     elemInfo.Kind,
			ElemType: elemGoType,
			IsSlice:  true,
			Element:  &elemInfo,
		}, nil
	}

	switch node := expr.(type) {
	case *ast.Ident:
		switch node.Name {
		case "string":
			return TypeInfo{GoType: goType, Kind: TypeKindString, ElemType: node.Name}, nil
		case "bool":
			return TypeInfo{GoType: goType, Kind: TypeKindBool, ElemType: node.Name}, nil
		case "int", "int8", "int16", "int32", "int64":
			return TypeInfo{GoType: goType, Kind: TypeKindInt, ElemType: node.Name}, nil
		case "uint", "uint8", "uint16", "uint32", "uint64", "uintptr":
			return TypeInfo{GoType: goType, Kind: TypeKindUint, ElemType: node.Name}, nil
		case "float32", "float64":
			return TypeInfo{GoType: goType, Kind: TypeKindFloat, ElemType: node.Name}, nil
		case "byte":
			return TypeInfo{GoType: goType, Kind: TypeKindUint, ElemType: node.Name}, nil
		default:
			if !ast.IsExported(node.Name) {
				return TypeInfo{}, fmt.Errorf("unsupported type mapping %s", goType)
			}
			// Named application type identifier
			return TypeInfo{GoType: goType, Kind: TypeKindCustom, ElemType: node.Name}, nil
		}

	case *ast.SelectorExpr:
		if pkg, ok := node.X.(*ast.Ident); ok {
			if pkg.Name == "time" && node.Sel.Name == "Duration" {
				return TypeInfo{GoType: goType, Kind: TypeKindDuration, ElemType: "time.Duration"}, nil
			}
			// Qualified custom type e.g. mypkg.MyType
			return TypeInfo{GoType: goType, Kind: TypeKindCustom, ElemType: pkg.Name + "." + node.Sel.Name}, nil
		}
		return TypeInfo{}, fmt.Errorf("unsupported qualified type %q", goType)

	default:
		return TypeInfo{}, fmt.Errorf("unsupported type mapping %q", goType)
	}
}

func typeExprString(expr ast.Expr) string {
	var b bytes.Buffer
	if err := format.Node(&b, token.NewFileSet(), expr); err != nil {
		return ""
	}
	return b.String()
}

// ValidateExprDefault checks that a Schema default Expr matches the syntax expected by the type.
func ValidateExprDefault(ti TypeInfo, expr m.Expr) error {
	return ValidateExprDefaultPath(ti, "", expr)
}

// ValidateExprDefaultPath checks that a Schema default Expr matches the syntax expected by ti,
// reporting errors anchored at fieldPath when provided.
func ValidateExprDefaultPath(ti TypeInfo, fieldPath string, expr m.Expr) error {
	prefixErr := func(p, msg string) error {
		if p == "" {
			return fmt.Errorf("%s", msg)
		}
		return fmt.Errorf("%s: %s", p, msg)
	}
	if expr == nil {
		return nil
	}
	if ti.IsMap {
		switch v := expr.(type) {
		case m.Map:
			elemInfo, err := ClassifyType(ti.ElemType)
			if err != nil {
				return prefixErr(fieldPath, err.Error())
			}
			for _, en := range v.Entries {
				if en.Key == "" {
					return prefixErr(fieldPath, "empty key in map default")
				}
				entryPath := en.Key
				if fieldPath != "" {
					entryPath = fieldPath + "." + en.Key
				}
				if en.Value == nil {
					return prefixErr(entryPath, "nil entry value in map default")
				}
				if _, isCall := en.Value.(m.Call); isCall {
					return prefixErr(entryPath, "unsupported expression in map default")
				}
				if _, isCallPtr := en.Value.(*m.Call); isCallPtr {
					return prefixErr(entryPath, "unsupported expression in map default")
				}
				if err := ValidateExprDefaultPath(elemInfo, entryPath, en.Value); err != nil {
					return err
				}
			}
			return nil
		case *m.Map:
			if v == nil {
				return nil
			}
			return ValidateExprDefaultPath(ti, fieldPath, *v)
		default:
			return prefixErr(fieldPath, "literal or non-map default is unsupported for map fields")
		}
	}
	if ti.IsSlice {
		switch v := expr.(type) {
		case m.List:
			elemInfo := TypeInfo{Kind: ti.Kind, GoType: ti.ElemType, ElemType: ti.ElemType}
			if ti.Element != nil {
				elemInfo = *ti.Element
			}
			for _, item := range v.Items {
				if err := ValidateExprDefaultPath(elemInfo, fieldPath, item); err != nil {
					return err
				}
			}
			return nil
		case *m.List:
			if v == nil {
				return nil
			}
			return ValidateExprDefaultPath(ti, fieldPath, *v)
		}
	}
	if lit, ok := literalValue(expr); ok {
		if err := ValidateTypeDefault(ti, lit); err != nil {
			return prefixErr(fieldPath, err.Error())
		}
		return nil
	}
	return nil
}

// ValidateTypeDefault checks that a literal default matches the syntax expected by the type.
func ValidateTypeDefault(ti TypeInfo, val string) error {
	if ti.IsMap {
		return nil
	}
	if ti.IsSlice {
		if val == "" {
			return nil
		}
		parts := strings.Split(val, ",")
		elemTi := TypeInfo{Kind: ti.Kind, GoType: ti.ElemType}
		for _, p := range parts {
			if err := ValidateTypeDefault(elemTi, strings.TrimSpace(p)); err != nil {
				return err
			}
		}
		return nil
	}

	switch ti.Kind {
	case TypeKindBool:
		if _, err := strconv.ParseBool(val); err != nil {
			return fmt.Errorf("invalid boolean default %q: %w", val, err)
		}
	case TypeKindInt:
		if _, err := strconv.ParseInt(val, 0, typeBitSize(ti)); err != nil {
			return fmt.Errorf("invalid integer default %q: %w", val, err)
		}
	case TypeKindUint:
		if _, err := strconv.ParseUint(val, 0, typeBitSize(ti)); err != nil {
			return fmt.Errorf("invalid unsigned integer default %q: %w", val, err)
		}
	case TypeKindFloat:
		if _, err := strconv.ParseFloat(val, typeBitSize(ti)); err != nil {
			return fmt.Errorf("invalid float default %q: %w", val, err)
		}
	case TypeKindDuration:
		if _, err := time.ParseDuration(val); err != nil {
			return fmt.Errorf("invalid duration default %q: %w", val, err)
		}
	}
	return nil
}

func typeBitSize(ti TypeInfo) int {
	t := ti.ElemType
	if t == "" {
		t = ti.GoType
	}
	switch t {
	case "int8", "uint8", "byte":
		return 8
	case "int16", "uint16":
		return 16
	case "int32", "uint32", "float32":
		return 32
	case "int64", "uint64", "float64":
		return 64
	default:
		return strconv.IntSize
	}
}

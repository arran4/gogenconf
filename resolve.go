package gogenconf

import (
	"context"
	"encoding"
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ConfigDecoder opts a named type into custom string decoding without reflection.
type ConfigDecoder interface {
	DecodeConfig(val string) error
}

// ConfigSanitizer opts a named type into sanitization/normalization lifecycle hooks.
type ConfigSanitizer interface {
	SanitizeConfig() error
}

// ConfigValidator opts a named type into validation lifecycle hooks.
type ConfigValidator interface {
	ValidateConfig() error
}

type Resolver func(context.Context, *Registry, []Expr) (any, error)
type Registry struct {
	mu        sync.RWMutex
	resolvers map[string]map[reflect.Type]Resolver
}

func NewRegistry() *Registry { return &Registry{resolvers: map[string]map[reflect.Type]Resolver{}} }
func (r *Registry) Register(name string, result any, resolver Resolver) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if resolver == nil {
		return fmt.Errorf("resolver cannot be nil")
	}
	if r.resolvers == nil {
		r.resolvers = map[string]map[reflect.Type]Resolver{}
	}
	t := reflect.TypeOf(result)
	if t == nil {
		return fmt.Errorf("resolver result type cannot be nil")
	}
	if r.resolvers[name] == nil {
		r.resolvers[name] = map[reflect.Type]Resolver{}
	}
	if r.resolvers[name][t] != nil {
		return fmt.Errorf("resolver %q for %s already registered", name, t)
	}
	r.resolvers[name][t] = resolver
	return nil
}
func Resolve[T any](ctx context.Context, r *Registry, expr Expr) (T, error) {
	var zero T
	v, err := r.ResolveAs(ctx, expr, reflect.TypeFor[T]())
	if err != nil {
		return zero, err
	}
	typed, ok := v.(T)
	if !ok {
		return zero, fmt.Errorf("resolver returned %T, expected %T", v, zero)
	}
	if s, ok := any(&typed).(ConfigSanitizer); ok {
		if err := s.SanitizeConfig(); err != nil {
			return zero, fmt.Errorf("sanitization failed: %w", err)
		}
	}
	if val, ok := any(&typed).(ConfigValidator); ok {
		if err := val.ValidateConfig(); err != nil {
			return zero, fmt.Errorf("validation failed: %w", err)
		}
	}
	return typed, nil
}
func (r *Registry) ResolveAs(ctx context.Context, expr Expr, want reflect.Type) (any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if r == nil {
		return nil, fmt.Errorf("nil resolver registry")
	}
	switch e := expr.(type) {
	case Literal:
		r.mu.RLock()
		fn := r.resolvers[""][want]
		r.mu.RUnlock()
		if fn != nil {
			return fn(ctx, r, []Expr{e})
		}
		return literalAs(e.Value, want)
	case *Literal:
		return r.ResolveAs(ctx, *e, want)
	case Call:
		r.mu.RLock()
		byType := r.resolvers[e.Name]
		if byType == nil {
			r.mu.RUnlock()
			return nil, fmt.Errorf("unknown declarer %q", e.Name)
		}
		resolver := byType[want]
		if resolver == nil {
			if want != reflect.TypeFor[string]() && want.Kind() == reflect.String && byType[reflect.TypeFor[string]()] != nil {
				resolver = byType[reflect.TypeFor[string]()]
			} else if want != reflect.TypeFor[[]byte]() && want.Kind() == reflect.Slice && want.Elem().Kind() == reflect.Uint8 && byType[reflect.TypeFor[[]byte]()] != nil {
				resolver = byType[reflect.TypeFor[[]byte]()]
			}
		}
		r.mu.RUnlock()
		if resolver == nil {
			return nil, fmt.Errorf("declarer %q does not support result type %s", e.Name, want)
		}
		value, err := resolver(ctx, r, e.Args)
		if err != nil {
			return nil, err
		}
		if reflect.TypeOf(value) != want {
			return nil, fmt.Errorf("declarer returned incorrect result type")
		}
		return value, nil
	case *Call:
		return r.ResolveAs(ctx, *e, want)
	case List:
		if want == nil || want.Kind() != reflect.Slice {
			return nil, fmt.Errorf("list literal does not match target type %s", want)
		}
		slice := reflect.MakeSlice(want, len(e.Items), len(e.Items))
		elemType := want.Elem()
		for i, item := range e.Items {
			val, err := r.ResolveAs(ctx, item, elemType)
			if err != nil {
				return nil, fmt.Errorf("item %d: %w", i, err)
			}
			slice.Index(i).Set(reflect.ValueOf(val))
		}
		return slice.Interface(), nil
	case *List:
		if e == nil {
			return reflect.Zero(want).Interface(), nil
		}
		return r.ResolveAs(ctx, *e, want)
	case Map:
		if want == nil || want.Kind() != reflect.Map {
			return nil, fmt.Errorf("map literal does not match target type %s", want)
		}
		mp := reflect.MakeMapWithSize(want, len(e.Entries))
		keyType := want.Key()
		valType := want.Elem()
		for _, entry := range e.Entries {
			kVal, err := convertString(entry.Key, keyType)
			if err != nil {
				return nil, fmt.Errorf("map key %q: %w", entry.Key, err)
			}
			vVal, err := r.ResolveAs(ctx, entry.Value, valType)
			if err != nil {
				return nil, fmt.Errorf("map entry %q: %w", entry.Key, err)
			}
			mp.SetMapIndex(reflect.ValueOf(kVal), reflect.ValueOf(vVal))
		}
		return mp.Interface(), nil
	case *Map:
		if e == nil {
			return reflect.Zero(want).Interface(), nil
		}
		return r.ResolveAs(ctx, *e, want)
	default:
		return nil, fmt.Errorf("unsupported expression %T", expr)
	}
}
func literalAs(value string, want reflect.Type) (any, error) {
	return convertString(value, want)
}

func convertString(value string, want reflect.Type) (any, error) {
	if want == nil {
		return nil, fmt.Errorf("nil target type")
	}
	switch want {
	case reflect.TypeFor[string]():
		return value, nil
	case reflect.TypeFor[[]byte]():
		return []byte(value), nil
	case reflect.TypeFor[bool]():
		b, err := strconv.ParseBool(value)
		if err != nil {
			return nil, fmt.Errorf("invalid boolean %q", value)
		}
		return b, nil
	case reflect.TypeFor[time.Duration]():
		d, err := time.ParseDuration(value)
		if err != nil {
			return nil, fmt.Errorf("invalid duration %q: %w", value, err)
		}
		return d, nil
	}

	// Check ConfigDecoder interface
	if reflect.PointerTo(want).Implements(reflect.TypeFor[ConfigDecoder]()) {
		target := reflect.New(want)
		if err := target.Interface().(ConfigDecoder).DecodeConfig(value); err != nil {
			return nil, err
		}
		return target.Elem().Interface(), nil
	}

	// External opaque types like *regexp.Regexp or regexp.Regexp must never
	// be implicitly inferred via encoding.TextUnmarshaler.
	if want.String() == "regexp.Regexp" || want.String() == "*regexp.Regexp" {
		return nil, fmt.Errorf("type %s requires an explicit registered parser", want)
	}

	// Check encoding.TextUnmarshaler interface
	if reflect.PointerTo(want).Implements(reflect.TypeFor[encoding.TextUnmarshaler]()) {
		target := reflect.New(want)
		if err := target.Interface().(encoding.TextUnmarshaler).UnmarshalText([]byte(value)); err != nil {
			return nil, err
		}
		return target.Elem().Interface(), nil
	}

	// Pointer types
	if want.Kind() == reflect.Pointer {
		elemType := want.Elem()
		elem, err := convertString(value, elemType)
		if err != nil {
			return nil, err
		}
		ptr := reflect.New(elemType)
		ptr.Elem().Set(reflect.ValueOf(elem))
		return ptr.Convert(want).Interface(), nil
	}

	// Slices
	if want.Kind() == reflect.Slice {
		elemType := want.Elem()
		if value == "" {
			return reflect.MakeSlice(want, 0, 0).Interface(), nil
		}
		parts := strings.Split(value, ",")
		slice := reflect.MakeSlice(want, len(parts), len(parts))
		for i, part := range parts {
			part = strings.TrimSpace(part)
			elem, err := convertString(part, elemType)
			if err != nil {
				return nil, err
			}
			slice.Index(i).Set(reflect.ValueOf(elem))
		}
		return slice.Interface(), nil
	}

	// Signed integers
	switch want.Kind() {
	case reflect.Int:
		v, err := strconv.ParseInt(value, 0, 0)
		if err != nil {
			return nil, fmt.Errorf("invalid integer %q", value)
		}
		return reflect.ValueOf(int(v)).Convert(want).Interface(), nil
	case reflect.Int8:
		v, err := strconv.ParseInt(value, 0, 8)
		if err != nil {
			return nil, fmt.Errorf("invalid int8 %q", value)
		}
		return reflect.ValueOf(int8(v)).Convert(want).Interface(), nil
	case reflect.Int16:
		v, err := strconv.ParseInt(value, 0, 16)
		if err != nil {
			return nil, fmt.Errorf("invalid int16 %q", value)
		}
		return reflect.ValueOf(int16(v)).Convert(want).Interface(), nil
	case reflect.Int32:
		v, err := strconv.ParseInt(value, 0, 32)
		if err != nil {
			return nil, fmt.Errorf("invalid int32 %q", value)
		}
		return reflect.ValueOf(int32(v)).Convert(want).Interface(), nil
	case reflect.Int64:
		v, err := strconv.ParseInt(value, 0, 64)
		if err != nil {
			return nil, fmt.Errorf("invalid int64 %q", value)
		}
		return reflect.ValueOf(v).Convert(want).Interface(), nil

	// Unsigned integers
	case reflect.Uint:
		v, err := strconv.ParseUint(value, 0, 0)
		if err != nil {
			return nil, fmt.Errorf("invalid unsigned integer %q", value)
		}
		return reflect.ValueOf(uint(v)).Convert(want).Interface(), nil
	case reflect.Uint8:
		v, err := strconv.ParseUint(value, 0, 8)
		if err != nil {
			return nil, fmt.Errorf("invalid uint8 %q", value)
		}
		return reflect.ValueOf(uint8(v)).Convert(want).Interface(), nil
	case reflect.Uint16:
		v, err := strconv.ParseUint(value, 0, 16)
		if err != nil {
			return nil, fmt.Errorf("invalid uint16 %q", value)
		}
		return reflect.ValueOf(uint16(v)).Convert(want).Interface(), nil
	case reflect.Uint32:
		v, err := strconv.ParseUint(value, 0, 32)
		if err != nil {
			return nil, fmt.Errorf("invalid uint32 %q", value)
		}
		return reflect.ValueOf(uint32(v)).Convert(want).Interface(), nil
	case reflect.Uint64:
		v, err := strconv.ParseUint(value, 0, 64)
		if err != nil {
			return nil, fmt.Errorf("invalid uint64 %q", value)
		}
		return reflect.ValueOf(v).Convert(want).Interface(), nil

	// Floating point
	case reflect.Float32:
		v, err := strconv.ParseFloat(value, 32)
		if err != nil {
			return nil, fmt.Errorf("invalid float32 %q", value)
		}
		return reflect.ValueOf(float32(v)).Convert(want).Interface(), nil
	case reflect.Float64:
		v, err := strconv.ParseFloat(value, 64)
		if err != nil {
			return nil, fmt.Errorf("invalid float64 %q", value)
		}
		return reflect.ValueOf(v).Convert(want).Interface(), nil

	// Underlying string or bool
	case reflect.String:
		return reflect.ValueOf(value).Convert(want).Interface(), nil
	case reflect.Bool:
		b, err := strconv.ParseBool(value)
		if err != nil {
			return nil, fmt.Errorf("invalid boolean %q", value)
		}
		return reflect.ValueOf(b).Convert(want).Interface(), nil
	}

	return nil, fmt.Errorf("literal does not support result type %s", want)
}

// NewStandardRegistry provides a caller-owned registry with the built-in local
// declarers. It can be extended without changing the AST or parser.
func NewStandardRegistry() (*Registry, error) {
	r := NewRegistry()
	envName := func(ctx context.Context, r *Registry, args []Expr) (string, error) {
		if len(args) != 1 {
			return "", fmt.Errorf("from_env expects 1 argument")
		}
		name, err := Resolve[string](ctx, r, args[0])
		if err != nil {
			return "", err
		}
		return name, nil
	}
	if err := r.Register("from_env", "", func(ctx context.Context, r *Registry, args []Expr) (any, error) {
		name, err := envName(ctx, r, args)
		if err != nil {
			return nil, err
		}
		value, present := os.LookupEnv(name)
		if !present {
			return nil, fmt.Errorf("from_env: variable is not set")
		}
		return value, nil
	}); err != nil {
		return nil, err
	}
	if err := r.Register("from_env", []byte(nil), func(ctx context.Context, r *Registry, args []Expr) (any, error) {
		name, err := envName(ctx, r, args)
		if err != nil {
			return nil, err
		}
		value, present := os.LookupEnv(name)
		if !present {
			return nil, fmt.Errorf("from_env: variable is not set")
		}
		return []byte(value), nil
	}); err != nil {
		return nil, err
	}
	if err := r.Register("from_file", "", func(ctx context.Context, r *Registry, args []Expr) (any, error) {
		if len(args) != 1 {
			return nil, fmt.Errorf("from_file expects 1 argument")
		}
		path, err := Resolve[string](ctx, r, args[0])
		if err != nil {
			return nil, err
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("from_file: cannot read source")
		}
		return string(b), nil
	}); err != nil {
		return nil, err
	}
	if err := r.Register("from_file", []byte(nil), func(ctx context.Context, r *Registry, args []Expr) (any, error) {
		if len(args) != 1 {
			return nil, fmt.Errorf("from_file expects 1 argument")
		}
		path, err := Resolve[string](ctx, r, args[0])
		if err != nil {
			return nil, err
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("from_file: cannot read source")
		}
		return b, nil
	}); err != nil {
		return nil, err
	}
	jsonResolver := func(ctx context.Context, r *Registry, args []Expr) (string, error) {
		if len(args) != 2 {
			return "", fmt.Errorf("from_json_file expects 2 arguments")
		}
		path, err := Resolve[string](ctx, r, args[0])
		if err != nil {
			return "", err
		}
		selector, err := Resolve[string](ctx, r, args[1])
		if err != nil {
			return "", err
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return "", fmt.Errorf("from_json_file: cannot read source")
		}
		var value any
		if err := json.Unmarshal(b, &value); err != nil {
			return "", fmt.Errorf("from_json_file: invalid JSON")
		}
		for _, part := range strings.Split(strings.TrimPrefix(selector, "."), ".") {
			if part == "" {
				continue
			}
			object, ok := value.(map[string]any)
			if !ok {
				return "", fmt.Errorf("from_json_file: selector does not traverse an object")
			}
			var exists bool
			value, exists = object[part]
			if !exists {
				return "", fmt.Errorf("from_json_file: selector not found")
			}
		}
		if value == nil {
			return "", fmt.Errorf("from_json_file resolved to null value")
		}
		return fmt.Sprint(value), nil
	}
	if err := r.Register("from_json_file", "", func(ctx context.Context, r *Registry, args []Expr) (any, error) { return jsonResolver(ctx, r, args) }); err != nil {
		return nil, err
	}
	if err := r.Register("from_json_file", []byte(nil), func(ctx context.Context, r *Registry, args []Expr) (any, error) {
		v, e := jsonResolver(ctx, r, args)
		return []byte(v), e
	}); err != nil {
		return nil, err
	}
	// Kept solely as a compatibility alias for legacy documents. New
	// documents use the composable spelling from_file(from_env(NAME)).
	for _, result := range []any{"", []byte(nil)} {
		result := result
		if err := r.Register("from_env_file", result, func(ctx context.Context, r *Registry, args []Expr) (any, error) {
			if len(args) != 1 {
				return nil, fmt.Errorf("from_env_file expects 1 argument")
			}
			return r.ResolveAs(ctx, Call{Name: "from_file", Args: []Expr{Call{Name: "from_env", Args: args}}}, reflect.TypeOf(result))
		}); err != nil {
			return nil, err
		}
	}
	return r, nil
}

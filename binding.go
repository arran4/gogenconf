package gogenconf

import (
	"context"
	"errors"
)

type LookupEnv func(string) (string, bool)

func lastItemEntry(items []Item, key string) (Entry, bool) {
	for i := len(items) - 1; i >= 0; i-- {
		if e, ok := items[i].(Entry); ok && e.Key == key {
			return e, true
		}
	}
	return Entry{}, false
}

// BindingValue encodes precedence explicitly: authored document, compatibility
// environment, schema default. Enriched defaults retain transient provenance.
func BindingValue(d *Document, section, key string, fallback Expr, env string, nonempty bool, lookup LookupEnv) Expr {
	var entry Entry
	var present bool
	if section == "" {
		if d != nil {
			entry, present = lastItemEntry(d.Items, key)
		}
	} else if d != nil {
		if s := d.Section(section); s != nil {
			entry, present = lastItemEntry(s.Items, key)
		}
	}
	return bindingEntryValue(entry, present, fallback, env, nonempty, lookup)
}

// SectionBindingValue applies the same authored/environment/default precedence
// inside a nested native object. Generated static decoders use this narrow
// helper rather than flattening recursive document paths.
func SectionBindingValue(s *Section, key string, fallback Expr, env string, nonempty bool, lookup LookupEnv) Expr {
	var entry Entry
	var present bool
	if s != nil {
		entry, present = lastItemEntry(s.Items, key)
	}
	return bindingEntryValue(entry, present, fallback, env, nonempty, lookup)
}

func bindingEntryValue(entry Entry, present bool, fallback Expr, env string, nonempty bool, lookup LookupEnv) Expr {
	if present && entry.Value != nil && !entry.Defaulted {
		return entry.Value
	}
	if lookup != nil && env != "" {
		if value, ok := lookup(env); ok && (!nonempty || value != "") {
			return Literal{Value: value, Origin: OriginDefaulted}
		}
	}
	if present && entry.Value != nil {
		return entry.Value
	}
	return CloneExpr(fallback)
}

// ResolveField prevents a registered service error from disclosing a sensitive
// value through generated binders or providers while producing a structured ConfigError.
func ResolveField[T any](ctx context.Context, r *Registry, e Expr, path string, sensitive bool) (T, error) {
	v, err := Resolve[T](ctx, r, e)
	if err != nil {
		var zero T
		cause := err
		if sensitive {
			cause = errors.New("source resolution failed")
		}
		return zero, &ConfigError{
			Stage:  StageResolve,
			Path:   path,
			Source: SpanOf(e),
			Err:    cause,
		}
	}
	return v, nil
}

func FieldProvider[T any](r *Registry, e Expr, path string, sensitive bool) Provider[T] {
	e = CloneExpr(e)
	return ProviderFunc[T](func(ctx context.Context) (T, error) { return ResolveField[T](ctx, r, e, path, sensitive) })
}

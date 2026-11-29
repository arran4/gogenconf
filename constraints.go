package gogenconf

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// ConstraintKind identifies the type of policy constraint.
type ConstraintKind string

const (
	ConstraintKindMaxInt         ConstraintKind = "max_int"
	ConstraintKindMinInt         ConstraintKind = "min_int"
	ConstraintKindAllowedStrings ConstraintKind = "allowed_strings"
	ConstraintKindDeniedStrings  ConstraintKind = "denied_strings"
	ConstraintKindSystemOnly     ConstraintKind = "system_only"
	ConstraintKindRequired       ConstraintKind = "required"
)

// Constraint represents an immutable boundary enforced across composition layers.
type Constraint struct {
	Path       string         // e.g. "service.max_parallel" or "service.storage.path"
	Kind       ConstraintKind // max_int, min_int, allowed_strings, denied_strings, system_only, required
	IntValue   int64          // numeric threshold
	StringList []string       // allowed/denied strings
	EnforcedBy string         // identity of trusted layer or policy authority
	Sensitive  bool           // whether the field value is sensitive and should be redacted in errors
}

// PolicyEnvelope manages trusted constraints and enforces them against composed documents.
type PolicyEnvelope struct {
	Constraints      []Constraint
	SystemOnlyPaths  map[string]string // path -> enforcedBy
	SensitivePaths   map[string]bool   // path -> true
	CustomValidators []func(effective *Document) error
}

// NewPolicyEnvelope creates an empty policy envelope.
func NewPolicyEnvelope() *PolicyEnvelope {
	return &PolicyEnvelope{
		SystemOnlyPaths: make(map[string]string),
		SensitivePaths:  make(map[string]bool),
	}
}

// RequireMaxInt adds an upper bound constraint on an integer configuration path.
func (p *PolicyEnvelope) RequireMaxInt(path string, maxVal int64, enforcedBy string) {
	p.Constraints = append(p.Constraints, Constraint{
		Path:       path,
		Kind:       ConstraintKindMaxInt,
		IntValue:   maxVal,
		EnforcedBy: enforcedBy,
		Sensitive:  p.SensitivePaths[path],
	})
}

// RequireMinInt adds a lower bound constraint on an integer configuration path.
func (p *PolicyEnvelope) RequireMinInt(path string, minVal int64, enforcedBy string) {
	p.Constraints = append(p.Constraints, Constraint{
		Path:       path,
		Kind:       ConstraintKindMinInt,
		IntValue:   minVal,
		EnforcedBy: enforcedBy,
		Sensitive:  p.SensitivePaths[path],
	})
}

// RequireAllowedStrings restricts a scalar string or list of strings to an allowed whitelist.
func (p *PolicyEnvelope) RequireAllowedStrings(path string, allowed []string, enforcedBy string) {
	copied := append([]string(nil), allowed...)
	p.Constraints = append(p.Constraints, Constraint{
		Path:       path,
		Kind:       ConstraintKindAllowedStrings,
		StringList: copied,
		EnforcedBy: enforcedBy,
		Sensitive:  p.SensitivePaths[path],
	})
}

// RequireDeniedStrings forbids matching strings in a scalar or list.
func (p *PolicyEnvelope) RequireDeniedStrings(path string, denied []string, enforcedBy string) {
	copied := append([]string(nil), denied...)
	p.Constraints = append(p.Constraints, Constraint{
		Path:       path,
		Kind:       ConstraintKindDeniedStrings,
		StringList: copied,
		EnforcedBy: enforcedBy,
		Sensitive:  p.SensitivePaths[path],
	})
}

// RequirePresent requires that a constrained path remains present in the effective configuration.
func (p *PolicyEnvelope) RequirePresent(path string, enforcedBy string) {
	p.Constraints = append(p.Constraints, Constraint{
		Path:       path,
		Kind:       ConstraintKindRequired,
		EnforcedBy: enforcedBy,
		Sensitive:  p.SensitivePaths[path],
	})
}

// MarkSystemOnly designates a field path as privileged; non-trusted layers must not configure, replace, or delete it.
func (p *PolicyEnvelope) MarkSystemOnly(path string, enforcedBy string) {
	p.SystemOnlyPaths[path] = enforcedBy
	p.Constraints = append(p.Constraints, Constraint{
		Path:       path,
		Kind:       ConstraintKindSystemOnly,
		EnforcedBy: enforcedBy,
	})
}

// MarkSensitive flags a field path as containing sensitive credentials or tokens.
func (p *PolicyEnvelope) MarkSensitive(path string) {
	p.SensitivePaths[path] = true
	for i := range p.Constraints {
		if p.Constraints[i].Path == path {
			p.Constraints[i].Sensitive = true
		}
	}
}

// AddValidator registers a custom domain validator callback.
func (p *PolicyEnvelope) AddValidator(v func(effective *Document) error) {
	p.CustomValidators = append(p.CustomValidators, v)
}

// Merge accumulates all restrictions from other into p without weakening existing bounds.
func (p *PolicyEnvelope) Merge(other *PolicyEnvelope) {
	if p == nil || other == nil {
		return
	}
	for k, v := range other.SensitivePaths {
		if v {
			p.MarkSensitive(k)
		}
	}
	sysKeys := make([]string, 0, len(other.SystemOnlyPaths))
	for k := range other.SystemOnlyPaths {
		sysKeys = append(sysKeys, k)
	}
	sort.Strings(sysKeys)
	for _, k := range sysKeys {
		if _, exists := p.SystemOnlyPaths[k]; !exists {
			p.SystemOnlyPaths[k] = other.SystemOnlyPaths[k]
		}
	}
	for _, c := range other.Constraints {
		copied := c
		if c.StringList != nil {
			copied.StringList = append([]string(nil), c.StringList...)
		}
		if p.SensitivePaths[c.Path] {
			copied.Sensitive = true
		}
		p.Constraints = append(p.Constraints, copied)
	}
	p.CustomValidators = append(p.CustomValidators, other.CustomValidators...)
}

// CombinePolicies merges multiple trusted policy envelopes into one combined envelope
// so every earlier restriction remains enforced regardless of fragment ordering.
func CombinePolicies(envelopes ...*PolicyEnvelope) *PolicyEnvelope {
	combined := NewPolicyEnvelope()
	for _, env := range envelopes {
		combined.Merge(env)
	}
	return combined
}

// Enforce verifies that the effective document satisfies all policy constraints
// and that no untrusted layers authored, replaced, or deleted system-only or protected paths.
func (p *PolicyEnvelope) Enforce(effective *Document, layers []SourceLayer) error {
	if p == nil || effective == nil {
		return nil
	}

	// 1. Check for untrusted layers attempting to configure, replace, or delete system-only fields (deterministic path order).
	if len(p.SystemOnlyPaths) > 0 {
		sysPaths := make([]string, 0, len(p.SystemOnlyPaths))
		for sysPath := range p.SystemOnlyPaths {
			sysPaths = append(sysPaths, sysPath)
		}
		sort.Strings(sysPaths)
		for _, layer := range layers {
			if layer.Trusted || layer.Document == nil {
				continue
			}
			for _, sysPath := range sysPaths {
				enforcedBy := p.SystemOnlyPaths[sysPath]
				parts := strings.Split(sysPath, ".")
				if span, touched := docTouchesPath(layer.Document, parts); touched {
					return &ConfigError{
						Stage:  StageValidate,
						Path:   sysPath,
						Source: span,
						Err: fmt.Errorf("untrusted layer %q cannot configure system-only field %q (enforced by %s)",
							layer.Name, sysPath, enforcedBy),
					}
				}
			}
		}
	}

	// 2. Enforce scalar & collection constraints against the effective document.
	for _, c := range p.Constraints {
		parts := strings.Split(c.Path, ".")
		val, span, present := extractEffectivePathExpr(effective, parts)
		if !present {
			if c.Kind == ConstraintKindRequired {
				return &ConfigError{
					Stage: StageValidate,
					Path:  c.Path,
					Err:   fmt.Errorf("required constrained field %q is missing (enforced by %s)", c.Path, c.EnforcedBy),
				}
			}
			// Fail closed if a trusted layer established a value at c.Path and an untrusted layer deleted/dropped it.
			if c.Kind != ConstraintKindSystemOnly && trustedSetAndUntrustedRemoved(layers, parts) {
				return &ConfigError{
					Stage: StageValidate,
					Path:  c.Path,
					Err:   fmt.Errorf("untrusted layer cannot delete or clear trusted constrained field %q (enforced by %s)", c.Path, c.EnforcedBy),
				}
			}
			continue
		}

		switch c.Kind {
		case ConstraintKindMaxInt:
			intVal, err := extractInt(val)
			if err != nil {
				return &ConfigError{
					Stage:  StageValidate,
					Path:   c.Path,
					Source: span,
					Err:    fmt.Errorf("invalid integer value for %q: %w", c.Path, err),
				}
			}
			if intVal > c.IntValue {
				displayVal := strconv.FormatInt(intVal, 10)
				if c.Sensitive || p.SensitivePaths[c.Path] {
					displayVal = "[REDACTED]"
				}
				return &ConfigError{
					Stage:  StageValidate,
					Path:   c.Path,
					Source: span,
					Err: fmt.Errorf("value %s for %q exceeds trusted maximum limit %d (enforced by %s)",
						displayVal, c.Path, c.IntValue, c.EnforcedBy),
				}
			}

		case ConstraintKindMinInt:
			intVal, err := extractInt(val)
			if err != nil {
				return &ConfigError{
					Stage:  StageValidate,
					Path:   c.Path,
					Source: span,
					Err:    fmt.Errorf("invalid integer value for %q: %w", c.Path, err),
				}
			}
			if intVal < c.IntValue {
				displayVal := strconv.FormatInt(intVal, 10)
				if c.Sensitive || p.SensitivePaths[c.Path] {
					displayVal = "[REDACTED]"
				}
				return &ConfigError{
					Stage:  StageValidate,
					Path:   c.Path,
					Source: span,
					Err: fmt.Errorf("value %s for %q is below trusted minimum limit %d (enforced by %s)",
						displayVal, c.Path, c.IntValue, c.EnforcedBy),
				}
			}

		case ConstraintKindAllowedStrings:
			stringsToCheck, err := extractStrings(val)
			if err != nil {
				return &ConfigError{
					Stage:  StageValidate,
					Path:   c.Path,
					Source: span,
					Err:    fmt.Errorf("policy constraint %q validation failed: %w", c.Path, err),
				}
			}
			allowedMap := make(map[string]bool, len(c.StringList))
			for _, s := range c.StringList {
				allowedMap[s] = true
			}
			for _, s := range stringsToCheck {
				if !allowedMap[s] {
					displayVal := strconv.Quote(s)
					if c.Sensitive || p.SensitivePaths[c.Path] {
						displayVal = "[REDACTED]"
					}
					return &ConfigError{
						Stage:  StageValidate,
						Path:   c.Path,
						Source: span,
						Err: fmt.Errorf("value %s for %q is not in trusted allowlist (enforced by %s)",
							displayVal, c.Path, c.EnforcedBy),
					}
				}
			}

		case ConstraintKindDeniedStrings:
			stringsToCheck, err := extractStrings(val)
			if err != nil {
				return &ConfigError{
					Stage:  StageValidate,
					Path:   c.Path,
					Source: span,
					Err:    fmt.Errorf("policy constraint %q validation failed: %w", c.Path, err),
				}
			}
			deniedMap := make(map[string]bool, len(c.StringList))
			for _, s := range c.StringList {
				deniedMap[s] = true
			}
			for _, s := range stringsToCheck {
				if deniedMap[s] {
					displayVal := strconv.Quote(s)
					if c.Sensitive || p.SensitivePaths[c.Path] {
						displayVal = "[REDACTED]"
					}
					return &ConfigError{
						Stage:  StageValidate,
						Path:   c.Path,
						Source: span,
						Err: fmt.Errorf("value %s for %q is in trusted denylist (enforced by %s)",
							displayVal, c.Path, c.EnforcedBy),
					}
				}
			}
		}
	}

	// 3. Run application-owned custom validators.
	for _, validator := range p.CustomValidators {
		if err := validator(effective); err != nil {
			return &ConfigError{
				Stage: StageValidate,
				Err:   fmt.Errorf("trusted policy validation failed: %w", err),
			}
		}
	}

	return nil
}

func extractEffectivePathExpr(doc *Document, parts []string) (Expr, Span, bool) {
	if doc == nil || len(parts) == 0 {
		return nil, Span{}, false
	}
	if val := doc.PathValue(parts...); val != nil {
		return val, SpanOf(val), true
	}
	if sec := doc.SectionPath(parts...); sec != nil {
		var items []Expr
		for _, it := range sec.Items {
			if e, ok := it.(Entry); ok && e.Anonymous && e.Value != nil {
				items = append(items, e.Value)
			}
		}
		if len(items) > 0 || sec.EmptyBrace {
			return List{Items: items, Span: sec.Span}, sec.Span, true
		}
	}
	return nil, Span{}, false
}

func trustedSetAndUntrustedRemoved(layers []SourceLayer, parts []string) bool {
	trustedSet := false
	untrustedTouched := false
	for _, layer := range layers {
		if layer.Document == nil {
			continue
		}
		if layer.Trusted {
			if _, _, ok := extractEffectivePathExpr(layer.Document, parts); ok {
				trustedSet = true
			}
		} else {
			if _, touched := docTouchesPath(layer.Document, parts); touched {
				untrustedTouched = true
			}
		}
	}
	return trustedSet && untrustedTouched
}

func docTouchesPath(doc *Document, parts []string) (Span, bool) {
	if doc == nil || len(parts) == 0 {
		return Span{}, false
	}
	return itemsTouchPath(doc.Items, parts)
}

func itemsTouchPath(items []Item, parts []string) (Span, bool) {
	if len(parts) == 0 {
		return Span{}, false
	}
	for _, it := range items {
		switch v := it.(type) {
		case Entry:
			if sp, ok := entryTouchesPath(v, parts); ok {
				return sp, true
			}
		case *Section:
			if v.Name != parts[0] {
				continue
			}
			if len(parts) == 1 {
				return v.Span, true
			}
			if v.Mutation == MutationReplace || v.Mutation == MutationReplaceAll || v.Mutation == MutationUpsertReplace || v.Mutation.IsDelete() {
				return v.Span, true
			}
			if sp, ok := itemsTouchPath(v.Items, parts[1:]); ok {
				return sp, true
			}
		}
	}
	return Span{}, false
}

func entryTouchesPath(e Entry, parts []string) (Span, bool) {
	if len(parts) == 0 || e.Anonymous {
		return Span{}, false
	}
	segs := e.Path
	if len(segs) == 0 {
		ps := PathSegment{
			Name:     e.Key,
			Mutation: e.Mutation,
			Span:     e.Span,
		}
		segs = []PathSegment{ps}
	}
	if len(segs) > len(parts) {
		return Span{}, false
	}
	for i := range segs {
		if segs[i].Name != parts[i] {
			return Span{}, false
		}
	}
	if len(segs) == len(parts) {
		return e.Span, true
	}
	// Prefix segment replaces or deletes an ancestor of the protected path.
	leaf := segs[len(segs)-1]
	if leaf.Mutation == MutationReplace || leaf.Mutation == MutationReplaceAll || leaf.Mutation == MutationUpsertReplace || leaf.Mutation.IsDelete() || (leaf.Mutation == MutationNone && e.Bodyless) {
		return e.Span, true
	}
	return Span{}, false
}

func extractInt(e Expr) (int64, error) {
	if lit, ok := e.(Literal); ok {
		return strconv.ParseInt(lit.Value, 10, 64)
	}
	if litPtr, ok := e.(*Literal); ok && litPtr != nil {
		return strconv.ParseInt(litPtr.Value, 10, 64)
	}
	return 0, fmt.Errorf("expected numeric literal, got %T", e)
}

func extractStrings(e Expr) ([]string, error) {
	var result []string
	switch v := e.(type) {
	case Literal:
		result = append(result, v.Value)
	case *Literal:
		if v != nil {
			result = append(result, v.Value)
		}
	case List:
		for _, item := range v.Items {
			sub, err := extractStrings(item)
			if err != nil {
				return nil, err
			}
			result = append(result, sub...)
		}
	case *List:
		if v != nil {
			for _, item := range v.Items {
				sub, err := extractStrings(item)
				if err != nil {
					return nil, err
				}
				result = append(result, sub...)
			}
		}
	default:
		return nil, fmt.Errorf("unsupported expression shape %T in protected policy constraint", e)
	}
	return result, nil
}

// ComposeWithPolicy executes layer composition and verifies trusted policy constraints.
func ComposeWithPolicy(layers []SourceLayer, opts CompositionOptions, policy *PolicyEnvelope) (*Document, error) {
	res, err := ComposeWithPolicyDetailed(layers, opts, policy)
	if err != nil {
		return nil, err
	}
	return res.Document, nil
}

// ComposeWithPolicyDetailed executes layer composition returning diagnostics and verifies trusted policy constraints.
func ComposeWithPolicyDetailed(layers []SourceLayer, opts CompositionOptions, policy *PolicyEnvelope) (*ComposeResult, error) {
	res, err := ComposeDetailed(layers, opts)
	if err != nil {
		return nil, err
	}
	if policy != nil {
		if err := policy.Enforce(res.Document, layers); err != nil {
			return nil, err
		}
	}
	return res, nil
}

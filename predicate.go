package gogenconf

import (
	"fmt"
	"strings"
)

// PredicateStep represents one segment in a dotted or nested query predicate path,
// e.g. "policy" or "policy[?id=\"1\"]" in [?policy[?id="1"].role="backend"].
type PredicateStep struct {
	Field      string
	Predicates []Predicate
	Span       Span
}

// Predicate represents a typed, read-only query selector inside bracket syntax.
type Predicate interface {
	predicate()
}

// FieldPredicate matches a candidate whose nested path equals Value.
type FieldPredicate struct {
	Steps []PredicateStep
	Value Expr
	Span  Span
}

func (FieldPredicate) predicate() {}

// SelfValuePredicate matches a scalar candidate against Value ([?=value]).
type SelfValuePredicate struct {
	Value Expr
	Span  Span
}

func (SelfValuePredicate) predicate() {}

// AndPredicate requires every child predicate to match.
type AndPredicate struct {
	Items []Predicate
	Span  Span
}

func (AndPredicate) predicate() {}

// OrPredicate requires at least one child predicate to match ([?or[?...][?...]]).
type OrPredicate struct {
	Items []Predicate
	Span  Span
}

func (OrPredicate) predicate() {}

// NotPredicate negates an inner predicate ([?![?...]]).
type NotPredicate struct {
	Inner Predicate
	Span  Span
}

func (NotPredicate) predicate() {}

// ClonePredicate returns a deep copy of p.
func ClonePredicate(p Predicate) Predicate {
	switch v := p.(type) {
	case nil:
		return nil
	case FieldPredicate:
		steps := make([]PredicateStep, len(v.Steps))
		for i, st := range v.Steps {
			st.Predicates = ClonePredicates(st.Predicates)
			steps[i] = st
		}
		return FieldPredicate{Steps: steps, Value: CloneExpr(v.Value), Span: v.Span}
	case *FieldPredicate:
		if v == nil {
			return nil
		}
		c := ClonePredicate(*v).(FieldPredicate)
		return &c
	case SelfValuePredicate:
		return SelfValuePredicate{Value: CloneExpr(v.Value), Span: v.Span}
	case *SelfValuePredicate:
		if v == nil {
			return nil
		}
		c := ClonePredicate(*v).(SelfValuePredicate)
		return &c
	case AndPredicate:
		return AndPredicate{Items: ClonePredicates(v.Items), Span: v.Span}
	case *AndPredicate:
		if v == nil {
			return nil
		}
		c := ClonePredicate(*v).(AndPredicate)
		return &c
	case OrPredicate:
		return OrPredicate{Items: ClonePredicates(v.Items), Span: v.Span}
	case *OrPredicate:
		if v == nil {
			return nil
		}
		c := ClonePredicate(*v).(OrPredicate)
		return &c
	case NotPredicate:
		return NotPredicate{Inner: ClonePredicate(v.Inner), Span: v.Span}
	case *NotPredicate:
		if v == nil {
			return nil
		}
		c := ClonePredicate(*v).(NotPredicate)
		return &c
	default:
		return p
	}
}

// ClonePredicates deep-copies a slice of predicates.
func ClonePredicates(ps []Predicate) []Predicate {
	if len(ps) == 0 {
		return nil
	}
	out := make([]Predicate, len(ps))
	for i, p := range ps {
		out[i] = ClonePredicate(p)
	}
	return out
}

// FormatPredicates renders a predicate chain into canonical bracket notation.
func FormatPredicates(ps []Predicate) string {
	if len(ps) == 0 {
		return ""
	}
	var b strings.Builder
	for _, p := range ps {
		b.WriteString(FormatPredicate(p))
	}
	return b.String()
}

// FormatPredicate renders a single predicate in canonical bracket notation.
func FormatPredicate(p Predicate) string {
	switch v := p.(type) {
	case FieldPredicate:
		var b strings.Builder
		b.WriteString("[?")
		for i, st := range v.Steps {
			if i > 0 {
				b.WriteByte('.')
			}
			b.WriteString(st.Field)
			b.WriteString(FormatPredicates(st.Predicates))
		}
		b.WriteByte('=')
		b.WriteString(FormatExpr(v.Value))
		b.WriteByte(']')
		return b.String()
	case *FieldPredicate:
		if v == nil {
			return ""
		}
		return FormatPredicate(*v)
	case SelfValuePredicate:
		return "[?=" + FormatExpr(v.Value) + "]"
	case *SelfValuePredicate:
		if v == nil {
			return ""
		}
		return FormatPredicate(*v)
	case AndPredicate:
		return FormatPredicates(v.Items)
	case *AndPredicate:
		if v == nil {
			return ""
		}
		return FormatPredicates(v.Items)
	case OrPredicate:
		return "[?or" + FormatPredicates(v.Items) + "]"
	case *OrPredicate:
		if v == nil {
			return ""
		}
		return FormatPredicate(*v)
	case NotPredicate:
		return "[?!" + FormatPredicate(v.Inner) + "]"
	case *NotPredicate:
		if v == nil {
			return ""
		}
		return FormatPredicate(*v)
	default:
		return ""
	}
}

// parseBracketSuffix parses zero or more contiguous [...] groups at the start of s:
// zero or more query predicates followed by at most one terminal mutation operator.
func parseBracketSuffix(s string, baseSpan Span) ([]Predicate, MutationKind, int, error) {
	var preds []Predicate
	mut := MutationNone
	pos := 0
	for pos < len(s) && s[pos] == '[' {
		end, err := findMatchingBracket(s, pos)
		if err != nil {
			return nil, MutationNone, 0, err
		}
		inner := s[pos+1 : end]
		if mut != MutationNone {
			if strings.HasPrefix(inner, "?") {
				return nil, MutationNone, 0, fmt.Errorf("query predicate cannot follow mutation operator %s", mut)
			}
			return nil, MutationNone, 0, fmt.Errorf("multiple mutation operators on one target (%s followed by [%s])", mut, inner)
		}
		if strings.HasPrefix(inner, "?") {
			pred, err := parsePredicateInner(inner, advanceSpan(baseSpan, pos+1))
			if err != nil {
				return nil, MutationNone, 0, err
			}
			preds = append(preds, pred)
		} else {
			op, ok := parseMutationOperator(inner)
			if !ok {
				return nil, MutationNone, 0, fmt.Errorf("unsupported bracket operator %q", "["+inner+"]")
			}
			mut = op
		}
		pos = end + 1
	}
	return preds, mut, pos, nil
}

func parseMutationOperator(inner string) (MutationKind, bool) {
	switch inner {
	case "+":
		return MutationAdd, true
	case "=":
		return MutationReplace, true
	case "~":
		return MutationMutate, true
	case "-":
		return MutationDelete, true
	case "+=":
		return MutationUpsertReplace, true
	case "+~":
		return MutationUpsertMutate, true
	case "=*":
		return MutationReplaceAll, true
	case "~*":
		return MutationMutateAll, true
	case "-*":
		return MutationDeleteAll, true
	default:
		return MutationNone, false
	}
}

func findMatchingBracket(s string, start int) (int, error) {
	depth := 0
	inDouble := false
	inBacktick := false
	for i := start; i < len(s); i++ {
		c := s[i]
		if inDouble {
			if c == '\\' {
				i++
				continue
			}
			if c == '"' {
				inDouble = false
			}
			continue
		}
		if inBacktick {
			if c == '`' {
				inBacktick = false
			}
			continue
		}
		switch c {
		case '"':
			inDouble = true
		case '`':
			inBacktick = true
		case '[':
			depth++
		case ']':
			depth--
			if depth == 0 {
				return i, nil
			}
		}
	}
	return -1, fmt.Errorf("unterminated bracket expression")
}

func parsePredicateInner(inner string, sp Span) (Predicate, error) {
	if !strings.HasPrefix(inner, "?") {
		return nil, fmt.Errorf("expected '?' in query predicate")
	}
	body := strings.TrimSpace(inner[1:])
	if body == "" {
		return nil, fmt.Errorf("empty query predicate")
	}
	if strings.HasPrefix(body, "#") {
		return nil, fmt.Errorf("positional and range selectors (%q) are not supported", "[?"+body+"]")
	}
	if strings.HasPrefix(body, "=") {
		rhs := strings.TrimSpace(body[1:])
		if rhs == "" || strings.HasPrefix(rhs, "=") {
			return nil, fmt.Errorf("invalid self-value predicate %q", "["+inner+"]")
		}
		val, err := ParseExprWithSpan(rhs, advanceSpan(sp, 2))
		if err != nil {
			return nil, fmt.Errorf("invalid predicate value: %w", err)
		}
		return SelfValuePredicate{Value: val, Span: sp}, nil
	}
	if strings.HasPrefix(body, "!") {
		rest := strings.TrimSpace(body[1:])
		items, err := parsePredicateList(rest, advanceSpan(sp, 2))
		if err != nil {
			return nil, err
		}
		if len(items) == 1 {
			return NotPredicate{Inner: items[0], Span: sp}, nil
		}
		return NotPredicate{Inner: AndPredicate{Items: items, Span: sp}, Span: sp}, nil
	}
	if strings.HasPrefix(body, "or") {
		afterOr := strings.TrimSpace(body[2:])
		if strings.HasPrefix(afterOr, "[") {
			items, err := parsePredicateList(afterOr, advanceSpan(sp, 3))
			if err != nil {
				return nil, err
			}
			if len(items) < 2 {
				return nil, fmt.Errorf("[?or...] requires at least two predicates")
			}
			return OrPredicate{Items: items, Span: sp}, nil
		}
	}
	return parseFieldPredicate(body, sp)
}

func parsePredicateList(s string, sp Span) ([]Predicate, error) {
	if !strings.HasPrefix(s, "[") {
		return nil, fmt.Errorf("expected bracketed predicate list, got %q", s)
	}
	var items []Predicate
	pos := 0
	for pos < len(s) {
		for pos < len(s) && (s[pos] == ' ' || s[pos] == '\t') {
			pos++
		}
		if pos >= len(s) {
			break
		}
		if s[pos] != '[' {
			return nil, fmt.Errorf("unexpected token %q in predicate list", s[pos:])
		}
		end, err := findMatchingBracket(s, pos)
		if err != nil {
			return nil, err
		}
		inner := s[pos+1 : end]
		if !strings.HasPrefix(inner, "?") {
			return nil, fmt.Errorf("expected query predicate in logical combinator, got %q", "["+inner+"]")
		}
		p, err := parsePredicateInner(inner, advanceSpan(sp, pos+1))
		if err != nil {
			return nil, err
		}
		items = append(items, p)
		pos = end + 1
	}
	if len(items) == 0 {
		return nil, fmt.Errorf("empty predicate list")
	}
	return items, nil
}

func parseFieldPredicate(body string, sp Span) (Predicate, error) {
	var steps []PredicateStep
	pos := 0
	for {
		start := pos
		for pos < len(body) && isPredicateFieldChar(body[pos]) {
			pos++
		}
		field := body[start:pos]
		if !identifier(field) {
			return nil, fmt.Errorf("invalid field name %q in query predicate", field)
		}
		var nested []Predicate
		for pos < len(body) && body[pos] == '[' {
			end, err := findMatchingBracket(body, pos)
			if err != nil {
				return nil, err
			}
			inner := body[pos+1 : end]
			if !strings.HasPrefix(inner, "?") {
				return nil, fmt.Errorf("nested predicate step %q cannot contain mutation operator", field)
			}
			p, err := parsePredicateInner(inner, advanceSpan(sp, pos+1))
			if err != nil {
				return nil, err
			}
			nested = append(nested, p)
			pos = end + 1
		}
		steps = append(steps, PredicateStep{
			Field:      field,
			Predicates: nested,
			Span:       advanceSpan(sp, start),
		})
		if pos < len(body) && body[pos] == '.' {
			pos++
			continue
		}
		break
	}
	for pos < len(body) && (body[pos] == ' ' || body[pos] == '\t') {
		pos++
	}
	if pos >= len(body) || body[pos] != '=' {
		return nil, fmt.Errorf("expected '=' in field query predicate %q", body)
	}
	pos++
	if pos < len(body) && body[pos] == '=' {
		return nil, fmt.Errorf("expected single '=' in field query predicate %q", body)
	}
	rhs := strings.TrimSpace(body[pos:])
	if rhs == "" {
		return nil, fmt.Errorf("missing comparison value in query predicate %q", body)
	}
	val, err := ParseExprWithSpan(rhs, advanceSpan(sp, pos))
	if err != nil {
		return nil, fmt.Errorf("invalid predicate value: %w", err)
	}
	return FieldPredicate{
		Steps: steps,
		Value: val,
		Span:  sp,
	}, nil
}

func isPredicateFieldChar(c byte) bool {
	return c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-'
}

func advanceSpan(sp Span, delta int) Span {
	if sp.Column > 0 {
		sp.Column += delta
	}
	if sp.Offset > 0 || sp.Line > 0 {
		sp.Offset += delta
	}
	return sp
}

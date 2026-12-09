package gogenconf

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
)

// Parse reads the native language. Section/field names are schema-independent.
// Versions are root metadata; unversioned input is explicitly legacy version 0.
// Duplicate fields/sections and malformed delimiters are rejected, not guessed.
func Parse(r io.Reader) (*Document, error) {
	return ParseNamed(r, "")
}

// ParseNamed reads the native language and attaches source name to node spans.
func ParseNamed(r io.Reader, sourceName string) (*Document, error) {
	d := &Document{}
	scan := bufio.NewScanner(r)
	scan.Buffer(make([]byte, 4096), 1024*1024)
	var sectionStack []*Section
	currentSection := func() *Section {
		if len(sectionStack) == 0 {
			return nil
		}
		return sectionStack[len(sectionStack)-1]
	}
	type blockFrame struct {
		isBrace bool
		count   int
		span    Span
	}
	var blockStack []blockFrame
	// Version metadata may appear after comments. Keep ambiguous spellings
	// privately until the whole document's ownership convention is known.
	var legacyComments []struct {
		items *[]Item
		index int
		text  string
	}
	lineNo := 0
	lineOffset := 0
	fail := func(col int, message string) (*Document, error) {
		return nil, &ConfigError{
			Stage: StageParse,
			Source: Span{
				Source: sourceName,
				Line:   lineNo,
				Column: col,
				Offset: lineOffset + col - 1,
			},
			Err: errors.New(message),
		}
	}
	for scan.Scan() {
		lineNo++
		rawLine := scan.Text()
		line := strings.TrimSpace(rawLine)
		items := &d.Items
		if sec := currentSection(); sec != nil {
			items = &sec.Items
		}
		if line == "" {
			*items = append(*items, Blank{})
			lineOffset += len(rawLine) + 1
			continue
		}
		lead := strings.Index(rawLine, line)
		lineCol := lead + 1
		if strings.HasPrefix(line, "#") {
			kind := UserComment
			prefix := "#"
			if strings.HasPrefix(line, "##") {
				kind = DocumentationComment
				prefix = "##"
				legacyComments = append(legacyComments, struct {
					items *[]Item
					index int
					text  string
				}{items, len(*items), strings.TrimPrefix(line[1:], " ")})
			}
			*items = append(*items, Comment{Kind: kind, Text: strings.TrimPrefix(strings.TrimPrefix(line, prefix), " ")})
			lineOffset += len(rawLine) + 1
			continue
		}

		// 1. Multiline backtick raw literal
		if unclosed, openCol := findUnclosedBacktick(rawLine); unclosed {
			beforeOpen := strings.TrimSpace(rawLine[:openCol])
			litSpan := Span{
				Source: sourceName,
				Line:   lineNo,
				Column: openCol + 1,
				Offset: lineOffset + openCol,
			}
			entrySpan := Span{
				Source: sourceName,
				Line:   lineNo,
				Column: lineCol,
				Offset: lineOffset + lineCol - 1,
			}
			afterOpen := strings.ReplaceAll(rawLine[openCol+1:], "\r", "")
			if beforeOpen == "" {
				sec := currentSection()
				if sec == nil || !sec.Brace {
					return fail(openCol+1, "unexpected anonymous multiline backtick literal outside block")
				}
				lit, nextOffset, err := parseMultilineBacktick(scan, sourceName, afterOpen, litSpan, &lineNo, lineOffset+len(rawLine)+1)
				if err != nil {
					return nil, err
				}
				*items = append(*items, Entry{
					Anonymous: true,
					Value:     lit,
					Span:      litSpan,
					Origin:    OriginAuthored,
				})
				lineOffset = nextOffset
				continue
			}
			toks, err := scanLineTokens(beforeOpen, sourceName, lineNo, lineCol, lineOffset+lead)
			if err != nil {
				return fail(lineCol, err.Error())
			}
			if len(toks) == 0 {
				return fail(openCol+1, "unexpected multiline backtick literal")
			}
			firstName := toks[0].Raw
			if firstName == "config" || firstName == "config_version" || firstName == "section" || firstName == "end" {
				return fail(openCol+1, "unexpected multiline backtick literal")
			}
			segs, err := parsePathTokenList(toks)
			if err != nil {
				return fail(toks[0].Span.Column, err.Error())
			}
			for k := 0; k < len(segs)-1; k++ {
				if segs[k].Mutation != MutationNone {
					return fail(segs[k].Span.Column, fmt.Sprintf("mutation operator %s is only allowed on the terminal path segment", segs[k].Mutation))
				}
				if len(segs[k].Predicates) > 0 {
					return fail(segs[k].Span.Column, "query predicates are only allowed on the terminal path segment")
				}
				if segs[k].Name == "" {
					return fail(segs[k].Span.Column, "type qualifier without target name cannot be followed by path segments")
				}
			}
			leaf := segs[len(segs)-1]
			if leaf.Name == "" {
				return fail(leaf.Span.Column, "missing target field name before value")
			}
			if len(leaf.Predicates) > 0 && leaf.Mutation == MutationNone {
				return fail(leaf.Span.Column, "query-only statement is undefined; specify an explicit mutation operator")
			}
			if leaf.Mutation.IsDelete() {
				return fail(leaf.Span.Column, fmt.Sprintf("delete operator %s does not accept a payload value", leaf.Mutation))
			}
			if !d.HasVersion || d.Version == 0 {
				if len(segs) == 1 {
					if sec := currentSection(); sec != nil {
						if _, _, ok := sec.Entry(leaf.Name); ok {
							return fail(lineCol, "duplicate field")
						}
					} else if _, _, ok := d.Entry(leaf.Name); ok {
						return fail(lineCol, "duplicate field")
					}
				}
			}
			lit, nextOffset, err := parseMultilineBacktick(scan, sourceName, afterOpen, litSpan, &lineNo, lineOffset+len(rawLine)+1)
			if err != nil {
				return nil, err
			}
			var entryPath []PathSegment
			if len(segs) > 1 || len(leaf.Predicates) > 0 || leaf.Mutation != MutationNone || leaf.TypeQualifier != "" || leaf.Quoted {
				entryPath = segs
			}
			*items = append(*items, Entry{
				Key:           leaf.Name,
				TypeQualifier: leaf.TypeQualifier,
				Path:          entryPath,
				Predicates:    leaf.Predicates,
				Mutation:      leaf.Mutation,
				Value:         lit,
				Tokens:        toks,
				Span:          entrySpan,
				Origin:        OriginAuthored,
			})
			lineOffset = nextOffset
			continue
		}

		// 2. Closing brace '}'
		if strings.HasPrefix(line, "}") {
			rem := strings.TrimSpace(line[1:])
			if rem != "" && !strings.HasPrefix(rem, "#") {
				return fail(lineCol+1, "unexpected token after '}'")
			}
			if len(blockStack) == 0 {
				return fail(lineCol, "unexpected '}'")
			}
			top := blockStack[len(blockStack)-1]
			if !top.isBrace {
				return fail(lineCol, "unexpected '}', expected 'end'")
			}
			blockStack = blockStack[:len(blockStack)-1]
			if top.count > len(sectionStack) {
				return fail(lineCol, "internal parser error: invalid section stack depth")
			}
			sectionStack = sectionStack[:len(sectionStack)-top.count]
			lineOffset += len(rawLine) + 1
			continue
		}

		// 3. Opening brace '{' (named objects, anonymous objects, and whitespace-separated paths)
		beforeBrace, hasBrace, emptyBrace, braceColOffset, err := findOpeningBrace(line)
		if err != nil {
			return fail(lineCol, err.Error())
		}
		if hasBrace {
			toks, err := scanLineTokens(beforeBrace, sourceName, lineNo, lineCol, lineOffset+lead)
			if err != nil {
				return fail(lineCol, err.Error())
			}
			var segs []PathSegment
			if len(toks) == 0 {
				segs = []PathSegment{
					{
						Name: "",
						Span: Span{
							Source: sourceName,
							Line:   lineNo,
							Column: lineCol + braceColOffset,
							Offset: lineOffset + lead + braceColOffset,
						},
					},
				}
			} else {
				segs, err = parsePathTokenList(toks)
				if err != nil {
					return fail(lineCol, err.Error())
				}
				for k := 0; k < len(segs)-1; k++ {
					if segs[k].Mutation != MutationNone {
						return fail(segs[k].Span.Column, fmt.Sprintf("mutation operator %s is only allowed on the terminal path segment", segs[k].Mutation))
					}
					if len(segs[k].Predicates) > 0 {
						return fail(segs[k].Span.Column, "query predicates are only allowed on the terminal path segment")
					}
					if segs[k].Name == "" {
						return fail(segs[k].Span.Column, "type qualifier without target name cannot be followed by path segments")
					}
				}
				leaf := segs[len(segs)-1]
				if len(leaf.Predicates) > 0 && leaf.Mutation == MutationNone {
					return fail(leaf.Span.Column, "query-only payload block is undefined; specify an explicit mutation operator")
				}
				if leaf.Mutation.IsDelete() {
					return fail(leaf.Span.Column, fmt.Sprintf("delete operator %s does not accept a payload block", leaf.Mutation))
				}
			}

			span := Span{
				Source: sourceName,
				Line:   lineNo,
				Column: lineCol,
				Offset: lineOffset + lead,
			}
			blockStack = append(blockStack, blockFrame{
				isBrace: true,
				count:   len(segs),
				span:    span,
			})
			for k, seg := range segs {
				curr := currentSection()
				var nextSec *Section
				// Re-use plain intermediate section if already present in current container
				if k < len(segs)-1 && seg.TypeQualifier == "" && len(seg.Predicates) == 0 && seg.Mutation == MutationNone {
					if curr != nil {
						nextSec = curr.Section(seg.Name)
					} else {
						nextSec = d.Section(seg.Name)
					}
					if nextSec != nil && (nextSec.TypeQualifier != "" || len(nextSec.Predicates) > 0 || nextSec.Mutation != MutationNone) {
						nextSec = nil
					}
				}
				if nextSec == nil {
					if (!d.HasVersion || d.Version == 0) && seg.Name != "" {
						if curr != nil && curr.Section(seg.Name) != nil {
							return fail(seg.Span.Column, fmt.Sprintf("duplicate section %q", seg.Name))
						}
						if curr == nil && d.Section(seg.Name) != nil {
							return fail(seg.Span.Column, fmt.Sprintf("duplicate section %q", seg.Name))
						}
					}
					leafEmpty := emptyBrace && k == len(segs)-1
					nextSec = &Section{
						Name:          seg.Name,
						TypeQualifier: seg.TypeQualifier,
						Quoted:        seg.Quoted,
						Predicates:    seg.Predicates,
						Mutation:      seg.Mutation,
						Brace:         true,
						EmptyBrace:    leafEmpty,
						Span:          seg.Span,
						Origin:        OriginAuthored,
					}
					if curr != nil {
						curr.AddSection(nextSec)
					} else {
						d.AddSection(nextSec)
					}
				}
				sectionStack = append(sectionStack, nextSec)
			}
			if emptyBrace {
				blockStack = blockStack[:len(blockStack)-1]
				sectionStack = sectionStack[:len(sectionStack)-len(segs)]
			}
			lineOffset += len(rawLine) + 1
			continue
		}

		// 4. Legacy keywords & single-line statements
		key, tail := splitFirstToken(line)
		keyCol := lineCol
		switch key {
		case "config":
			if currentSection() != nil || d.HasVersion {
				return fail(keyCol, "config header must occur once at root")
			}
			fields := strings.Fields(tail)
			if len(fields) != 4 || fields[0] != "for" || fields[2] != "version" {
				return fail(keyCol, "invalid config header: expected 'config for <identity> version <number>'")
			}
			identity := fields[1]
			if !validIdentity(identity) {
				return fail(keyCol, fmt.Sprintf("invalid configuration identity %q", identity))
			}
			v, err := strconv.Atoi(fields[3])
			if err != nil || v < 0 {
				return fail(keyCol, "invalid config version in header")
			}
			d.Identity = identity
			d.Version = v
			d.HasVersion = true
			headerSpan := Span{
				Source: sourceName,
				Line:   lineNo,
				Column: keyCol,
				Offset: lineOffset + lead,
			}
			d.HeaderSpan = headerSpan
			d.Items = append(d.Items, Header{
				Identity: identity,
				Version:  v,
				Span:     headerSpan,
			})
		case "config_version":
			if currentSection() != nil || d.HasVersion {
				return fail(keyCol, "config_version must occur once at root")
			}
			v, err := strconv.Atoi(tail)
			if err != nil || v < 0 {
				return fail(keyCol, "invalid config_version")
			}
			d.Version = v
			d.HasVersion = true
			headerSpan := Span{
				Source: sourceName,
				Line:   lineNo,
				Column: keyCol,
				Offset: lineOffset + lead,
			}
			d.HeaderSpan = headerSpan
			d.Items = append(d.Items, Version{})
		case "section":
			if tail == "" {
				return fail(keyCol, "expected a named section")
			}
			if strings.HasPrefix(tail, "[") {
				return fail(keyCol, "mutation operators attach to the terminal target, not as a prefix")
			}
			seg, err := parseSegmentFromRaw(tail, Span{
				Source: sourceName,
				Line:   lineNo,
				Column: keyCol + len("section "),
				Offset: lineOffset + lead + len("section "),
			})
			if err != nil {
				// Preserve legacy repeated-section syntax `section worker worker-1`
				// and schema-document `section field <key> <goType>` declarations.
				if strings.Contains(tail, " ") || strings.Contains(tail, "\t") {
					allowBrackets := strings.HasPrefix(tail, "field ")
					if (!allowBrackets && strings.Contains(tail, "[")) || strings.Contains(tail, ">") || strings.Contains(tail, "?") {
						return fail(keyCol, err.Error())
					}
					seg = PathSegment{Name: tail}
				} else {
					return fail(keyCol, err.Error())
				}
			}
			if len(seg.Predicates) > 0 && seg.Mutation == MutationNone {
				return fail(keyCol, "query-only payload block is undefined; specify an explicit mutation operator")
			}
			if !d.HasVersion || d.Version == 0 {
				curr := currentSection()
				if curr != nil {
					if curr.Section(seg.Name) != nil {
						return fail(keyCol, fmt.Sprintf("duplicate section %q", seg.Name))
					}
				} else {
					if d.Section(seg.Name) != nil {
						return fail(keyCol, fmt.Sprintf("duplicate section %q", seg.Name))
					}
				}
			}
			newSec := &Section{
				Name:          seg.Name,
				TypeQualifier: seg.TypeQualifier,
				Quoted:        seg.Quoted,
				Predicates:    seg.Predicates,
				Mutation:      seg.Mutation,
				Brace:         false,
				Span: Span{
					Source: sourceName,
					Line:   lineNo,
					Column: keyCol,
					Offset: lineOffset + lead,
				},
				Origin: OriginAuthored,
			}
			curr := currentSection()
			if curr != nil {
				curr.AddSection(newSec)
			} else {
				d.AddSection(newSec)
			}
			sectionStack = append(sectionStack, newSec)
			blockStack = append(blockStack, blockFrame{
				isBrace: false,
				count:   1,
				span: Span{
					Source: sourceName,
					Line:   lineNo,
					Column: keyCol,
					Offset: lineOffset + lead,
				},
			})
		case "end":
			if tail != "" {
				return fail(keyCol, "unexpected tokens after end")
			}
			if len(blockStack) == 0 {
				return fail(keyCol, "unexpected end")
			}
			top := blockStack[len(blockStack)-1]
			if top.isBrace {
				return fail(lineCol, "unexpected 'end', expected '}'")
			}
			blockStack = blockStack[:len(blockStack)-1]
			sectionStack = sectionStack[:len(sectionStack)-1]
		default:
			toks, err := scanLineTokens(line, sourceName, lineNo, lineCol, lineOffset+lead)
			if err != nil {
				if cfgErr, ok := err.(*ConfigError); ok {
					return nil, cfgErr
				}
				return fail(lineCol, err.Error())
			}
			if len(toks) == 0 {
				lineOffset += len(rawLine) + 1
				continue
			}
			entry, err := parseStatementTokens(toks, d, currentSection())
			if err != nil {
				if cfgErr, ok := err.(*ConfigError); ok {
					return nil, cfgErr
				}
				return fail(toks[0].Span.Column, err.Error())
			}
			*items = append(*items, entry)
		}
		lineOffset += len(rawLine) + 1
	}
	if err := scan.Err(); err != nil {
		return nil, err
	}
	if len(blockStack) > 0 {
		top := blockStack[len(blockStack)-1]
		if top.isBrace {
			return fail(top.span.Column, "unterminated block, missing '}'")
		}
		return fail(top.span.Column, "unterminated section, missing 'end'")
	}
	if !d.HasVersion || d.Version == 0 {
		for _, c := range legacyComments {
			(*c.items)[c.index] = Comment{Kind: UserComment, Text: c.text}
		}
	}
	return d, nil
}

func splitFirstToken(line string) (string, string) {
	for i, c := range line {
		if c == ' ' || c == '\t' {
			return line[:i], strings.TrimSpace(line[i:])
		}
	}
	return line, ""
}

func parseStatementTokens(toks []RawToken, d *Document, currSec *Section) (Entry, error) {
	failAt := func(sp Span, msg string) (Entry, error) {
		return Entry{}, &ConfigError{Stage: StageParse, Source: sp, Err: errors.New(msg)}
	}
	for _, tok := range toks {
		if tok.Quote == QuoteAuto && (tok.Raw == ">" || strings.HasPrefix(tok.Raw, ">") || strings.HasSuffix(tok.Raw, ">")) && !strings.HasPrefix(tok.Raw, "[") {
			return failAt(tok.Span, "CSS '>' child-path operator is not supported")
		}
		if tok.Quote == QuoteAuto && strings.HasPrefix(tok.Raw, "?[") {
			return failAt(tok.Span, "'?' query marker must appear inside brackets '[?...]'")
		}
	}
	if strings.HasPrefix(toks[0].Raw, "[") {
		if currSec != nil && currSec.Brace && len(toks) == 1 && isBracketListLiteral(toks[0].Raw) {
			val, err := parseTokenExpr(toks[0])
			if err != nil {
				return failAt(toks[0].Span, "invalid expression: "+err.Error())
			}
			return Entry{
				Anonymous: true,
				Value:     val,
				Tokens:    toks,
				Span:      toks[0].Span,
				Origin:    OriginAuthored,
			}, nil
		}
		return failAt(toks[0].Span, "mutation operators attach to the terminal target, not as a prefix")
	}
	bracketIdx := -1
	for i, tok := range toks {
		if tok.Quote == QuoteAuto && hasBracketSuffixCandidate(tok.Raw) {
			bracketIdx = i
		}
	}
	if bracketIdx >= 0 {
		segs, err := parsePathTokenList(toks[:bracketIdx+1])
		if err != nil {
			return failAt(toks[0].Span, err.Error())
		}
		for k := 0; k < len(segs)-1; k++ {
			if segs[k].Mutation != MutationNone {
				return failAt(segs[k].Span, fmt.Sprintf("mutation operator %s is only allowed on the terminal path segment", segs[k].Mutation))
			}
			if len(segs[k].Predicates) > 0 {
				return failAt(segs[k].Span, "query predicates are only allowed on the terminal path segment")
			}
			if segs[k].Name == "" {
				return failAt(segs[k].Span, "type qualifier without target name cannot be followed by path segments")
			}
		}
		leaf := segs[len(segs)-1]
		if leaf.Name == "" {
			return failAt(leaf.Span, "missing target field name before bracket operator")
		}
		if len(leaf.Predicates) > 0 && leaf.Mutation == MutationNone {
			return failAt(leaf.Span, "query-only statement is undefined; specify an explicit mutation operator")
		}
		valToks := toks[bracketIdx+1:]
		if len(valToks) > 0 && strings.HasPrefix(valToks[0].Raw, "[") && !isBracketListLiteral(valToks[0].Raw) {
			return failAt(valToks[0].Span, "operation-before-query or separated bracket operators are not supported")
		}
		if leaf.Mutation.IsDelete() {
			if len(valToks) > 0 {
				return failAt(valToks[0].Span, fmt.Sprintf("delete operator %s does not accept a payload value", leaf.Mutation))
			}
			return Entry{
				Key:           leaf.Name,
				TypeQualifier: leaf.TypeQualifier,
				Path:          segs,
				Predicates:    leaf.Predicates,
				Mutation:      leaf.Mutation,
				Bodyless:      true,
				Tokens:        toks,
				Span:          toks[0].Span,
				Origin:        OriginAuthored,
			}, nil
		}
		if len(valToks) == 0 {
			return failAt(leaf.Span, fmt.Sprintf("mutation operator %s requires a value or '{ ... }' block", leaf.Mutation))
		}
		if len(valToks) > 1 {
			return failAt(valToks[0].Span, fmt.Sprintf("mutation operator %s is only allowed on the terminal target", leaf.Mutation))
		}
		val, err := parseTokenExpr(valToks[0])
		if err != nil {
			return failAt(valToks[0].Span, "invalid expression: "+err.Error())
		}
		return Entry{
			Key:           leaf.Name,
			TypeQualifier: leaf.TypeQualifier,
			Path:          segs,
			Predicates:    leaf.Predicates,
			Mutation:      leaf.Mutation,
			Value:         val,
			Tokens:        toks,
			Span:          toks[0].Span,
			Origin:        OriginAuthored,
		}, nil
	}
	if len(toks) == 1 {
		if currSec != nil && currSec.Brace {
			val, err := parseTokenExpr(toks[0])
			if err != nil {
				return failAt(toks[0].Span, "invalid expression: "+err.Error())
			}
			return Entry{
				Anonymous: true,
				Value:     val,
				Tokens:    toks,
				Span:      toks[0].Span,
				Origin:    OriginAuthored,
			}, nil
		}
		seg0, err := parseSegmentFromRaw(toks[0].Raw, toks[0].Span)
		if err != nil {
			return failAt(toks[0].Span, err.Error())
		}
		if !identifier(seg0.Name) {
			return failAt(toks[0].Span, "invalid field name")
		}
		if !d.HasVersion || d.Version == 0 {
			if currSec != nil {
				if _, _, ok := currSec.Entry(seg0.Name); ok {
					return failAt(toks[0].Span, "duplicate field")
				}
			} else if _, _, ok := d.Entry(seg0.Name); ok {
				return failAt(toks[0].Span, "duplicate field")
			}
		}
		return Entry{
			Key:           seg0.Name,
			TypeQualifier: seg0.TypeQualifier,
			Tokens:        toks,
			Span:          toks[0].Span,
			Origin:        OriginAuthored,
		}, nil
	}
	if len(toks) == 2 {
		seg0, err := parseSegmentFromRaw(toks[0].Raw, toks[0].Span)
		if err != nil {
			return failAt(toks[0].Span, err.Error())
		}
		if currSec != nil && currSec.Brace && seg0.TypeQualifier != "" && seg0.Name == "" {
			val, err := parseTokenExpr(toks[1])
			if err != nil {
				return failAt(toks[1].Span, "invalid expression: "+err.Error())
			}
			return Entry{
				Anonymous:     true,
				TypeQualifier: seg0.TypeQualifier,
				Value:         val,
				Tokens:        toks,
				Span:          toks[0].Span,
				Origin:        OriginAuthored,
			}, nil
		}
		if !identifier(seg0.Name) {
			return failAt(toks[0].Span, "invalid field name")
		}
		if !d.HasVersion || d.Version == 0 {
			if currSec != nil {
				if _, _, ok := currSec.Entry(seg0.Name); ok {
					return failAt(toks[0].Span, "duplicate field")
				}
			} else if _, _, ok := d.Entry(seg0.Name); ok {
				return failAt(toks[0].Span, "duplicate field")
			}
		}
		val, err := parseTokenExpr(toks[1])
		if err != nil {
			return failAt(toks[1].Span, "invalid expression: "+err.Error())
		}
		var entryPath []PathSegment
		if seg0.TypeQualifier != "" || seg0.Quoted {
			entryPath = []PathSegment{seg0}
		}
		return Entry{
			Key:           seg0.Name,
			TypeQualifier: seg0.TypeQualifier,
			Path:          entryPath,
			Value:         val,
			Tokens:        toks,
			Span:          toks[0].Span,
			Origin:        OriginAuthored,
		}, nil
	}
	segs, err := parsePathTokenList(toks[:len(toks)-1])
	if err != nil {
		return failAt(toks[0].Span, err.Error())
	}
	for k := 0; k < len(segs)-1; k++ {
		if segs[k].Name == "" {
			return failAt(segs[k].Span, "type qualifier without target name cannot be followed by path segments")
		}
	}
	leaf := segs[len(segs)-1]
	if leaf.Name == "" {
		return failAt(leaf.Span, "missing target field name before value")
	}
	val, err := parseTokenExpr(toks[len(toks)-1])
	if err != nil {
		return failAt(toks[len(toks)-1].Span, "invalid expression: "+err.Error())
	}
	return Entry{
		Key:           leaf.Name,
		TypeQualifier: leaf.TypeQualifier,
		Path:          segs,
		Value:         val,
		Tokens:        toks,
		Span:          toks[0].Span,
		Origin:        OriginAuthored,
	}, nil
}

func isBracketListLiteral(raw string) bool {
	if len(raw) < 2 || raw[0] != '[' || raw[len(raw)-1] != ']' {
		return false
	}
	inner := strings.TrimSpace(raw[1 : len(raw)-1])
	if inner == "" {
		return true
	}
	if strings.HasPrefix(inner, "?") {
		return false
	}
	if _, ok := parseMutationOperator(inner); ok {
		return false
	}
	_, err := ParseExpr(raw)
	return err == nil
}

func hasBracketSuffixCandidate(raw string) bool {
	if raw == "" || raw[0] == '`' || raw[0] == '[' {
		return false
	}
	inDouble := false
	parenDepth := 0
	for i := 0; i < len(raw); i++ {
		c := raw[i]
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
		switch c {
		case '"':
			inDouble = true
		case '(':
			parenDepth++
		case ')':
			if parenDepth > 0 {
				parenDepth--
			}
		case '[':
			if parenDepth == 0 {
				return true
			}
		}
	}
	return false
}

func parseTokenExpr(tok RawToken) (Expr, error) {
	if tok.Quote == QuoteBacktick {
		return Literal{
			Value:  tok.Value,
			Quote:  QuoteBacktick,
			Span:   tok.Span,
			Origin: OriginAuthored,
		}, nil
	}
	return ParseExprWithSpan(tok.Raw, tok.Span)
}

func scanLineTokens(line, sourceName string, lineNo, startCol, startOffset int) ([]RawToken, error) {
	var toks []RawToken
	i := 0
	n := len(line)
	for i < n {
		for i < n && (line[i] == ' ' || line[i] == '\t') {
			i++
		}
		if i >= n {
			break
		}
		if line[i] == '#' && (i == 0 || line[i-1] == ' ' || line[i-1] == '\t') {
			break
		}
		tokStart := i
		sp := Span{
			Source: sourceName,
			Line:   lineNo,
			Column: startCol + tokStart,
			Offset: startOffset + tokStart,
		}
		failToken := func(msg string) error {
			if len(toks) > 0 {
				return &ConfigError{
					Stage:  StageParse,
					Source: sp,
					Err:    fmt.Errorf("invalid expression: %s", msg),
				}
			}
			return errors.New(msg)
		}
		if line[i] == '`' {
			end := strings.IndexByte(line[i+1:], '`')
			if end < 0 {
				return nil, failToken("unterminated backtick string")
			}
			raw := line[i : i+1+end+1]
			val := strings.ReplaceAll(line[i+1:i+1+end], "\r", "")
			i += 1 + end + 1
			if i < n && line[i] != ' ' && line[i] != '\t' {
				return nil, failToken(fmt.Sprintf("unexpected character %q after raw string", line[i]))
			}
			toks = append(toks, RawToken{
				Raw:   raw,
				Value: val,
				Quote: QuoteBacktick,
				Span:  sp,
			})
			continue
		}
		inDouble := false
		inBacktick := false
		parenDepth := 0
		bracketDepth := 0
		braceDepth := 0
		quoteStyle := QuoteAuto
		if line[i] == '"' {
			quoteStyle = QuoteDouble
		}
		for i < n {
			c := line[i]
			if inDouble {
				if c == '\\' {
					if i+1 >= n {
						return nil, failToken("unterminated quote")
					}
					i += 2
					continue
				}
				if c == '"' {
					inDouble = false
					i++
					// Allow immediate [...] suffix after quoted path segment like "a b"[~]
					if i < n && line[i] == '[' {
						quoteStyle = QuoteAuto
						continue
					}
					if parenDepth == 0 && bracketDepth == 0 && braceDepth == 0 {
						break
					}
					continue
				}
				i++
				continue
			}
			if inBacktick {
				if c == '`' {
					inBacktick = false
				}
				i++
				continue
			}
			if c == '"' {
				inDouble = true
				i++
				continue
			}
			if c == '`' {
				inBacktick = true
				i++
				continue
			}
			if c == '(' {
				parenDepth++
				i++
				continue
			}
			if c == ')' {
				if parenDepth > 0 {
					parenDepth--
				}
				i++
				continue
			}
			if c == '[' && parenDepth == 0 {
				bracketDepth++
				i++
				continue
			}
			if c == ']' && bracketDepth > 0 && parenDepth == 0 {
				bracketDepth--
				i++
				continue
			}
			if c == '{' && parenDepth == 0 && bracketDepth == 0 {
				braceDepth++
				i++
				continue
			}
			if c == '}' && braceDepth > 0 && parenDepth == 0 && bracketDepth == 0 {
				braceDepth--
				i++
				continue
			}
			if (c == ' ' || c == '\t') && parenDepth == 0 && bracketDepth == 0 && braceDepth == 0 {
				break
			}
			i++
		}
		if inDouble {
			return nil, failToken("unterminated quote")
		}
		if inBacktick {
			return nil, failToken("unterminated backtick string")
		}
		if bracketDepth > 0 {
			return nil, failToken("unterminated bracket expression")
		}
		if braceDepth > 0 {
			return nil, failToken("unterminated map expression")
		}
		if parenDepth > 0 {
			return nil, failToken("unterminated call")
		}
		raw := line[tokStart:i]
		val := raw
		if quoteStyle == QuoteDouble {
			unq, err := strconv.Unquote(raw)
			if err != nil {
				return nil, fmt.Errorf("invalid quoted token %s: %w", raw, err)
			}
			val = unq
		}
		toks = append(toks, RawToken{
			Raw:   raw,
			Value: val,
			Quote: quoteStyle,
			Span:  sp,
		})
	}
	return toks, nil
}

func parsePathTokenList(toks []RawToken) ([]PathSegment, error) {
	segs := make([]PathSegment, 0, len(toks))
	for _, tok := range toks {
		seg, err := parseSegmentFromRaw(tok.Raw, tok.Span)
		if err != nil {
			return nil, err
		}
		segs = append(segs, seg)
	}
	return segs, nil
}

func parseSegmentFromRaw(raw string, sp Span) (PathSegment, error) {
	if raw == ">" || strings.Contains(raw, ">") && !strings.HasPrefix(raw, "\"") && !strings.HasPrefix(raw, "[") {
		if !strings.Contains(raw, "[") {
			return PathSegment{}, errors.New("CSS '>' child-path operator is not supported")
		}
	}
	if strings.HasPrefix(raw, "?[") || raw == "?" {
		return PathSegment{}, errors.New("'?' query marker must appear inside brackets '[?...]'")
	}
	if strings.HasPrefix(raw, "[") {
		return PathSegment{}, errors.New("mutation operators attach to the terminal target, not as a prefix")
	}

	rest := raw
	typeQual := ""
	if rest != "" && rest[0] != '"' {
		if colon := strings.IndexByte(rest, ':'); colon > 0 && !strings.HasPrefix(rest[colon:], "://") {
			bracketBefore := strings.IndexByte(rest[:colon], '[')
			if bracketBefore < 0 {
				if !identifier(rest[:colon]) {
					return PathSegment{}, fmt.Errorf("invalid type qualifier %q", rest[:colon])
				}
				typeQual = rest[:colon]
				rest = rest[colon+1:]
			}
		}
	}

	var name string
	var quoted bool
	var suffix string
	if rest == "" {
		if typeQual == "" {
			return PathSegment{}, errors.New("empty path component")
		}
		return PathSegment{
			TypeQualifier: typeQual,
			Span:          sp,
		}, nil
	}

	if rest[0] == '"' {
		end := 1
		escaped := false
		closed := false
		for end < len(rest) {
			if escaped {
				escaped = false
				end++
				continue
			}
			if rest[end] == '\\' {
				escaped = true
				end++
				continue
			}
			if rest[end] == '"' {
				closed = true
				end++
				break
			}
			end++
		}
		if !closed {
			return PathSegment{}, fmt.Errorf("unterminated quoted path component at column %d", sp.Column)
		}
		unq, err := strconv.Unquote(rest[:end])
		if err != nil {
			return PathSegment{}, fmt.Errorf("invalid quoted path component at column %d: %w", sp.Column, err)
		}
		name = unq
		quoted = true
		suffix = rest[end:]
	} else {
		brIdx := strings.IndexByte(rest, '[')
		if brIdx >= 0 {
			name = rest[:brIdx]
			suffix = rest[brIdx:]
		} else {
			name = rest
		}
		if name == "" {
			return PathSegment{}, fmt.Errorf("missing target name in %q at column %d", raw, sp.Column)
		}
		if !validPathComponent(name) {
			return PathSegment{}, fmt.Errorf("invalid path component %q at column %d", name, sp.Column)
		}
	}

	var preds []Predicate
	var mut MutationKind
	if suffix != "" {
		if suffix[0] != '[' {
			return PathSegment{}, fmt.Errorf("unexpected suffix %q in path component %q", suffix, raw)
		}
		var consumed int
		var err error
		preds, mut, consumed, err = parseBracketSuffix(suffix, advanceSpan(sp, len(raw)-len(suffix)))
		if err != nil {
			return PathSegment{}, err
		}
		if consumed != len(suffix) {
			return PathSegment{}, fmt.Errorf("unexpected trailing characters %q in path component %q", suffix[consumed:], raw)
		}
	}
	return PathSegment{
		TypeQualifier: typeQual,
		Name:          name,
		Quoted:        quoted,
		Predicates:    preds,
		Mutation:      mut,
		Span:          sp,
	}, nil
}

func findUnclosedBacktick(line string) (bool, int) {
	inDouble := false
	for i := 0; i < len(line); i++ {
		c := line[i]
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
		if c == '"' {
			inDouble = true
			continue
		}
		if c == '#' && (i == 0 || line[i-1] == ' ' || line[i-1] == '\t') {
			return false, 0
		}
		if c == '`' {
			end := strings.IndexByte(line[i+1:], '`')
			if end < 0 {
				return true, i
			}
			i += 1 + end
		}
	}
	return false, 0
}

func isOnlySpaceOrTab(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] != ' ' && s[i] != '\t' {
			return false
		}
	}
	return true
}

func findOpeningBrace(line string) (string, bool, bool, int, error) {
	n := len(line)
	inQuote := false
	inBacktick := false
	bracketDepth := 0
	escaped := false
	for i := 0; i < n; i++ {
		c := line[i]
		if inQuote {
			if escaped {
				escaped = false
				continue
			}
			if c == '\\' {
				escaped = true
				continue
			}
			if c == '"' {
				inQuote = false
			}
			continue
		}
		if inBacktick {
			if c == '`' {
				inBacktick = false
			}
			continue
		}
		if c == '"' {
			inQuote = true
			continue
		}
		if c == '`' {
			inBacktick = true
			continue
		}
		if c == '[' {
			bracketDepth++
			continue
		}
		if c == ']' && bracketDepth > 0 {
			bracketDepth--
			continue
		}
		if bracketDepth == 0 && c == '#' && (i == 0 || line[i-1] == ' ' || line[i-1] == '\t') {
			break
		}
		if bracketDepth == 0 && c == '{' {
			rem := strings.TrimSpace(line[i+1:])
			if rem == "" || strings.HasPrefix(rem, "#") {
				return strings.TrimSpace(line[:i]), true, false, i, nil
			}
			if strings.HasPrefix(rem, "}") {
				afterClose := strings.TrimSpace(rem[1:])
				if afterClose == "" || strings.HasPrefix(afterClose, "#") {
					return strings.TrimSpace(line[:i]), true, true, i, nil
				}
			}
			if hasBalancedBraceOnLine(line[i:]) {
				return "", false, false, 0, nil
			}
			return "", false, false, 0, errors.New("unexpected tokens after '{'")
		}
	}
	if inQuote {
		return "", false, false, 0, errors.New("unterminated quote")
	}
	if inBacktick {
		return "", false, false, 0, errors.New("unterminated backtick string")
	}
	return "", false, false, 0, nil
}

func hasBalancedBraceOnLine(s string) bool {
	depth := 0
	inQuote := false
	inBacktick := false
	escaped := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if inQuote {
			if escaped {
				escaped = false
				continue
			}
			if c == '\\' {
				escaped = true
				continue
			}
			if c == '"' {
				inQuote = false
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
			inQuote = true
		case '`':
			inBacktick = true
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				after := strings.TrimSpace(s[i+1:])
				return after == "" || strings.HasPrefix(after, "#")
			}
		}
	}
	return false
}

func validPathComponent(s string) bool {
	if s == "" {
		return false
	}
	for i, c := range []byte(s) {
		if !(c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || i > 0 && (c >= '0' && c <= '9' || c == '-' || c == '.' || c == '/')) {
			return false
		}
	}
	return true
}

func parseMultilineBacktick(scan *bufio.Scanner, sourceName, afterOpen string, openSpan Span, lineNo *int, nextOffset int) (Literal, int, error) {
	type rawBodyLine struct {
		text   string
		lineNo int
		offset int
	}
	hasInlineOpeningContent := strings.TrimSpace(afterOpen) != ""
	var body []rawBodyLine
	for scan.Scan() {
		*lineNo++
		raw := scan.Text()
		clean := strings.ReplaceAll(raw, "\r", "")
		closeIdx := strings.IndexByte(clean, '`')
		if closeIdx < 0 {
			body = append(body, rawBodyLine{
				text:   clean,
				lineNo: *lineNo,
				offset: nextOffset,
			})
			nextOffset += len(raw) + 1
			continue
		}
		afterClose := strings.TrimSpace(clean[closeIdx+1:])
		if afterClose != "" && !strings.HasPrefix(afterClose, "#") {
			return Literal{}, 0, &ConfigError{
				Stage: StageParse,
				Source: Span{
					Source: sourceName,
					Line:   *lineNo,
					Column: closeIdx + 2,
					Offset: nextOffset + closeIdx + 1,
				},
				Err: errors.New("unexpected token after closing backtick"),
			}
		}
		nextOffset += len(raw) + 1
		beforeClose := clean[:closeIdx]
		if isOnlySpaceOrTab(beforeClose) {
			prefix := beforeClose
			var out strings.Builder
			if hasInlineOpeningContent {
				if !strings.HasPrefix(afterOpen, prefix) {
					return Literal{}, 0, &ConfigError{
						Stage:  StageParse,
						Source: openSpan,
						Err:    fmt.Errorf("multiline backtick line has insufficient indentation (expected %d-byte prefix matching closing delimiter)", len(prefix)),
					}
				}
				out.WriteString(afterOpen[len(prefix):])
				out.WriteByte('\n')
			}
			for _, bl := range body {
				if isOnlySpaceOrTab(bl.text) {
					if prefix != "" && strings.HasPrefix(bl.text, prefix) {
						out.WriteString(bl.text[len(prefix):])
					}
					out.WriteByte('\n')
					continue
				}
				if !strings.HasPrefix(bl.text, prefix) {
					return Literal{}, 0, &ConfigError{
						Stage: StageParse,
						Source: Span{
							Source: sourceName,
							Line:   bl.lineNo,
							Column: 1,
							Offset: bl.offset,
						},
						Err: fmt.Errorf("multiline backtick line has insufficient indentation (expected %d-byte prefix matching closing delimiter)", len(prefix)),
					}
				}
				out.WriteString(bl.text[len(prefix):])
				out.WriteByte('\n')
			}
			return Literal{
				Value:  out.String(),
				Quote:  QuoteBacktickMultiline,
				Indent: prefix,
				Span:   openSpan,
				Origin: OriginAuthored,
			}, nextOffset, nil
		}
		// Closing delimiter shares a line with content: no trimming occurs.
		var out strings.Builder
		if hasInlineOpeningContent {
			out.WriteString(afterOpen)
			out.WriteByte('\n')
		}
		for _, bl := range body {
			out.WriteString(bl.text)
			out.WriteByte('\n')
		}
		out.WriteString(beforeClose)
		return Literal{
			Value:  out.String(),
			Quote:  QuoteBacktick,
			Span:   openSpan,
			Origin: OriginAuthored,
		}, nextOffset, nil
	}
	if err := scan.Err(); err != nil {
		return Literal{}, 0, err
	}
	return Literal{}, 0, &ConfigError{
		Stage:  StageParse,
		Source: openSpan,
		Err:    errors.New("unterminated backtick string"),
	}
}

func needsQuote(s string) bool {
	if s == "" {
		return false
	}
	for i, c := range []byte(s) {
		if !(c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || i > 0 && (c >= '0' && c <= '9' || c == '-' || c == '.' || c == '/')) {
			return true
		}
	}
	return false
}

func identifier(s string) bool {
	if s == "" {
		return false
	}
	for i, c := range []byte(s) {
		if !(c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || i > 0 && (c >= '0' && c <= '9' || c == '-' || c == '.')) {
			return false
		}
	}
	return true
}

func validIdentity(s string) bool {
	if s == "" {
		return false
	}
	for i, c := range []byte(s) {
		if !(c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || i > 0 && (c >= '0' && c <= '9' || c == '-' || c == '.' || c == '/')) {
			return false
		}
	}
	return true
}

func formatPathSegment(seg PathSegment) string {
	var b strings.Builder
	if seg.TypeQualifier != "" {
		b.WriteString(seg.TypeQualifier)
		b.WriteByte(':')
	}
	if seg.Name != "" {
		if seg.Quoted || needsQuote(seg.Name) {
			b.WriteString(strconv.Quote(seg.Name))
		} else {
			b.WriteString(seg.Name)
		}
	}
	b.WriteString(FormatPredicates(seg.Predicates))
	b.WriteString(seg.Mutation.String())
	return b.String()
}

// Format never resolves values and retains the position of every root item,
// including comments between sections and trailing comments.
func Format(d *Document) string {
	var b strings.Builder
	var write func([]Item, string)
	write = func(items []Item, indent string) {
		for _, item := range items {
			switch v := item.(type) {
			case Header:
				if d.Identity != "" {
					fmt.Fprintf(&b, "config for %s version %d\n", d.Identity, d.Version)
				} else if d.HasVersion {
					fmt.Fprintf(&b, "config_version %d\n", d.Version)
				}
			case Version:
				if d.Identity != "" {
					fmt.Fprintf(&b, "config for %s version %d\n", d.Identity, d.Version)
				} else if d.HasVersion {
					fmt.Fprintf(&b, "config_version %d\n", d.Version)
				}
			case *Section:
				header := formatPathSegment(PathSegment{
					TypeQualifier: v.TypeQualifier,
					Name:          v.Name,
					Quoted:        v.Quoted,
					Predicates:    v.Predicates,
					Mutation:      v.Mutation,
				})
				if v.Brace {
					if v.EmptyBrace && len(v.Items) == 0 && len(v.Sections) == 0 {
						if header == "" {
							fmt.Fprintf(&b, "%s{}\n", indent)
						} else {
							fmt.Fprintf(&b, "%s%s {}\n", indent, header)
						}
						continue
					}
					if header == "" {
						fmt.Fprintf(&b, "%s{\n", indent)
					} else {
						fmt.Fprintf(&b, "%s%s {\n", indent, header)
					}
					subSections := false
					for _, i := range v.Items {
						if _, ok := i.(*Section); ok {
							subSections = true
							break
						}
					}
					write(v.Items, indent+"    ")
					if !subSections && len(v.Sections) > 0 {
						for _, sub := range v.Sections {
							write([]Item{sub}, indent+"    ")
						}
					}
					fmt.Fprintf(&b, "%s}\n", indent)
				} else {
					mutStr := v.Mutation.String()
					if mutStr != "" {
						fmt.Fprintf(&b, "%ssection%s %s\n", indent, mutStr, v.Name)
					} else {
						fmt.Fprintf(&b, "%ssection %s\n", indent, v.Name)
					}
					subSections := false
					for _, i := range v.Items {
						if _, ok := i.(*Section); ok {
							subSections = true
							break
						}
					}
					write(v.Items, indent+"    ")
					if !subSections && len(v.Sections) > 0 {
						for _, sub := range v.Sections {
							write([]Item{sub}, indent+"    ")
						}
					}
					fmt.Fprintf(&b, "%send\n", indent)
				}
			case Entry:
				if v.Anonymous {
					if v.TypeQualifier != "" {
						fmt.Fprintf(&b, "%s%s: %s\n", indent, v.TypeQualifier, FormatExpr(v.Value))
					} else {
						fmt.Fprintf(&b, "%s%s\n", indent, FormatExpr(v.Value))
					}
					continue
				}
				var head string
				if len(v.Path) > 0 {
					parts := make([]string, len(v.Path))
					for i, seg := range v.Path {
						parts[i] = formatPathSegment(seg)
					}
					head = strings.Join(parts, " ")
				} else {
					head = formatPathSegment(PathSegment{
						TypeQualifier: v.TypeQualifier,
						Name:          v.Key,
						Predicates:    v.Predicates,
						Mutation:      v.Mutation,
					})
				}
				if v.Bodyless || v.Value == nil {
					fmt.Fprintf(&b, "%s%s\n", indent, head)
				} else {
					fmt.Fprintf(&b, "%s%s %s\n", indent, head, FormatExpr(v.Value))
				}
			case Comment:
				marker := "#"
				if v.Kind == DocumentationComment {
					marker = "##"
				}
				fmt.Fprintf(&b, "%s%s", indent, marker)
				if v.Text != "" {
					if v.Kind == UserComment && (!d.HasVersion || d.Version == 0) && strings.HasPrefix(v.Text, "#") {
						// Retain legacy heading spelling. In v1 the separating
						// space is mandatory to retain user ownership on reload.
						b.WriteString(v.Text)
					} else {
						b.WriteString(" " + v.Text)
					}
				}
				b.WriteByte('\n')
			case Blank:
				b.WriteByte('\n')
			case Raw:
				fmt.Fprintf(&b, "%s%s\n", indent, v.Text)
			}
		}
	}
	version, sections := false, false
	for _, i := range d.Items {
		switch i.(type) {
		case Header, Version:
			version = true
		case *Section:
			sections = true
		}
	}
	if d.HasVersion && !version {
		if d.Identity != "" {
			fmt.Fprintf(&b, "config for %s version %d\n", d.Identity, d.Version)
		} else {
			fmt.Fprintf(&b, "config_version %d\n", d.Version)
		}
	}
	write(d.Items, "")
	if !sections {
		for i, s := range d.Sections {
			if i > 0 {
				b.WriteByte('\n')
			}
			write([]Item{s}, "")
		}
	}
	return b.String()
}

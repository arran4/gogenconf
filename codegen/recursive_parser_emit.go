package codegen

import (
	"bytes"
	"fmt"
	"strings"

	m "github.com/arran4/gogenconf"
)

func (sp *schemaParserGen) emitStructEngines(b *bytes.Buffer) {
	for _, tm := range sp.mg.structOrder {
		sp.emitSingleStructEngine(b, tm)
	}
}

func (sp *schemaParserGen) emitSingleStructEngine(b *bytes.Buffer, tm *m.TypeModel) {
	mg := sp.mg
	sid := mg.structIDs[tm]
	structGo := mg.resolveTypeExpr(tm.GoType, tm.ImportPath)
	p := func(f string, a ...any) { fmt.Fprintf(b, f, a...) }

	// 1. Per-field scalar decoders for scalar/slice-scalar/map-key/map-scalar fields.
	for idx, f := range tm.Fields {
		if f.InputOnly || f.RuntimeOnly {
			continue
		}
		sp.emitFieldScalarAndKeyHelpers(b, sid, idx, f)
	}

	// 2. applyDefaults_<SID>
	p("func applyDefaults_%s(rt *schemaComposeCtx, st *schemaState_%s, pathPrefix, layer string) error {\n", sid, sid)
	p("\t_ = rt\n\t_ = pathPrefix\n\t_ = layer\n\tst.set = true\n")
	for idx, f := range tm.Fields {
		if f.InputOnly || f.RuntimeOnly || f.Policy == m.ProviderBacked {
			continue
		}
		fpExpr := fmt.Sprintf("rt.joinPath(pathPrefix, %q)", f.Key)
		base := unwrapPtr(f.Type)
		if base == nil {
			continue
		}
		switch base.Kind {
		case m.KindScalar:
			if f.Default != nil {
				exCode, err := expressionWithPkg(f.Default, strings.TrimSuffix(sp.rt(), "."))
				if err == nil {
					p("\tif !st.f_%d_set && !st.f_%d_deleted {\n", idx, idx)
					p("\t\tdv, err := decodeFieldScalar_%s_%d(rt, %s, %s, %sSpan{Source: layer}, %t)\n",
						sid, idx, exCode, fpExpr, sp.rt(), f.Sensitive)
					p("\t\tif err != nil {\n\t\t\treturn err\n\t\t}\n")
					p("\t\tst.val.%s = dv\n\t\tst.f_%d_set = true\n\t\trt.record(%s, layer, %sSpan{Source: layer}, true)\n\t}\n",
						f.GoName, idx, fpExpr, sp.rt())
				}
			}
		case m.KindSlice:
			elBase := unwrapPtr(base.ElemType)
			if f.Default != nil && elBase != nil && elBase.Kind == m.KindScalar {
				exCode, err := expressionWithPkg(f.Default, strings.TrimSuffix(sp.rt(), "."))
				if err == nil {
					p("\tif !st.f_%d_set && !st.f_%d_deleted {\n", idx, idx)
					p("\t\titems, err := decodeSliceScalarExpr_%s_%d(rt, %s, %s, %sSpan{Source: layer}, %t)\n",
						sid, idx, exCode, fpExpr, sp.rt(), f.Sensitive)
					p("\t\tif err != nil {\n\t\t\treturn err\n\t\t}\n")
					p("\t\tst.f_%d_sl = items\n\t\tst.f_%d_set = true\n\t\trt.record(%s, layer, %sSpan{Source: layer}, true)\n\t}\n",
						idx, idx, fpExpr, sp.rt())
				}
			}
		case m.KindStruct:
			if sp.typeHasDefaults(base, map[*m.TypeModel]bool{}) {
				csid := mg.structIDs[base]
				p("\tif st.f_%d_st == nil && !st.f_%d_deleted {\n\t\tst.f_%d_st = newState_%s()\n\t}\n", idx, idx, idx, csid)
				p("\tif st.f_%d_st != nil {\n\t\tif err := applyDefaults_%s(rt, st.f_%d_st, %s, layer); err != nil {\n\t\t\treturn err\n\t\t}\n\t}\n",
					idx, csid, idx, fpExpr)
			}
		}
	}
	p("\treturn nil\n}\n\n")

	// 3. applyDocLayer_<SID> (only used as entry on root or nested documents)
	p("func applyDocLayer_%s(rt *schemaComposeCtx, st *schemaState_%s, doc *%sDocument, layer string) error {\n", sid, sid, sp.rt())
	p("\tif doc == nil {\n\t\treturn nil\n\t}\n\tst.set = true\n")
	p("\tfor _, item := range doc.Items {\n")
	p("\t\tsnap := st.clone()\n\t\tsnapLast := rt.cloneLast()\n\t\tsnapDiagLen := len(rt.diags)\n")
	p("\t\tif err := applyItem_%s(rt, st, item, \"\", layer, false); err != nil {\n", sid)
	p("\t\t\t*st = *snap\n\t\t\trt.last = snapLast\n\t\t\trt.diags = rt.diags[:snapDiagLen]\n\t\t\treturn err\n\t\t}\n")
	p("\t}\n\treturn nil\n}\n\n")

	// 4. applyItem_<SID>
	p("func applyItem_%s(rt *schemaComposeCtx, st *schemaState_%s, item %sItem, pathPrefix, layer string, strictConcrete bool) error {\n", sid, sid, sp.rt())
	p("\tswitch v := item.(type) {\n")
	p("\tcase %sEntry:\n", sp.rt())
	p("\t\tif v.Anonymous {\n\t\t\treturn nil\n\t\t}\n")
	p("\t\tsegs := v.Path\n")
	p("\t\tif len(segs) == 0 {\n")
	p("\t\t\tsegs = []%sPathSegment{{Name: v.Key, TypeQualifier: v.TypeQualifier, Predicates: v.Predicates, Mutation: v.Mutation, Span: v.Span}}\n", sp.rt())
	p("\t\t}\n")
	p("\t\treturn applyPath_%s(rt, st, segs, v, pathPrefix, layer, strictConcrete)\n", sid)
	p("\tcase *%sSection:\n", sp.rt())
	p("\t\treturn applySectionField_%s(rt, st, v, pathPrefix, layer, strictConcrete)\n", sid)
	p("\tdefault:\n\t\treturn nil\n\t}\n}\n\n")

	// 5. applyPath_<SID>
	sp.emitStructApplyPath(b, tm, sid)

	// 6. applyFieldEntry_<SID>
	sp.emitStructApplyFieldEntry(b, tm, sid)

	// 7. applySectionField_<SID>
	sp.emitStructApplySectionField(b, tm, sid)

	// 8. Map & Slice container item helpers for fields on tm
	for idx, f := range tm.Fields {
		if f.InputOnly || f.RuntimeOnly {
			continue
		}
		base := unwrapPtr(f.Type)
		if base == nil {
			continue
		}
		switch base.Kind {
		case m.KindMap:
			sp.emitMapFieldHelpers(b, sid, idx, f, base)
		case m.KindSlice:
			sp.emitSliceFieldHelpers(b, sid, idx, f, base)
		}
	}

	// 9. evalPredicates_<SID> and evalFieldPred_<SID>
	sp.emitStructPredicates(b, tm, sid)

	// 10. schemaPathPresent_<SID>
	sp.emitStructPathPresent(b, tm, sid)

	// 11. finalize_<SID>
	sp.emitStructFinalize(b, tm, sid, structGo)
}

func (sp *schemaParserGen) typeHasDefaults(tm *m.TypeModel, seen map[*m.TypeModel]bool) bool {
	if tm == nil || seen[tm] {
		return false
	}
	seen[tm] = true
	for _, f := range tm.Fields {
		if f.InputOnly || f.RuntimeOnly || f.Policy == m.ProviderBacked {
			continue
		}
		if f.Default != nil {
			return true
		}
		base := unwrapPtr(f.Type)
		if base != nil && base.Kind == m.KindStruct && sp.typeHasDefaults(base, seen) {
			return true
		}
	}
	return false
}

func (sp *schemaParserGen) emitFieldScalarAndKeyHelpers(b *bytes.Buffer, sid string, idx int, f m.FieldModel) {
	p := func(fStr string, a ...any) { fmt.Fprintf(b, fStr, a...) }
	base := unwrapPtr(f.Type)
	if base == nil {
		return
	}
	switch base.Kind {
	case m.KindScalar:
		fullT := sp.mg.fullGoType(f.Type)
		sp.emitExprScalarDecoderFunc(b, fmt.Sprintf("decodeFieldScalar_%s_%d", sid, idx), fullT, f.Type, &f)
		sp.emitBuiltinPredCompareFunc(b, fmt.Sprintf("compareScalarVal_%s_%d", sid, idx), fullT, f.Type, &f)
	case m.KindSlice:
		sp.emitSliceScalarHelpers(b, sid, idx, base, &f)
	case m.KindMap:
		keyModel := base.KeyType
		if keyModel == nil {
			keyModel = &m.TypeModel{Kind: m.KindScalar, GoType: "string"}
		}
		keyGo := sp.mapKeyGoType(f)
		var kp *m.ParserSpec
		if f.KeyParser != nil {
			kp = f.KeyParser
		} else {
			kp = sp.mg.model.EffectiveParser(nil, keyModel)
		}
		p("func decodeMapKey_%s_%d(rt *schemaComposeCtx, rawKey string, path string, sp %sSpan) (%s, error) {\n", sid, idx, sp.rt(), keyGo)
		if kp != nil {
			p("\tvar zeroKey %s\n\tif len(rawKey) > 65536 {\n\t\treturn zeroKey, rt.errAt(%sStageConvert, path, sp, false, fmt.Errorf(\"custom expression exceeds 65536 bytes\"))\n\t}\n", keyGo, sp.rt())
			fn := sp.mg.qualifyFuncRef(kp.ImportPath, kp.FuncName, kp.FuncRef)
			if kp.ReturnsError {
				p("\tk, err := %s(rawKey)\n\tif err != nil {\n\t\treturn k, rt.errAt(%sStageConvert, path, sp, false, err)\n\t}\n\treturn k, nil\n}\n\n", fn, sp.rt())
			} else {
				p("\treturn %s(rawKey), nil\n}\n\n", fn)
			}
		} else {
			sp.emitRawStringParseReturn(b, keyGo, keyModel.GoType, "rawKey", "sp", "path", "false")
			p("}\n\n")
		}
		vBase := unwrapPtr(base.ElemType)
		if vBase != nil && vBase.Kind == m.KindScalar {
			vGo := sp.mg.fullGoType(base.ElemType)
			sp.emitExprScalarDecoderFunc(b, fmt.Sprintf("decodeFieldScalar_%s_%d", sid, idx), vGo, base.ElemType, &f)
			sp.emitBuiltinPredCompareFunc(b, fmt.Sprintf("compareScalarVal_%s_%d", sid, idx), vGo, base.ElemType, &f)
		} else if vBase != nil && vBase.Kind == m.KindSlice {
			sp.emitSliceScalarHelpers(b, sid, idx, vBase, &f)
		}
	}
}

func (sp *schemaParserGen) emitSliceScalarHelpers(b *bytes.Buffer, sid string, idx int, sliceTM *m.TypeModel, f *m.FieldModel) {
	p := func(fStr string, a ...any) { fmt.Fprintf(b, fStr, a...) }
	elBase := unwrapPtr(sliceTM.ElemType)
	if elBase == nil || elBase.Kind != m.KindScalar {
		return
	}
	elemGo := sp.mg.fullGoType(sliceTM.ElemType)
	sp.emitExprScalarDecoderFunc(b, fmt.Sprintf("decodeFieldScalar_%s_%d", sid, idx), elemGo, sliceTM.ElemType, f)
	sp.emitBuiltinPredCompareFunc(b, fmt.Sprintf("compareScalarVal_%s_%d", sid, idx), elemGo, sliceTM.ElemType, f)
	p("func decodeSliceScalarExpr_%s_%d(rt *schemaComposeCtx, e %sExpr, path string, sp %sSpan, sensitive bool) ([]%s, error) {\n",
		sid, idx, sp.rt(), sp.rt(), elemGo)
	p("\tswitch lv := e.(type) {\n")
	p("\tcase %sList:\n\t\tout := make([]%s, 0, len(lv.Items))\n", sp.rt(), elemGo)
	p("\t\tfor i, it := range lv.Items {\n\t\t\tep := fmt.Sprintf(\"%%s[%%d]\", path, i)\n")
	p("\t\t\tv, err := decodeFieldScalar_%s_%d(rt, it, ep, %sSpanOf(it), sensitive)\n\t\t\tif err != nil {\n\t\t\t\treturn nil, err\n\t\t\t}\n\t\t\tout = append(out, v)\n\t\t}\n\t\treturn out, nil\n",
		sid, idx, sp.rt())
	p("\tcase %sLiteral:\n", sp.rt())
	if sp.mg.model.EffectiveParser(f, elBase) != nil {
		p("\t\tv, err := decodeFieldScalar_%s_%d(rt, lv, path+\"[0]\", lv.Span, sensitive)\n\t\tif err != nil {\n\t\t\treturn nil, err\n\t\t}\n\t\treturn []%s{v}, nil\n",
			sid, idx, elemGo)
	} else {
		p("\t\tparts := strings.Split(lv.Value, \",\")\n\t\tout := make([]%s, 0, len(parts))\n", elemGo)
		p("\t\tfor i, part := range parts {\n\t\t\ttrimmed := strings.TrimSpace(part)\n\t\t\tif trimmed == \"\" && len(parts) == 1 {\n\t\t\t\treturn out, nil\n\t\t\t}\n")
		p("\t\t\tv, err := decodeFieldScalar_%s_%d(rt, %sLiteral{Value: trimmed, Span: lv.Span}, fmt.Sprintf(\"%%s[%%d]\", path, i), lv.Span, sensitive)\n\t\t\tif err != nil {\n\t\t\t\treturn nil, err\n\t\t\t}\n\t\t\tout = append(out, v)\n\t\t}\n\t\treturn out, nil\n",
			sid, idx, sp.rt())
	}
	p("\tdefault:\n\t\treturn nil, rt.errAt(%sStageConvert, path, sp, sensitive, fmt.Errorf(\"expected list or scalar for slice\"))\n\t}\n}\n\n", sp.rt())
}

func (sp *schemaParserGen) emitExprScalarDecoderFunc(b *bytes.Buffer, fnName, goType string, tm *m.TypeModel, ownerField *m.FieldModel) {
	p := func(fStr string, a ...any) { fmt.Fprintf(b, fStr, a...) }
	base := unwrapPtr(tm)
	isPtr := tm != nil && tm.Kind == m.KindPointer

	p("func %s(rt *schemaComposeCtx, e %sExpr, path string, sp %sSpan, sensitive bool) (%s, error) {\n", fnName, sp.rt(), sp.rt(), goType)
	if isPtr {
		innerGo := sp.mg.fullGoType(tm.ElemType)
		p("\tvar zeroPtr %s\n", goType)
		p("\t_ = zeroPtr\n")
		p("\tval, err := func() (%s, error) {\n", innerGo)
		sp.emitExprDecodeBody(b, innerGo, base, ownerField, "\t\t")
		p("\t}()\n\tif err != nil {\n\t\treturn nil, err\n\t}\n\treturn &val, nil\n}\n\n")
	} else {
		sp.emitExprDecodeBody(b, goType, base, ownerField, "\t")
		p("}\n\n")
	}
}

func (sp *schemaParserGen) emitExprDecodeBody(b *bytes.Buffer, targetGoType string, base *m.TypeModel, ownerField *m.FieldModel, ind string) {
	p := func(fStr string, a ...any) { fmt.Fprintf(b, fStr, a...) }
	parserSpec := sp.mg.model.EffectiveParser(ownerField, base)
	p("%svar zero %s\n", ind, targetGoType)
	p("%sif e == nil {\n%s\treturn zero, rt.errAt(%sStageConvert, path, sp, sensitive, fmt.Errorf(\"expected value for %s\"))\n%s}\n", ind, ind, sp.rt(), targetGoType, ind)
	p("%sif _, isCall := e.(%sCall); isCall {\n", ind, sp.rt())
	p("%s\tv, err := %sResolveField[%s](rt.ctx, rt.r, e, path, sensitive)\n", ind, sp.rt(), targetGoType)
	p("%s\tif err != nil {\n%s\t\treturn zero, err\n%s\t}\n%s\treturn v, nil\n%s}\n", ind, ind, ind, ind, ind)
	p("%slit, ok := e.(%sLiteral)\n", ind, sp.rt())
	p("%sif !ok {\n%s\treturn zero, rt.errAt(%sStageConvert, path, sp, sensitive, fmt.Errorf(\"expected scalar literal for %s, got %%T\", e))\n%s}\n", ind, ind, sp.rt(), targetGoType, ind)
	p("%sif !sp.IsZero() {\n%s\tlit.Span = sp\n%s}\n", ind, ind, ind)

	if parserSpec != nil {
		p("%sif len(lit.Value) > 65536 {\n%s\treturn zero, rt.errAt(%sStageConvert, path, lit.Span, sensitive, fmt.Errorf(\"custom expression exceeds 65536 bytes\"))\n%s}\n", ind, ind, sp.rt(), ind)
		fn := sp.mg.qualifyFuncRef(parserSpec.ImportPath, parserSpec.FuncName, parserSpec.FuncRef)
		if parserSpec.ReturnsError {
			p("%sparsed, perr := %s(lit.Value)\n", ind, fn)
			p("%sif perr != nil {\n%s\treturn zero, rt.errAt(%sStageConvert, path, lit.Span, sensitive, perr)\n%s}\n%sreturn parsed, nil\n", ind, ind, sp.rt(), ind, ind)
		} else {
			p("%sreturn %s(lit.Value), nil\n", ind, fn)
		}
		return
	}

	rawType := ""
	if base != nil {
		rawType = base.GoType
	}
	sp.emitRawStringParseIndented(b, targetGoType, rawType, "lit.Value", "lit.Span", "path", "sensitive", ind)
}

func (sp *schemaParserGen) emitRawStringParseReturn(b *bytes.Buffer, goType, rawGoType, rawExpr, spanExpr, pathExpr, sensExpr string) {
	sp.emitRawStringParseIndented(b, goType, rawGoType, rawExpr, spanExpr, pathExpr, sensExpr, "\t")
}

func (sp *schemaParserGen) emitRawStringParseIndented(b *bytes.Buffer, goType, rawGoType, rawExpr, spanExpr, pathExpr, sensExpr, ind string) {
	p := func(fStr string, a ...any) { fmt.Fprintf(b, fStr, a...) }
	switch rawGoType {
	case "string":
		p("%sreturn %s(%s), nil\n", ind, goType, rawExpr)
	case "[]byte":
		p("%sreturn []byte(%s), nil\n", ind, rawExpr)
	case "bool":
		p("%sv, err := strconv.ParseBool(%s)\n%sif err != nil {\n%s\treturn %s(false), rt.errAt(%sStageConvert, %s, %s, %s, err)\n%s}\n%sreturn %s(v), nil\n",
			ind, rawExpr, ind, ind, goType, sp.rt(), pathExpr, spanExpr, sensExpr, ind, ind, goType)
	case "time.Duration":
		p("%sv, err := time.ParseDuration(%s)\n%sif err != nil {\n%s\treturn 0, rt.errAt(%sStageConvert, %s, %s, %s, err)\n%s}\n%sreturn %s(v), nil\n",
			ind, rawExpr, ind, ind, sp.rt(), pathExpr, spanExpr, sensExpr, ind, ind, goType)
	case "int", "int8", "int16", "int32", "int64":
		p("%sv, err := strconv.ParseInt(%s, 0, %s)\n%sif err != nil {\n%s\treturn 0, rt.errAt(%sStageConvert, %s, %s, %s, err)\n%s}\n%sreturn %s(v), nil\n",
			ind, rawExpr, intBits(rawGoType), ind, ind, sp.rt(), pathExpr, spanExpr, sensExpr, ind, ind, goType)
	case "uint", "uint8", "uint16", "uint32", "uint64":
		p("%sv, err := strconv.ParseUint(%s, 0, %s)\n%sif err != nil {\n%s\treturn 0, rt.errAt(%sStageConvert, %s, %s, %s, err)\n%s}\n%sreturn %s(v), nil\n",
			ind, rawExpr, intBits(rawGoType), ind, ind, sp.rt(), pathExpr, spanExpr, sensExpr, ind, ind, goType)
	case "float32", "float64":
		bits := "64"
		if rawGoType == "float32" {
			bits = "32"
		}
		p("%sv, err := strconv.ParseFloat(%s, %s)\n%sif err != nil {\n%s\treturn 0, rt.errAt(%sStageConvert, %s, %s, %s, err)\n%s}\n%sreturn %s(v), nil\n",
			ind, rawExpr, bits, ind, ind, sp.rt(), pathExpr, spanExpr, sensExpr, ind, ind, goType)
	default:
		p("%svar out %s\n", ind, goType)
		p("%sif dec, ok := any(&out).(interface{ DecodeConfig(string) error }); ok {\n", ind)
		p("%s\tif err := dec.DecodeConfig(%s); err != nil {\n%s\t\treturn out, rt.errAt(%sStageConvert, %s, %s, %s, err)\n%s\t}\n%s\treturn out, nil\n",
			ind, rawExpr, ind, sp.rt(), pathExpr, spanExpr, sensExpr, ind, ind)
		p("%s}\n", ind)
		p("%sif dec, ok := any(&out).(interface{ UnmarshalText([]byte) error }); ok {\n", ind)
		p("%s\tif err := dec.UnmarshalText([]byte(%s)); err != nil {\n%s\t\treturn out, rt.errAt(%sStageConvert, %s, %s, %s, err)\n%s\t}\n%s\treturn out, nil\n",
			ind, rawExpr, ind, sp.rt(), pathExpr, spanExpr, sensExpr, ind, ind)
		p("%s}\n", ind)
		p("%sreturn out, rt.errAt(%sStageConvert, %s, %s, %s, fmt.Errorf(\"unsupported scalar type %s\"))\n",
			ind, sp.rt(), pathExpr, spanExpr, sensExpr, goType)
	}
}

func (sp *schemaParserGen) emitBuiltinPredCompareFunc(b *bytes.Buffer, fnName, goType string, tm *m.TypeModel, ownerField *m.FieldModel) {
	p := func(fStr string, a ...any) { fmt.Fprintf(b, fStr, a...) }
	base := unwrapPtr(tm)
	isPtr := tm != nil && tm.Kind == m.KindPointer
	p("func %s(rt *schemaComposeCtx, actual %s, want %sExpr, path string, sp %sSpan, sensitive bool) (bool, error) {\n",
		fnName, goType, sp.rt(), sp.rt())
	if base == nil || sp.mg.model.EffectiveParser(ownerField, base) != nil || !isBuiltinComparisonGoType(base.GoType) {
		p("\treturn false, rt.errAt(%sStageCompose, path, sp, sensitive, fmt.Errorf(\"predicate equality on custom type %s is not supported\"))\n}\n\n", sp.rt(), goType)
		return
	}
	litVar := "litVal"
	if isPtr {
		p("\tif actual == nil {\n\t\treturn false, nil\n\t}\n")
		innerGo := sp.mg.fullGoType(tm.ElemType)
		p("\twlit, ok := want.(%sLiteral)\n\tif !ok {\n\t\treturn false, rt.errAt(%sStageCompose, path, sp, sensitive, fmt.Errorf(\"predicate requires literal comparison value\"))\n\t}\n",
			sp.rt(), sp.rt())
		p("\tparsed, err := func() (%s, error) {\n", innerGo)
		sp.emitRawStringParseIndented(b, innerGo, base.GoType, "wlit.Value", "sp", "path", "sensitive", "\t\t")
		p("\t}()\n\tif err != nil {\n\t\treturn false, err\n\t}\n")
		if base.GoType == "[]byte" {
			p("\treturn bytes.Equal(*actual, parsed), nil\n}\n\n")
		} else {
			p("\treturn *actual == parsed, nil\n}\n\n")
		}
		_ = litVar
		return
	}
	p("\twlit, ok := want.(%sLiteral)\n\tif !ok {\n\t\treturn false, rt.errAt(%sStageCompose, path, sp, sensitive, fmt.Errorf(\"predicate requires literal comparison value\"))\n\t}\n",
		sp.rt(), sp.rt())
	p("\tparsed, err := func() (%s, error) {\n", goType)
	sp.emitRawStringParseIndented(b, goType, base.GoType, "wlit.Value", "sp", "path", "sensitive", "\t\t")
	p("\t}()\n\tif err != nil {\n\t\treturn false, err\n\t}\n")
	if base.GoType == "[]byte" {
		p("\treturn bytes.Equal(actual, parsed), nil\n}\n\n")
	} else {
		p("\treturn actual == parsed, nil\n}\n\n")
	}
}

func isBuiltinComparisonGoType(t string) bool {
	switch t {
	case "string", "[]byte", "bool", "time.Duration",
		"int", "int8", "int16", "int32", "int64",
		"uint", "uint8", "uint16", "uint32", "uint64",
		"float32", "float64":
		return true
	default:
		return false
	}
}

func fieldCaseNames(f m.FieldModel) string {
	var parts []string
	parts = append(parts, fmt.Sprintf("%q", f.Key))
	for _, al := range f.Aliases {
		parts = append(parts, fmt.Sprintf("%q", al))
	}
	return strings.Join(parts, ", ")
}

func (sp *schemaParserGen) emitStructApplyPath(b *bytes.Buffer, tm *m.TypeModel, sid string) {
	p := func(fStr string, a ...any) { fmt.Fprintf(b, fStr, a...) }
	p("func applyPath_%s(rt *schemaComposeCtx, st *schemaState_%s, segs []%sPathSegment, ent %sEntry, pathPrefix, layer string, strictConcrete bool) error {\n",
		sid, sid, sp.rt(), sp.rt())
	p("\tif len(segs) == 0 {\n\t\treturn nil\n\t}\n")
	p("\tseg := segs[0]\n")
	p("\tif len(segs) == 1 {\n\t\treturn applyFieldEntry_%s(rt, st, seg, ent, pathPrefix, layer, strictConcrete)\n\t}\n", sid)
	p("\tleaf := segs[len(segs)-1]\n")
	p("\tallowCreate := leaf.Mutation == %sMutationNone || (leaf.Mutation.IsUpsert() && len(leaf.Predicates) == 0) || leaf.Mutation == %sMutationAdd\n", sp.rt(), sp.rt())
	p("\t_ = allowCreate\n")
	p("\tfp := rt.joinPath(pathPrefix, seg.Name)\n")
	p("\tif seg.Mutation != %sMutationNone {\n\t\treturn rt.errAt(%sStageCompose, fp, seg.Span, false, fmt.Errorf(\"ancestor mutation cannot be followed by path traversal\"))\n\t}\n",
		sp.rt(), sp.rt())
	p("\tif len(seg.Predicates) > 0 {\n\t\treturn rt.errAt(%sStageCompose, fp, seg.Span, false, fmt.Errorf(\"intermediate path selectors are not supported\"))\n\t}\n",
		sp.rt())
	p("\tswitch seg.Name {\n")
	for idx, f := range tm.Fields {
		if f.InputOnly || f.RuntimeOnly {
			continue
		}
		base := unwrapPtr(f.Type)
		if base == nil {
			continue
		}
		p("\tcase %s:\n", fieldCaseNames(f))
		p("\t\tfKeyPath := rt.joinPath(pathPrefix, %q)\n", f.Key)
		switch base.Kind {
		case m.KindStruct:
			csid := sp.mg.structIDs[base]
			p("\t\tif seg.TypeQualifier != \"\" {\n\t\t\treturn rt.errAt(%sStageCompose, fKeyPath, seg.Span, false, fmt.Errorf(\"type qualifier %%q invalid on non-interface field %%q\", seg.TypeQualifier, %q))\n\t\t}\n",
				sp.rt(), f.Key)
			p("\t\tif st.f_%d_st == nil {\n\t\t\tif !allowCreate && %t {\n\t\t\t\tif leaf.Mutation.IsStarred() {\n\t\t\t\t\treturn nil\n\t\t\t\t}\n\t\t\t\treturn rt.errAt(%sStageCompose, fKeyPath, seg.Span, false, fmt.Errorf(\"target %%q does not exist\", %q))\n\t\t\t}\n\t\t\tst.f_%d_st = newState_%s()\n\t\t}\n",
				idx, f.Type != nil && f.Type.Kind == m.KindPointer, sp.rt(), f.Key, idx, csid)
			p("\t\tst.f_%d_st.set = true\n\t\tst.f_%d_set = true\n\t\tst.f_%d_deleted = false\n", idx, idx, idx)
			p("\t\treturn applyPath_%s(rt, st.f_%d_st, segs[1:], ent, fKeyPath, layer, strictConcrete)\n", csid, idx)
		case m.KindInterface:
			iid := sp.mg.ifaceIDs[base]
			p("\t\tif st.f_%d_if == nil {\n\t\t\tif !allowCreate {\n\t\t\t\tif leaf.Mutation.IsStarred() {\n\t\t\t\t\treturn nil\n\t\t\t\t}\n\t\t\t\treturn rt.errAt(%sStageCompose, fKeyPath, seg.Span, false, fmt.Errorf(\"target %%q does not exist\", %q))\n\t\t\t}\n\t\t\tst.f_%d_if = newIfaceState_%s()\n\t\t}\n",
				idx, sp.rt(), f.Key, idx, iid)
			p("\t\tif err := applyPathIface_%s(rt, st.f_%d_if, seg.TypeQualifier, segs[1:], ent, fKeyPath, layer, allowCreate, leaf.Mutation.IsStarred()); err != nil {\n\t\t\treturn err\n\t\t}\n", iid, idx)
			p("\t\tst.f_%d_set = st.f_%d_if.set\n\t\tst.f_%d_deleted = false\n\t\treturn nil\n", idx, idx, idx)
		case m.KindMap:
			p("\t\tif seg.TypeQualifier != \"\" {\n\t\t\treturn rt.errAt(%sStageCompose, fKeyPath, seg.Span, false, fmt.Errorf(\"type qualifier %%q invalid on map field %%q\", seg.TypeQualifier, %q))\n\t\t}\n",
				sp.rt(), f.Key)
			p("\t\tif !st.f_%d_set && !allowCreate {\n\t\t\tif leaf.Mutation.IsStarred() {\n\t\t\t\treturn nil\n\t\t\t}\n\t\t\treturn rt.errAt(%sStageCompose, fKeyPath, seg.Span, false, fmt.Errorf(\"target %%q does not exist\", %q))\n\t\t}\n",
				idx, sp.rt(), f.Key)
			p("\t\tst.f_%d_set = true\n\t\tst.f_%d_deleted = false\n", idx, idx)
			p("\t\treturn applyMapPath_%s_%d(rt, st, segs[1:], ent, fKeyPath, layer, strictConcrete)\n", sid, idx)
		default:
			p("\t\treturn rt.errAt(%sStageCompose, fKeyPath, seg.Span, %t, fmt.Errorf(\"cannot traverse path into non-container field %%q\", %q))\n",
				sp.rt(), f.Sensitive, f.Key)
		}
	}
	p("\tdefault:\n")
	p("\t\tif rt.strict || strictConcrete {\n\t\t\treturn rt.errAt(%sStageValidate, fp, seg.Span, false, fmt.Errorf(\"unknown field %%q\", seg.Name))\n\t\t}\n",
		sp.rt())
	p("\t\treturn nil\n")
	p("\t}\n}\n\n")
}

func (sp *schemaParserGen) emitStructApplyFieldEntry(b *bytes.Buffer, tm *m.TypeModel, sid string) {
	p := func(fStr string, a ...any) { fmt.Fprintf(b, fStr, a...) }
	p("func applyFieldEntry_%s(rt *schemaComposeCtx, st *schemaState_%s, seg %sPathSegment, ent %sEntry, pathPrefix, layer string, strictConcrete bool) error {\n",
		sid, sid, sp.rt(), sp.rt())
	p("\t_ = strictConcrete\n")
	p("\tfp := rt.joinPath(pathPrefix, seg.Name)\n")
	p("\tswitch seg.Name {\n")
	for idx, f := range tm.Fields {
		if f.InputOnly || f.RuntimeOnly {
			continue
		}
		base := unwrapPtr(f.Type)
		if base == nil {
			continue
		}
		p("\tcase %s:\n", fieldCaseNames(f))
		p("\t\tfKeyPath := rt.joinPath(pathPrefix, %q)\n", f.Key)
		switch base.Kind {
		case m.KindScalar:
			p("\t\tif seg.TypeQualifier != \"\" {\n\t\t\treturn rt.errAt(%sStageCompose, fKeyPath, seg.Span, %t, fmt.Errorf(\"type qualifier not allowed on scalar %%q\", %q))\n\t\t}\n",
				sp.rt(), f.Sensitive, f.Key)
			p("\t\tif len(seg.Predicates) > 0 {\n\t\t\treturn rt.errAt(%sStageCompose, fKeyPath, seg.Span, %t, fmt.Errorf(\"predicates not supported on scalar %%q\", %q))\n\t\t}\n",
				sp.rt(), f.Sensitive, f.Key)
			p("\t\tisBodylessDel := seg.Mutation == %sMutationNone && ent.Bodyless && ent.Value == nil\n", sp.rt())
			p("\t\tif seg.Mutation == %sMutationDelete || isBodylessDel {\n", sp.rt())
			p("\t\t\tif !st.f_%d_set {\n\t\t\t\treturn rt.errAt(%sStageCompose, fKeyPath, ent.Span, %t, fmt.Errorf(\"cannot delete absent field %%q\", %q))\n\t\t\t}\n",
				idx, sp.rt(), f.Sensitive, f.Key)
			p("\t\t\tvar zv %s\n\t\t\tst.val.%s = zv\n\t\t\tst.f_%d_set = false\n\t\t\tst.f_%d_deleted = true\n\t\t\tst.f_%d_prov = nil\n",
				sp.mg.fullGoType(f.Type), f.GoName, idx, idx, idx)
			p("\t\t\trt.record(fKeyPath, layer, ent.Span, true)\n\t\t\treturn nil\n\t\t}\n")
			p("\t\tswitch seg.Mutation {\n")
			p("\t\tcase %sMutationDeleteAll:\n", sp.rt())
			p("\t\t\tif st.f_%d_set {\n", idx)
			p("\t\t\t\tvar zv %s\n\t\t\t\tst.val.%s = zv\n\t\t\t\tst.f_%d_set = false\n\t\t\t\tst.f_%d_deleted = true\n\t\t\t\tst.f_%d_prov = nil\n",
				sp.mg.fullGoType(f.Type), f.GoName, idx, idx, idx)
			p("\t\t\t\trt.record(fKeyPath, layer, ent.Span, true)\n\t\t\t}\n\t\t\treturn nil\n")
			p("\t\tcase %sMutationReplaceAll, %sMutationMutateAll:\n", sp.rt(), sp.rt())
			p("\t\t\tif !st.f_%d_set {\n\t\t\t\treturn nil\n\t\t\t}\n", idx)
			if f.Policy == m.ProviderBacked {
				p("\t\t\tst.f_%d_prov = ent.Value\n\t\t\tst.f_%d_set = true\n\t\t\tst.f_%d_deleted = false\n", idx, idx, idx)
				p("\t\t\trt.record(fKeyPath, layer, ent.Span, true)\n\t\t\treturn nil\n")
			} else {
				p("\t\t\tval, err := decodeFieldScalar_%s_%d(rt, ent.Value, fKeyPath, ent.Span, %t)\n\t\t\tif err != nil {\n\t\t\t\treturn err\n\t\t\t}\n",
					sid, idx, f.Sensitive)
				p("\t\t\tst.val.%s = val\n\t\t\tst.f_%d_set = true\n\t\t\tst.f_%d_deleted = false\n", f.GoName, idx, idx)
				p("\t\t\trt.record(fKeyPath, layer, ent.Span, true)\n\t\t\treturn nil\n")
			}
			p("\t\tcase %sMutationNone, %sMutationReplace, %sMutationMutate, %sMutationUpsertReplace, %sMutationUpsertMutate:\n",
				sp.rt(), sp.rt(), sp.rt(), sp.rt(), sp.rt())
			if f.Policy == m.ProviderBacked {
				p("\t\t\tst.f_%d_prov = ent.Value\n\t\t\tst.f_%d_set = true\n\t\t\tst.f_%d_deleted = false\n", idx, idx, idx)
				p("\t\t\trt.record(fKeyPath, layer, ent.Span, true)\n\t\t\treturn nil\n")
			} else {
				p("\t\t\tval, err := decodeFieldScalar_%s_%d(rt, ent.Value, fKeyPath, ent.Span, %t)\n\t\t\tif err != nil {\n\t\t\t\treturn err\n\t\t\t}\n",
					sid, idx, f.Sensitive)
				p("\t\t\tst.val.%s = val\n\t\t\tst.f_%d_set = true\n\t\t\tst.f_%d_deleted = false\n", f.GoName, idx, idx)
				p("\t\t\trt.record(fKeyPath, layer, ent.Span, true)\n\t\t\treturn nil\n")
			}
			p("\t\tdefault:\n\t\t\treturn rt.errAt(%sStageCompose, fKeyPath, ent.Span, %t, fmt.Errorf(\"unsupported mutation %%s on scalar field %%q\", seg.Mutation.String(), %q))\n",
				sp.rt(), f.Sensitive, f.Key)
			p("\t\t}\n")
		case m.KindStruct:
			p("\t\tif seg.Mutation == %sMutationDelete || (seg.Mutation == %sMutationNone && ent.Bodyless && ent.Value == nil) {\n", sp.rt(), sp.rt())
			p("\t\t\tif !st.f_%d_set {\n\t\t\t\treturn rt.errAt(%sStageCompose, fKeyPath, ent.Span, false, fmt.Errorf(\"cannot delete absent section %%q\", %q))\n\t\t\t}\n",
				idx, sp.rt(), f.Key)
			p("\t\t\tst.f_%d_st = nil\n\t\t\tst.f_%d_set = false\n\t\t\tst.f_%d_deleted = true\n\t\t\trt.clearPrefix(fKeyPath)\n\t\t\trt.record(fKeyPath, layer, ent.Span, true)\n\t\t\treturn nil\n",
				idx, idx, idx)
			p("\t\t}\n")
			p("\t\tif seg.Mutation == %sMutationDeleteAll {\n\t\t\tif st.f_%d_set {\n\t\t\t\tst.f_%d_st = nil\n\t\t\t\tst.f_%d_set = false\n\t\t\t\tst.f_%d_deleted = true\n\t\t\t\trt.clearPrefix(fKeyPath)\n\t\t\t\trt.record(fKeyPath, layer, ent.Span, true)\n\t\t\t}\n\t\t\treturn nil\n\t\t}\n",
				sp.rt(), idx, idx, idx, idx)
			p("\t\treturn rt.errAt(%sStageCompose, fKeyPath, ent.Span, false, fmt.Errorf(\"struct field %%q requires brace block or field subpath\", %q))\n",
				sp.rt(), f.Key)
		case m.KindInterface:
			p("\t\tif seg.Mutation == %sMutationDelete || (seg.Mutation == %sMutationNone && ent.Bodyless && ent.Value == nil) {\n", sp.rt(), sp.rt())
			p("\t\t\tif st.f_%d_if == nil || !st.f_%d_if.set {\n\t\t\t\treturn rt.errAt(%sStageCompose, fKeyPath, ent.Span, false, fmt.Errorf(\"cannot delete absent interface %%q\", %q))\n\t\t\t}\n",
				idx, idx, sp.rt(), f.Key)
			p("\t\t\tst.f_%d_if = nil\n\t\t\tst.f_%d_set = false\n\t\t\tst.f_%d_deleted = true\n\t\t\trt.clearPrefix(fKeyPath)\n\t\t\trt.record(fKeyPath, layer, ent.Span, true)\n\t\t\treturn nil\n",
				idx, idx, idx)
			p("\t\t}\n")
			p("\t\tif seg.Mutation == %sMutationDeleteAll {\n\t\t\tif st.f_%d_if != nil && st.f_%d_if.set {\n\t\t\t\tst.f_%d_if = nil\n\t\t\t\tst.f_%d_set = false\n\t\t\t\tst.f_%d_deleted = true\n\t\t\t\trt.clearPrefix(fKeyPath)\n\t\t\t\trt.record(fKeyPath, layer, ent.Span, true)\n\t\t\t}\n\t\t\treturn nil\n\t\t}\n",
				sp.rt(), idx, idx, idx, idx, idx)
			p("\t\treturn rt.errAt(%sStageCompose, fKeyPath, ent.Span, false, fmt.Errorf(\"interface field %%q requires brace block or field subpath\", %q))\n",
				sp.rt(), f.Key)
		case m.KindSlice:
			p("\t\treturn applySliceEntry_%s_%d(rt, st, seg, ent, fKeyPath, layer, strictConcrete)\n", sid, idx)
		case m.KindMap:
			p("\t\treturn applyMapRootEntry_%s_%d(rt, st, seg, ent, fKeyPath, layer)\n", sid, idx)
		}
	}
	p("\tdefault:\n")
	p("\t\tif rt.strict || strictConcrete {\n\t\t\treturn rt.errAt(%sStageValidate, fp, ent.Span, false, fmt.Errorf(\"unknown field %%q\", seg.Name))\n\t\t}\n",
		sp.rt())
	p("\t\treturn nil\n")
	p("\t}\n}\n\n")
}

func (sp *schemaParserGen) emitStructApplySectionField(b *bytes.Buffer, tm *m.TypeModel, sid string) {
	p := func(fStr string, a ...any) { fmt.Fprintf(b, fStr, a...) }
	p("func applySectionField_%s(rt *schemaComposeCtx, st *schemaState_%s, sec *%sSection, pathPrefix, layer string, strictConcrete bool) error {\n",
		sid, sid, sp.rt())
	p("\t_ = strictConcrete\n")
	p("\tif sec == nil {\n\t\treturn nil\n\t}\n")
	p("\tfp := rt.joinPath(pathPrefix, sec.Name)\n")
	p("\tswitch sec.Name {\n")
	for idx, f := range tm.Fields {
		if f.InputOnly || f.RuntimeOnly {
			continue
		}
		base := unwrapPtr(f.Type)
		if base == nil {
			continue
		}
		p("\tcase %s:\n", fieldCaseNames(f))
		p("\t\tfKeyPath := rt.joinPath(pathPrefix, %q)\n", f.Key)
		switch base.Kind {
		case m.KindStruct:
			csid := sp.mg.structIDs[base]
			p("\t\tif sec.TypeQualifier != \"\" {\n\t\t\treturn rt.errAt(%sStageCompose, fKeyPath, sec.Span, false, fmt.Errorf(\"type qualifier %%q invalid on non-interface field %%q\", sec.TypeQualifier, %q))\n\t\t}\n",
				sp.rt(), f.Key)
			p("\t\tif len(sec.Predicates) > 0 {\n\t\t\treturn rt.errAt(%sStageCompose, fKeyPath, sec.Span, false, fmt.Errorf(\"predicates not supported on struct %%q\", %q))\n\t\t}\n",
				sp.rt(), f.Key)
			p("\t\tswitch sec.Mutation {\n")
			p("\t\tcase %sMutationDelete:\n", sp.rt())
			p("\t\t\tif !st.f_%d_set {\n\t\t\t\treturn rt.errAt(%sStageCompose, fKeyPath, sec.Span, false, fmt.Errorf(\"cannot delete absent section %%q\", %q))\n\t\t\t}\n",
				idx, sp.rt(), f.Key)
			p("\t\t\tst.f_%d_st = nil\n\t\t\tst.f_%d_set = false\n\t\t\tst.f_%d_deleted = true\n\t\t\trt.clearPrefix(fKeyPath)\n\t\t\trt.record(fKeyPath, layer, sec.Span, true)\n\t\t\treturn nil\n",
				idx, idx, idx)
			p("\t\tcase %sMutationReplace:\n", sp.rt())
			p("\t\t\tst.f_%d_st = newState_%s()\n\t\t\tst.f_%d_st.set = true\n\t\t\tst.f_%d_set = true\n\t\t\tst.f_%d_deleted = false\n",
				idx, csid, idx, idx, idx)
			p("\t\t\trt.clearPrefix(fKeyPath)\n\t\t\trt.record(fKeyPath, layer, sec.Span, true)\n")
			p("\t\tcase %sMutationMutate:\n", sp.rt())
			p("\t\t\tif !st.f_%d_set || st.f_%d_st == nil {\n\t\t\t\treturn rt.errAt(%sStageCompose, fKeyPath, sec.Span, false, fmt.Errorf(\"cannot mutate absent section %%q\", %q))\n\t\t\t}\n",
				idx, idx, sp.rt(), f.Key)
			p("\t\tcase %sMutationNone:\n", sp.rt())
			p("\t\t\tif st.f_%d_st == nil {\n\t\t\t\tst.f_%d_st = newState_%s()\n\t\t\t}\n\t\t\tst.f_%d_st.set = true\n\t\t\tst.f_%d_set = true\n\t\t\tst.f_%d_deleted = false\n",
				idx, idx, csid, idx, idx, idx)
			p("\t\tdefault:\n\t\t\treturn rt.errAt(%sStageCompose, fKeyPath, sec.Span, false, fmt.Errorf(\"unsupported mutation %%s on struct %%q\", sec.Mutation.String(), %q))\n\t\t}\n",
				sp.rt(), f.Key)
			p("\t\tfor _, ch := range sec.Items {\n\t\t\tif err := applyItem_%s(rt, st.f_%d_st, ch, fKeyPath, layer, strictConcrete); err != nil {\n\t\t\t\treturn err\n\t\t\t}\n\t\t}\n\t\treturn nil\n",
				csid, idx)
		case m.KindInterface:
			iid := sp.mg.ifaceIDs[base]
			p("\t\tif st.f_%d_if == nil {\n\t\t\tst.f_%d_if = newIfaceState_%s()\n\t\t}\n", idx, idx, iid)
			p("\t\tif err := applySectionIface_%s(rt, st.f_%d_if, sec, fKeyPath, layer); err != nil {\n\t\t\treturn err\n\t\t}\n", iid, idx)
			p("\t\tst.f_%d_set = st.f_%d_if.set\n\t\tst.f_%d_deleted = !st.f_%d_if.set && sec.Mutation == %sMutationDelete\n\t\treturn nil\n",
				idx, idx, idx, idx, sp.rt())
		case m.KindMap:
			p("\t\tif sec.TypeQualifier != \"\" {\n\t\t\treturn rt.errAt(%sStageCompose, fKeyPath, sec.Span, false, fmt.Errorf(\"type qualifier %%q invalid on map field %%q\", sec.TypeQualifier, %q))\n\t\t}\n",
				sp.rt(), f.Key)
			p("\t\treturn applyMapSection_%s_%d(rt, st, sec, fKeyPath, layer, strictConcrete)\n", sid, idx)
		case m.KindSlice:
			p("\t\tif sec.TypeQualifier != \"\" && sec.Mutation == %sMutationNone {\n\t\t\treturn rt.errAt(%sStageCompose, fKeyPath, sec.Span, false, fmt.Errorf(\"type qualifier invalid on slice container %%q\", %q))\n\t\t}\n",
				sp.rt(), sp.rt(), f.Key)
			p("\t\treturn applySliceSection_%s_%d(rt, st, sec, fKeyPath, layer, strictConcrete)\n", sid, idx)
		default:
			p("\t\treturn rt.errAt(%sStageCompose, fKeyPath, sec.Span, %t, fmt.Errorf(\"scalar field %%q does not accept a brace section\", %q))\n",
				sp.rt(), f.Sensitive, f.Key)
		}
	}
	p("\tdefault:\n")
	p("\t\tif rt.strict || strictConcrete {\n\t\t\treturn rt.errAt(%sStageValidate, fp, sec.Span, false, fmt.Errorf(\"unknown section/field %%q\", sec.Name))\n\t\t}\n",
		sp.rt())
	p("\t\treturn nil\n")
	p("\t}\n}\n\n")
}

func (sp *schemaParserGen) emitMapFieldHelpers(b *bytes.Buffer, sid string, idx int, f m.FieldModel, base *m.TypeModel) {
	p := func(fStr string, a ...any) { fmt.Fprintf(b, fStr, a...) }
	kGo := sp.mapKeyGoType(f)
	vTM := base.ElemType
	vBase := unwrapPtr(vTM)
	vStateGo := sp.mapValStateType(vTM)
	sensLit := fmt.Sprintf("%t", f.Sensitive)

	// Helpers to maintain ordered keys and map slots.
	p("func setMapKey_%s_%d(st *schemaState_%s, k %s, rawK string, val %s) {\n", sid, idx, sid, kGo, vStateGo)
	p("\tif st.f_%d_kstr == nil {\n\t\tst.f_%d_kstr = map[%s]string{}\n\t}\n", idx, idx, kGo)
	p("\tif st.f_%d_vals == nil {\n\t\tst.f_%d_vals = map[%s]%s{}\n\t}\n", idx, idx, kGo, vStateGo)
	p("\tif _, exists := st.f_%d_vals[k]; !exists {\n\t\tst.f_%d_keys = append(st.f_%d_keys, k)\n\t}\n", idx, idx, idx)
	p("\tst.f_%d_kstr[k] = rawK\n\tst.f_%d_vals[k] = val\n}\n\n", idx, idx)

	p("func delMapKey_%s_%d(st *schemaState_%s, k %s) {\n", sid, idx, sid, kGo)
	p("\tdelete(st.f_%d_vals, k)\n\tdelete(st.f_%d_kstr, k)\n", idx, idx)
	p("\tif len(st.f_%d_keys) == 0 {\n\t\treturn\n\t}\n", idx)
	p("\tkept := st.f_%d_keys[:0]\n\tfor _, ex := range st.f_%d_keys {\n\t\tif ex != k {\n\t\t\tkept = append(kept, ex)\n\t\t}\n\t}\n", idx, idx)
	p("\tst.f_%d_keys = kept\n}\n\n", idx)

	// evalMapEntryPredicates & evalMapEntryFieldPred
	p("func evalMapEntryPredicates_%s_%d(rt *schemaComposeCtx, mv %s, preds []%sPredicate, path string, sp %sSpan) (bool, error) {\n",
		sid, idx, vStateGo, sp.rt(), sp.rt())
	p("\tif len(preds) == 0 {\n\t\treturn true, nil\n\t}\n")
	p("\treturn evalSchemaPredList(preds, mv, func(item %s, pred %sPredicate) (bool, error) {\n", vStateGo, sp.rt())
	p("\t\tswitch pr := pred.(type) {\n")
	p("\t\tcase %sAndPredicate:\n", sp.rt())
	p("\t\t\treturn evalMapEntryPredicates_%s_%d(rt, item, pr.Items, path, pr.Span)\n", sid, idx)
	p("\t\tcase *%sAndPredicate:\n", sp.rt())
	p("\t\t\tif pr == nil {\n\t\t\t\treturn true, nil\n\t\t\t}\n")
	p("\t\t\treturn evalMapEntryPredicates_%s_%d(rt, item, pr.Items, path, pr.Span)\n", sid, idx)
	p("\t\tcase %sOrPredicate:\n", sp.rt())
	p("\t\t\tfor _, sub := range pr.Items {\n\t\t\t\tok, err := evalMapEntryPredicates_%s_%d(rt, item, []%sPredicate{sub}, path, pr.Span)\n\t\t\t\tif err != nil {\n\t\t\t\t\treturn false, err\n\t\t\t\t}\n\t\t\t\tif ok {\n\t\t\t\t\treturn true, nil\n\t\t\t\t}\n\t\t\t}\n\t\t\treturn false, nil\n", sid, idx, sp.rt())
	p("\t\tcase *%sOrPredicate:\n", sp.rt())
	p("\t\t\tif pr == nil {\n\t\t\t\treturn false, nil\n\t\t\t}\n")
	p("\t\t\tfor _, sub := range pr.Items {\n\t\t\t\tok, err := evalMapEntryPredicates_%s_%d(rt, item, []%sPredicate{sub}, path, pr.Span)\n\t\t\t\tif err != nil {\n\t\t\t\t\treturn false, err\n\t\t\t\t}\n\t\t\t\tif ok {\n\t\t\t\t\treturn true, nil\n\t\t\t\t}\n\t\t\t}\n\t\t\treturn false, nil\n", sid, idx, sp.rt())
	p("\t\tcase %sNotPredicate:\n", sp.rt())
	p("\t\t\tok, err := evalMapEntryPredicates_%s_%d(rt, item, []%sPredicate{pr.Inner}, path, pr.Span)\n\t\t\tif err != nil {\n\t\t\t\treturn false, err\n\t\t\t}\n\t\t\treturn !ok, nil\n", sid, idx, sp.rt())
	p("\t\tcase *%sNotPredicate:\n", sp.rt())
	p("\t\t\tif pr == nil || pr.Inner == nil {\n\t\t\t\treturn true, nil\n\t\t\t}\n")
	p("\t\t\tok, err := evalMapEntryPredicates_%s_%d(rt, item, []%sPredicate{pr.Inner}, path, pr.Span)\n\t\t\tif err != nil {\n\t\t\t\treturn false, err\n\t\t\t}\n\t\t\treturn !ok, nil\n", sid, idx, sp.rt())
	p("\t\tcase %sSelfValuePredicate:\n", sp.rt())
	if vBase != nil && vBase.Kind == m.KindScalar {
		p("\t\t\treturn compareScalarVal_%s_%d(rt, item, pr.Value, path, pr.Span, %s)\n", sid, idx, sensLit)
	} else {
		p("\t\t\treturn false, rt.errAt(%sStageCompose, path, pr.Span, %s, fmt.Errorf(\"self-value predicate [?=...] is only supported on scalar targets\"))\n", sp.rt(), sensLit)
	}
	p("\t\tcase *%sSelfValuePredicate:\n", sp.rt())
	p("\t\t\tif pr == nil {\n\t\t\t\treturn false, nil\n\t\t\t}\n")
	if vBase != nil && vBase.Kind == m.KindScalar {
		p("\t\t\treturn compareScalarVal_%s_%d(rt, item, pr.Value, path, pr.Span, %s)\n", sid, idx, sensLit)
	} else {
		p("\t\t\treturn false, rt.errAt(%sStageCompose, path, pr.Span, %s, fmt.Errorf(\"self-value predicate [?=...] is only supported on scalar targets\"))\n", sp.rt(), sensLit)
	}
	p("\t\tcase %sFieldPredicate:\n", sp.rt())
	p("\t\t\treturn evalMapEntryFieldPred_%s_%d(rt, item, pr.Steps, pr.Value, path, pr.Span)\n", sid, idx)
	p("\t\tcase *%sFieldPredicate:\n", sp.rt())
	p("\t\t\tif pr == nil {\n\t\t\t\treturn false, nil\n\t\t\t}\n")
	p("\t\t\treturn evalMapEntryFieldPred_%s_%d(rt, item, pr.Steps, pr.Value, path, pr.Span)\n", sid, idx)
	p("\t\tdefault:\n\t\t\treturn false, rt.errAt(%sStageCompose, path, sp, %s, fmt.Errorf(\"unsupported predicate %%T\", pred))\n\t\t}\n", sp.rt(), sensLit)
	p("\t})\n}\n\n")

	p("func evalMapEntryFieldPred_%s_%d(rt *schemaComposeCtx, mv %s, steps []%sPredicateStep, want %sExpr, path string, sp %sSpan) (bool, error) {\n",
		sid, idx, vStateGo, sp.rt(), sp.rt(), sp.rt())
	p("\t_ = rt\n\t_ = want\n\t_ = path\n\t_ = sp\n")
	p("\tif len(steps) == 0 {\n\t\treturn false, nil\n\t}\n")
	if vBase != nil {
		switch vBase.Kind {
		case m.KindStruct:
			vsid := sp.mg.structIDs[vBase]
			p("\tif mv == nil {\n\t\treturn false, nil\n\t}\n")
			p("\treturn evalFieldPred_%s(rt, mv, steps, want, path, sp)\n", vsid)
		case m.KindInterface:
			viid := sp.mg.ifaceIDs[vBase]
			p("\tif mv == nil || !mv.set {\n\t\treturn false, nil\n\t}\n")
			p("\treturn evalFieldPredIface_%s(rt, mv, steps, want, path, sp)\n", viid)
		default:
			p("\treturn false, nil\n")
		}
	} else {
		p("\treturn false, nil\n")
	}
	p("}\n\n")

	// applyMapPath_<SID>_<idx>: segs[0] is the map key segment!
	p("func applyMapPath_%s_%d(rt *schemaComposeCtx, st *schemaState_%s, segs []%sPathSegment, ent %sEntry, pathPrefix, layer string, strictConcrete bool) error {\n",
		sid, idx, sid, sp.rt(), sp.rt())
	p("\t_ = strictConcrete\n")
	p("\tif len(segs) == 0 {\n\t\treturn nil\n\t}\n")
	p("\tseg := segs[0]\n")
	p("\tkPath := rt.joinPath(pathPrefix, seg.Name)\n")
	p("\tkVal, err := decodeMapKey_%s_%d(rt, seg.Name, kPath, seg.Span)\n", sid, idx)
	p("\tif err != nil {\n\t\treturn err\n\t}\n")
	p("\texisting, exists := st.f_%d_vals[kVal]\n", idx)

	// Multi-segment traversal inside map key (`len(segs) > 1`): e.g. `services web port[=] 9090` or `services web db host localhost`.
	p("\tif len(segs) > 1 {\n")
	p("\t\tif seg.Mutation != %sMutationNone {\n\t\t\treturn rt.errAt(%sStageCompose, kPath, seg.Span, %s, fmt.Errorf(\"ancestor mutation cannot be followed by path traversal\"))\n\t\t}\n",
		sp.rt(), sp.rt(), sensLit)
	p("\t\tif len(seg.Predicates) > 0 {\n\t\t\treturn rt.errAt(%sStageCompose, kPath, seg.Span, %s, fmt.Errorf(\"intermediate path selectors are not supported\"))\n\t\t}\n",
		sp.rt(), sensLit)
	p("\t\tleaf := segs[len(segs)-1]\n")
	p("\t\tallowCreate := leaf.Mutation == %sMutationNone || (leaf.Mutation.IsUpsert() && len(leaf.Predicates) == 0) || leaf.Mutation == %sMutationAdd\n", sp.rt(), sp.rt())
	p("\t\tif !exists {\n")
	p("\t\t\tif !allowCreate {\n")
	p("\t\t\t\tif leaf.Mutation.IsStarred() {\n\t\t\t\t\treturn nil\n\t\t\t\t}\n")
	p("\t\t\t\treturn rt.errAt(%sStageCompose, kPath, seg.Span, %s, fmt.Errorf(\"target map key %%q does not exist\", seg.Name))\n", sp.rt(), sensLit)
	p("\t\t\t}\n")
	if vBase != nil && vBase.Kind == m.KindStruct {
		vsid := sp.mg.structIDs[vBase]
		p("\t\t\tif seg.TypeQualifier != \"\" {\n\t\t\t\treturn rt.errAt(%sStageCompose, kPath, seg.Span, %s, fmt.Errorf(\"type qualifier invalid on non-interface map value %%q\", seg.Name))\n\t\t\t}\n", sp.rt(), sensLit)
		p("\t\t\texisting = newState_%s()\n\t\t\texisting.set = true\n\t\t\tsetMapKey_%s_%d(st, kVal, seg.Name, existing)\n", vsid, sid, idx)
	} else if vBase != nil && vBase.Kind == m.KindInterface {
		viid := sp.mg.ifaceIDs[vBase]
		p("\t\t\texisting = newIfaceState_%s()\n\t\t\tsetMapKey_%s_%d(st, kVal, seg.Name, existing)\n", viid, sid, idx)
	} else {
		p("\t\t\treturn rt.errAt(%sStageCompose, kPath, seg.Span, %s, fmt.Errorf(\"cannot traverse path into non-structured map value %%q\", seg.Name))\n", sp.rt(), sensLit)
	}
	p("\t\t}\n")
	if vBase != nil && vBase.Kind == m.KindStruct {
		vsid := sp.mg.structIDs[vBase]
		p("\t\tif seg.TypeQualifier != \"\" {\n\t\t\treturn rt.errAt(%sStageCompose, kPath, seg.Span, %s, fmt.Errorf(\"type qualifier invalid on non-interface map value %%q\", seg.Name))\n\t\t}\n", sp.rt(), sensLit)
		p("\t\tst.f_%d_set = true\n\t\tst.f_%d_deleted = false\n", idx, idx)
		p("\t\treturn applyPath_%s(rt, existing, segs[1:], ent, kPath, layer, strictConcrete)\n", vsid)
	} else if vBase != nil && vBase.Kind == m.KindInterface {
		viid := sp.mg.ifaceIDs[vBase]
		p("\t\tif err := applyPathIface_%s(rt, existing, seg.TypeQualifier, segs[1:], ent, kPath, layer, allowCreate, leaf.Mutation.IsStarred()); err != nil {\n\t\t\treturn err\n\t\t}\n", viid)
		p("\t\tst.f_%d_set = true\n\t\tst.f_%d_deleted = false\n\t\treturn nil\n", idx, idx)
	} else {
		p("\t\treturn rt.errAt(%sStageCompose, kPath, seg.Span, %s, fmt.Errorf(\"cannot traverse path into non-structured map value %%q\", seg.Name))\n", sp.rt(), sensLit)
	}
	p("\t}\n")

	// Single terminal segment (`len(segs) == 1`): e.g. `services web[-]`, `labels env prod`, `services web[?role="frontend"][-]`
	p("\tif len(seg.Predicates) > 0 {\n")
	p("\t\tif seg.Mutation == %sMutationAdd {\n\t\t\treturn rt.errAt(%sStageCompose, kPath, seg.Span, %s, fmt.Errorf(\"insertion operator [+] does not accept predicates\"))\n\t\t}\n",
		sp.rt(), sp.rt(), sensLit)
	p("\t\tif exists {\n")
	p("\t\t\tok, err := evalMapEntryPredicates_%s_%d(rt, existing, seg.Predicates, kPath, seg.Span)\n\t\t\tif err != nil {\n\t\t\t\treturn err\n\t\t\t}\n", sid, idx)
	p("\t\t\tif !ok {\n\t\t\t\treturn rt.errAt(%sStageCompose, kPath, seg.Span, %s, fmt.Errorf(\"keyed guard failed for existing key %%q\", seg.Name))\n\t\t\t}\n", sp.rt(), sensLit)
	p("\t\t} else {\n")
	p("\t\t\tif seg.Mutation.IsStarred() {\n\t\t\t\treturn nil\n\t\t\t}\n")
	p("\t\t\tif seg.Mutation.IsUpsert() {\n\t\t\t\treturn rt.errAt(%sStageCompose, kPath, seg.Span, %s, fmt.Errorf(\"guarded creation for absent key %%q is undefined\", seg.Name))\n\t\t\t}\n", sp.rt(), sensLit)
	p("\t\t\treturn rt.errAt(%sStageCompose, kPath, seg.Span, %s, fmt.Errorf(\"target key %%q does not exist\", seg.Name))\n", sp.rt(), sensLit)
	p("\t\t}\n")
	p("\t}\n")

	p("\tif seg.Mutation.IsDelete() || (seg.Mutation == %sMutationNone && ent.Bodyless && ent.Value == nil) {\n", sp.rt())
	p("\t\tif !exists {\n")
	p("\t\t\tif seg.Mutation.IsStarred() {\n\t\t\t\treturn nil\n\t\t\t}\n")
	p("\t\t\treturn rt.errAt(%sStageCompose, kPath, ent.Span, %s, fmt.Errorf(\"deletion target %%q does not exist\", kPath))\n", sp.rt(), sensLit)
	p("\t\t}\n")
	p("\t\tdelMapKey_%s_%d(st, kVal)\n\t\trt.clearPrefix(kPath)\n\t\trt.record(kPath, layer, ent.Span, true)\n\t\treturn nil\n\t}\n", sid, idx)

	if vBase != nil && vBase.Kind == m.KindScalar {
		p("\tswitch seg.Mutation {\n")
		p("\tcase %sMutationAdd:\n\t\tif exists {\n\t\t\treturn rt.errAt(%sStageCompose, kPath, ent.Span, %s, fmt.Errorf(\"key %%q already exists for [+]\", kPath))\n\t\t}\n", sp.rt(), sp.rt(), sensLit)
		p("\tcase %sMutationReplace, %sMutationMutate:\n\t\tif !exists {\n\t\t\treturn rt.errAt(%sStageCompose, kPath, ent.Span, %s, fmt.Errorf(\"target %%q does not exist for %%s\", kPath, seg.Mutation.String()))\n\t\t}\n", sp.rt(), sp.rt(), sp.rt(), sensLit)
		p("\tcase %sMutationReplaceAll, %sMutationMutateAll:\n\t\tif !exists {\n\t\t\treturn nil\n\t\t}\n", sp.rt(), sp.rt())
		p("\tcase %sMutationNone, %sMutationUpsertReplace, %sMutationUpsertMutate:\n", sp.rt(), sp.rt(), sp.rt())
		p("\tdefault:\n\t\treturn rt.errAt(%sStageCompose, kPath, ent.Span, %s, fmt.Errorf(\"unsupported mutation %%s on map key %%q\", seg.Mutation.String(), kPath))\n\t}\n", sp.rt(), sensLit)
		p("\tval, err := decodeFieldScalar_%s_%d(rt, ent.Value, kPath, ent.Span, %s)\n\tif err != nil {\n\t\treturn err\n\t}\n", sid, idx, sensLit)
		p("\tsetMapKey_%s_%d(st, kVal, seg.Name, val)\n\tst.f_%d_set = true\n\tst.f_%d_deleted = false\n\trt.record(kPath, layer, ent.Span, exists)\n\treturn nil\n}\n\n", sid, idx, idx, idx)
	} else if vBase != nil && vBase.Kind == m.KindSlice && unwrapPtr(vBase.ElemType) != nil && unwrapPtr(vBase.ElemType).Kind == m.KindScalar {
		p("\tif seg.Mutation == %sMutationAdd {\n", sp.rt())
		p("\t\tif _, isList := ent.Value.(%sList); isList {\n\t\t\treturn rt.errAt(%sStageCompose, kPath, ent.Span, %s, fmt.Errorf(\"batch insertion is not supported for [+]\"))\n\t\t}\n", sp.rt(), sp.rt(), sensLit)
		p("\t\tel, err := decodeFieldScalar_%s_%d(rt, ent.Value, kPath, ent.Span, %s)\n\t\tif err != nil {\n\t\t\treturn err\n\t\t}\n", sid, idx, sensLit)
		p("\t\tsetMapKey_%s_%d(st, kVal, seg.Name, append(existing, el))\n\t\tst.f_%d_set = true\n\t\tst.f_%d_deleted = false\n\t\treturn nil\n\t}\n", sid, idx, idx, idx)
		p("\tif seg.Mutation == %sMutationReplace && !exists {\n\t\treturn rt.errAt(%sStageCompose, kPath, ent.Span, %s, fmt.Errorf(\"replacement target %%q does not exist\", kPath))\n\t}\n", sp.rt(), sp.rt(), sensLit)
		p("\tif seg.Mutation == %sMutationReplaceAll && !exists {\n\t\treturn nil\n\t}\n", sp.rt())
		p("\titems, err := decodeSliceScalarExpr_%s_%d(rt, ent.Value, kPath, ent.Span, %s)\n\tif err != nil {\n\t\treturn err\n\t}\n", sid, idx, sensLit)
		p("\tsetMapKey_%s_%d(st, kVal, seg.Name, items)\n\tst.f_%d_set = true\n\tst.f_%d_deleted = false\n\trt.record(kPath, layer, ent.Span, exists)\n\treturn nil\n}\n\n", sid, idx, idx, idx)
	} else {
		p("\treturn rt.errAt(%sStageCompose, kPath, ent.Span, %s, fmt.Errorf(\"map entry %%q requires a brace section block\", kPath))\n}\n\n", sp.rt(), sensLit)
	}

	// applyMapRootEntry_<SID>_<idx>: inline `{ k: v }`, `[-]`, `[-*]`, `[=]` etc. on map container itself.
	p("func applyMapRootEntry_%s_%d(rt *schemaComposeCtx, st *schemaState_%s, seg %sPathSegment, ent %sEntry, pathPrefix, layer string) error {\n",
		sid, idx, sid, sp.rt(), sp.rt())
	p("\tif len(seg.Predicates) > 0 {\n")
	p("\t\tif seg.Mutation == %sMutationAdd {\n\t\t\treturn rt.errAt(%sStageCompose, pathPrefix, seg.Span, %s, fmt.Errorf(\"insertion operator [+] does not accept predicates\"))\n\t\t}\n", sp.rt(), sp.rt(), sensLit)
	p("\t\tvar matches []%s\n", kGo)
	p("\t\tfor _, k := range st.f_%d_keys {\n", idx)
	p("\t\t\tmv := st.f_%d_vals[k]\n\t\t\tkPath := rt.joinPath(pathPrefix, st.f_%d_kstr[k])\n", idx, idx)
	p("\t\t\tok, err := evalMapEntryPredicates_%s_%d(rt, mv, seg.Predicates, kPath, seg.Span)\n\t\t\tif err != nil {\n\t\t\t\treturn err\n\t\t\t}\n\t\t\tif ok {\n\t\t\t\tmatches = append(matches, k)\n\t\t\t}\n\t\t}\n", sid, idx)
	p("\t\tif len(matches) == 0 {\n\t\t\tif seg.Mutation.IsStarred() {\n\t\t\t\treturn nil\n\t\t\t}\n\t\t\treturn rt.errAt(%sStageCompose, pathPrefix, seg.Span, %s, fmt.Errorf(\"query on %%q matched 0 entries\", pathPrefix))\n\t\t}\n", sp.rt(), sensLit)
	p("\t\tif !seg.Mutation.IsStarred() && len(matches) > 1 {\n\t\t\treturn rt.errAt(%sStageCompose, pathPrefix, seg.Span, %s, fmt.Errorf(\"query on %%q matched %%d entries; strict %%s requires 1\", pathPrefix, len(matches), seg.Mutation.String()))\n\t\t}\n", sp.rt(), sensLit)
	p("\t\tif seg.Mutation.IsDelete() || (seg.Mutation == %sMutationNone && ent.Bodyless && ent.Value == nil) {\n", sp.rt())
	p("\t\t\tfor _, k := range matches {\n\t\t\t\tkPath := rt.joinPath(pathPrefix, st.f_%d_kstr[k])\n\t\t\t\tdelMapKey_%s_%d(st, k)\n\t\t\t\trt.clearPrefix(kPath)\n\t\t\t\trt.record(kPath, layer, ent.Span, true)\n\t\t\t}\n\t\t\treturn nil\n\t\t}\n", idx, sid, idx)
	p("\t\treturn rt.errAt(%sStageCompose, pathPrefix, ent.Span, %s, fmt.Errorf(\"map query mutation requires a brace section or delete operator\"))\n\t}\n", sp.rt(), sensLit)

	p("\tif seg.Mutation == %sMutationDelete || (seg.Mutation == %sMutationNone && ent.Bodyless && ent.Value == nil) {\n", sp.rt(), sp.rt())
	p("\t\tif !st.f_%d_set {\n\t\t\treturn rt.errAt(%sStageCompose, pathPrefix, ent.Span, %s, fmt.Errorf(\"cannot delete absent map %%q\", pathPrefix))\n\t\t}\n", idx, sp.rt(), sensLit)
	p("\t\tst.f_%d_keys = nil\n\tst.f_%d_kstr = nil\n\tst.f_%d_vals = nil\n\tst.f_%d_set = false\n\tst.f_%d_deleted = true\n\trt.clearPrefix(pathPrefix)\n\trt.record(pathPrefix, layer, ent.Span, true)\n\treturn nil\n\t}\n", idx, idx, idx, idx, idx)
	p("\tif seg.Mutation == %sMutationDeleteAll {\n\t\tif st.f_%d_set {\n\t\t\tst.f_%d_keys = nil\n\t\t\tst.f_%d_kstr = nil\n\t\t\tst.f_%d_vals = nil\n\t\t\tst.f_%d_set = false\n\t\t\tst.f_%d_deleted = true\n\t\t\trt.clearPrefix(pathPrefix)\n\t\t\trt.record(pathPrefix, layer, ent.Span, true)\n\t\t}\n\t\treturn nil\n\t}\n", sp.rt(), idx, idx, idx, idx, idx, idx)

	p("\tmp, isMap := ent.Value.(%sMap)\n", sp.rt())
	p("\tif !isMap {\n\t\treturn rt.errAt(%sStageCompose, pathPrefix, ent.Span, %s, fmt.Errorf(\"map field %%q requires a map expression or section block\", pathPrefix))\n\t}\n", sp.rt(), sensLit)
	p("\tif len(mp.Entries) == 0 && seg.Mutation == %sMutationNone {\n\t\treturn rt.errAt(%sStageCompose, pathPrefix, ent.Span, %s, fmt.Errorf(\"bare empty map declaration %%q is invalid; use [=] {} to clear\", pathPrefix))\n\t}\n", sp.rt(), sp.rt(), sensLit)
	p("\tif seg.Mutation == %sMutationReplace || seg.Mutation == %sMutationReplaceAll || seg.Mutation == %sMutationUpsertReplace {\n", sp.rt(), sp.rt(), sp.rt())
	p("\t\tif seg.Mutation == %sMutationReplace && !st.f_%d_set {\n\t\t\treturn rt.errAt(%sStageCompose, pathPrefix, ent.Span, %s, fmt.Errorf(\"replacement target %%q does not exist\", pathPrefix))\n\t\t}\n", sp.rt(), idx, sp.rt(), sensLit)
	p("\t\tif seg.Mutation == %sMutationReplaceAll && !st.f_%d_set {\n\t\t\treturn nil\n\t\t}\n", sp.rt(), idx)
	p("\t\toverwrote := st.f_%d_set\n\t\tst.f_%d_keys = nil\n\t\tst.f_%d_kstr = nil\n\t\tst.f_%d_vals = nil\n\t\trt.clearPrefix(pathPrefix)\n\t\trt.record(pathPrefix, layer, ent.Span, overwrote)\n", idx, idx, idx, idx)
	p("\t} else if !st.f_%d_set {\n", idx)
	p("\t\tif seg.Mutation == %sMutationMutate {\n\t\t\treturn rt.errAt(%sStageCompose, pathPrefix, ent.Span, %s, fmt.Errorf(\"modification target %%q does not exist\", pathPrefix))\n\t\t}\n", sp.rt(), sp.rt(), sensLit)
	p("\t\tif seg.Mutation == %sMutationMutateAll {\n\t\t\treturn nil\n\t\t}\n", sp.rt())
	p("\t}\n")
	p("\tst.f_%d_set = true\n\tst.f_%d_deleted = false\n", idx, idx)
	if vBase != nil && vBase.Kind == m.KindScalar {
		p("\tfor _, me := range mp.Entries {\n")
		p("\t\tkPath := rt.joinPath(pathPrefix, me.Key)\n")
		p("\t\tkVal, err := decodeMapKey_%s_%d(rt, me.Key, kPath, me.KeySpan)\n\t\tif err != nil {\n\t\t\treturn err\n\t\t}\n", sid, idx)
		p("\t\tval, err := decodeFieldScalar_%s_%d(rt, me.Value, kPath, me.Span, %s)\n\t\tif err != nil {\n\t\t\treturn err\n\t\t}\n", sid, idx, sensLit)
		p("\t\t_, had := st.f_%d_vals[kVal]\n\t\tsetMapKey_%s_%d(st, kVal, me.Key, val)\n\t\trt.record(kPath, layer, me.Span, had)\n\t}\n", idx, sid, idx)
		p("\treturn nil\n}\n\n")
	} else {
		p("\tif len(mp.Entries) > 0 {\n\t\treturn rt.errAt(%sStageCompose, pathPrefix, ent.Span, %s, fmt.Errorf(\"inline map entries only supported for scalar map values\"))\n\t}\n\treturn nil\n}\n\n", sp.rt(), sensLit)
	}

	// applyMapSection_<SID>_<idx>: section block for map field (`services { ... }`, `services[?role="backend"][~*] { ... }`, `services[=] {}`).
	p("func applyMapSection_%s_%d(rt *schemaComposeCtx, st *schemaState_%s, sec *%sSection, pathPrefix, layer string, strictConcrete bool) error {\n",
		sid, idx, sid, sp.rt())
	p("\t_ = strictConcrete\n")
	p("\tif len(sec.Predicates) > 0 {\n")
	p("\t\tif sec.Mutation == %sMutationAdd {\n\t\t\treturn rt.errAt(%sStageCompose, pathPrefix, sec.Span, %s, fmt.Errorf(\"insertion operator [+] does not accept query predicates\"))\n\t\t}\n", sp.rt(), sp.rt(), sensLit)
	p("\t\tvar matches []%s\n", kGo)
	p("\t\tif st.f_%d_set {\n\t\t\tfor _, k := range st.f_%d_keys {\n", idx, idx)
	p("\t\t\t\tmv := st.f_%d_vals[k]\n\t\t\t\tkPath := rt.joinPath(pathPrefix, st.f_%d_kstr[k])\n", idx, idx)
	p("\t\t\t\tok, err := evalMapEntryPredicates_%s_%d(rt, mv, sec.Predicates, kPath, sec.Span)\n\t\t\t\tif err != nil {\n\t\t\t\t\treturn err\n\t\t\t\t}\n\t\t\t\tif ok {\n\t\t\t\t\tmatches = append(matches, k)\n\t\t\t\t}\n\t\t\t}\n\t\t}\n", sid, idx)
	p("\t\tif len(matches) == 0 {\n\t\t\tif sec.Mutation.IsStarred() {\n\t\t\t\treturn nil\n\t\t\t}\n\t\t\treturn rt.errAt(%sStageCompose, pathPrefix, sec.Span, %s, fmt.Errorf(\"query on %%q matched 0 entries for strict %%s\", pathPrefix, sec.Mutation.String()))\n\t\t}\n", sp.rt(), sensLit)
	p("\t\tif !sec.Mutation.IsStarred() && len(matches) > 1 {\n\t\t\treturn rt.errAt(%sStageCompose, pathPrefix, sec.Span, %s, fmt.Errorf(\"query on %%q matched %%d entries; strict %%s requires 1\", pathPrefix, len(matches), sec.Mutation.String()))\n\t\t}\n", sp.rt(), sensLit)
	p("\t\tif sec.Mutation.IsDelete() {\n\t\t\tfor _, k := range matches {\n\t\t\t\tkPath := rt.joinPath(pathPrefix, st.f_%d_kstr[k])\n\t\t\t\tdelMapKey_%s_%d(st, k)\n\t\t\t\trt.clearPrefix(kPath)\n\t\t\t\trt.record(kPath, layer, sec.Span, true)\n\t\t\t}\n\t\t\treturn nil\n\t\t}\n", idx, sid, idx)
	if vBase != nil && vBase.Kind == m.KindStruct {
		vsid := sp.mg.structIDs[vBase]
		p("\t\tisReplace := sec.Mutation == %sMutationReplace || sec.Mutation == %sMutationReplaceAll || sec.Mutation == %sMutationUpsertReplace\n", sp.rt(), sp.rt(), sp.rt())
		p("\t\tfor _, k := range matches {\n")
		p("\t\t\trawK := st.f_%d_kstr[k]\n\t\t\tkPath := rt.joinPath(pathPrefix, rawK)\n", idx)
		p("\t\t\tcur := st.f_%d_vals[k]\n", idx)
		p("\t\t\tif isReplace || cur == nil {\n")
		p("\t\t\t\trt.clearPrefix(kPath)\n\t\t\t\tcur = newState_%s()\n\t\t\t\tcur.set = true\n\t\t\t\tsetMapKey_%s_%d(st, k, rawK, cur)\n\t\t\t\trt.record(kPath, layer, sec.Span, true)\n", vsid, sid, idx)
		p("\t\t\t}\n")
		p("\t\t\tfor _, ch := range sec.Items {\n\t\t\t\tif err := applyItem_%s(rt, cur, ch, kPath, layer, strictConcrete); err != nil {\n\t\t\t\t\treturn err\n\t\t\t\t}\n\t\t\t}\n", vsid)
		p("\t\t}\n\t\treturn nil\n")
	} else if vBase != nil && vBase.Kind == m.KindInterface {
		viid := sp.mg.ifaceIDs[vBase]
		p("\t\tfor _, k := range matches {\n")
		p("\t\t\tkPath := rt.joinPath(pathPrefix, st.f_%d_kstr[k])\n", idx)
		p("\t\t\tcur := st.f_%d_vals[k]\n", idx)
		p("\t\t\tif cur == nil {\n\t\t\t\tcur = newIfaceState_%s()\n\t\t\t\tsetMapKey_%s_%d(st, k, st.f_%d_kstr[k], cur)\n\t\t\t}\n", viid, sid, idx, idx)
		p("\t\t\tif err := applySectionIface_%s(rt, cur, sec, kPath, layer); err != nil {\n\t\t\t\treturn err\n\t\t\t}\n", viid)
		p("\t\t}\n\t\treturn nil\n")
	} else {
		p("\t\treturn rt.errAt(%sStageCompose, pathPrefix, sec.Span, %s, fmt.Errorf(\"queried block mutation requires structured map values\"))\n", sp.rt(), sensLit)
	}
	p("\t}\n")

	// Unpredicated map container block (`services { ... }`, `services[=] {}`, `services[-]`, `services[~] { ... }`).
	p("\tswitch sec.Mutation {\n")
	p("\tcase %sMutationDelete:\n", sp.rt())
	p("\t\tif !st.f_%d_set {\n\t\t\treturn rt.errAt(%sStageCompose, pathPrefix, sec.Span, %s, fmt.Errorf(\"deletion target %%q does not exist\", pathPrefix))\n\t\t}\n", idx, sp.rt(), sensLit)
	p("\t\tst.f_%d_keys = nil\n\t\tst.f_%d_kstr = nil\n\t\tst.f_%d_vals = nil\n\t\tst.f_%d_set = false\n\t\tst.f_%d_deleted = true\n\t\trt.clearPrefix(pathPrefix)\n\t\trt.record(pathPrefix, layer, sec.Span, true)\n\t\treturn nil\n", idx, idx, idx, idx, idx)
	p("\tcase %sMutationDeleteAll:\n", sp.rt())
	p("\t\tif st.f_%d_set {\n\t\t\tst.f_%d_keys = nil\n\t\t\tst.f_%d_kstr = nil\n\t\t\tst.f_%d_vals = nil\n\t\t\tst.f_%d_set = false\n\t\t\tst.f_%d_deleted = true\n\t\t\trt.clearPrefix(pathPrefix)\n\t\t\trt.record(pathPrefix, layer, sec.Span, true)\n\t\t}\n\t\treturn nil\n", idx, idx, idx, idx, idx, idx)
	p("\tcase %sMutationReplace, %sMutationReplaceAll, %sMutationUpsertReplace:\n", sp.rt(), sp.rt(), sp.rt())
	p("\t\tif sec.Mutation == %sMutationReplace && !st.f_%d_set {\n\t\t\treturn rt.errAt(%sStageCompose, pathPrefix, sec.Span, %s, fmt.Errorf(\"replacement target %%q does not exist\", pathPrefix))\n\t\t}\n", sp.rt(), idx, sp.rt(), sensLit)
	p("\t\tif sec.Mutation == %sMutationReplaceAll && !st.f_%d_set {\n\t\t\treturn nil\n\t\t}\n", sp.rt(), idx)
	p("\t\toverwrote := st.f_%d_set\n\t\tst.f_%d_keys = nil\n\t\tst.f_%d_kstr = nil\n\t\tst.f_%d_vals = nil\n\t\tst.f_%d_set = true\n\t\tst.f_%d_deleted = false\n\t\trt.clearPrefix(pathPrefix)\n\t\trt.record(pathPrefix, layer, sec.Span, overwrote)\n", idx, idx, idx, idx, idx, idx)
	p("\tcase %sMutationMutate:\n", sp.rt())
	p("\t\tif !st.f_%d_set {\n\t\t\treturn rt.errAt(%sStageCompose, pathPrefix, sec.Span, %s, fmt.Errorf(\"modification target %%q does not exist\", pathPrefix))\n\t\t}\n", idx, sp.rt(), sensLit)
	p("\tcase %sMutationMutateAll:\n", sp.rt())
	p("\t\tif !st.f_%d_set {\n\t\t\treturn nil\n\t\t}\n", idx)
	p("\tcase %sMutationNone, %sMutationUpsertMutate:\n", sp.rt(), sp.rt())
	p("\t\tif sec.Mutation == %sMutationNone && (sec.EmptyBrace || len(sec.Items) == 0) {\n", sp.rt())
	p("\t\t\treturn rt.errAt(%sStageCompose, pathPrefix, sec.Span, %s, fmt.Errorf(\"bare empty map declaration %%q is invalid; use [=] {} to replace or clear a map\", pathPrefix))\n\t\t}\n", sp.rt(), sensLit)
	p("\t\tst.f_%d_set = true\n\t\tst.f_%d_deleted = false\n", idx, idx)
	p("\tdefault:\n\t\treturn rt.errAt(%sStageCompose, pathPrefix, sec.Span, %s, fmt.Errorf(\"unsupported map mutation %%s on %%q\", sec.Mutation.String(), pathPrefix))\n\t}\n", sp.rt(), sensLit)

	p("\tfor _, ch := range sec.Items {\n")
	p("\t\tswitch cv := ch.(type) {\n")
	p("\t\tcase %sEntry:\n", sp.rt())
	p("\t\t\tif cv.Anonymous {\n\t\t\t\treturn rt.errAt(%sStageCompose, pathPrefix, cv.Span, %s, fmt.Errorf(\"unexpected anonymous entry in map %%q\", pathPrefix))\n\t\t\t}\n", sp.rt(), sensLit)
	p("\t\t\tsegs := cv.Path\n\t\t\tif len(segs) == 0 {\n\t\t\t\tsegs = []%sPathSegment{{Name: cv.Key, TypeQualifier: cv.TypeQualifier, Predicates: cv.Predicates, Mutation: cv.Mutation, Span: cv.Span}}\n\t\t\t}\n", sp.rt())
	p("\t\t\tif err := applyMapPath_%s_%d(rt, st, segs, cv, pathPrefix, layer, strictConcrete); err != nil {\n\t\t\t\treturn err\n\t\t\t}\n", sid, idx)
	p("\t\tcase *%sSection:\n", sp.rt())
	p("\t\t\tif cv.Name == \"\" {\n\t\t\t\treturn rt.errAt(%sStageCompose, pathPrefix, cv.Span, %s, fmt.Errorf(\"unexpected anonymous block inside map %%q\", pathPrefix))\n\t\t\t}\n", sp.rt(), sensLit)
	p("\t\t\tkPath := rt.joinPath(pathPrefix, cv.Name)\n")
	p("\t\t\tkVal, err := decodeMapKey_%s_%d(rt, cv.Name, kPath, cv.Span)\n\t\t\tif err != nil {\n\t\t\t\treturn err\n\t\t\t}\n", sid, idx)
	p("\t\t\tex, hasKey := st.f_%d_vals[kVal]\n", idx)
	p("\t\t\tif len(cv.Predicates) > 0 {\n")
	p("\t\t\t\tif cv.Mutation == %sMutationAdd {\n\t\t\t\t\treturn rt.errAt(%sStageCompose, kPath, cv.Span, %s, fmt.Errorf(\"insertion operator [+] does not accept predicates\"))\n\t\t\t\t}\n", sp.rt(), sp.rt(), sensLit)
	p("\t\t\t\tif hasKey {\n")
	p("\t\t\t\t\tok, err := evalMapEntryPredicates_%s_%d(rt, ex, cv.Predicates, kPath, cv.Span)\n\t\t\t\t\tif err != nil {\n\t\t\t\t\t\treturn err\n\t\t\t\t\t}\n", sid, idx)
	p("\t\t\t\t\tif !ok {\n\t\t\t\t\t\treturn rt.errAt(%sStageCompose, kPath, cv.Span, %s, fmt.Errorf(\"keyed guard failed for existing key %%q\", cv.Name))\n\t\t\t\t\t}\n", sp.rt(), sensLit)
	p("\t\t\t\t} else {\n")
	p("\t\t\t\t\tif cv.Mutation.IsStarred() {\n\t\t\t\t\t\tcontinue\n\t\t\t\t\t}\n")
	p("\t\t\t\t\tif cv.Mutation.IsUpsert() {\n\t\t\t\t\t\treturn rt.errAt(%sStageCompose, kPath, cv.Span, %s, fmt.Errorf(\"guarded creation for absent key %%q is undefined (predicates are not initializers)\", cv.Name))\n\t\t\t\t\t}\n", sp.rt(), sensLit)
	p("\t\t\t\t\treturn rt.errAt(%sStageCompose, kPath, cv.Span, %s, fmt.Errorf(\"target key %%q does not exist for %%s\", cv.Name, cv.Mutation.String()))\n\t\t\t\t}\n", sp.rt(), sensLit)
	p("\t\t\t}\n")
	p("\t\t\tif cv.Mutation == %sMutationDelete {\n\t\t\t\tif !hasKey {\n\t\t\t\t\treturn rt.errAt(%sStageCompose, kPath, cv.Span, %s, fmt.Errorf(\"deletion target %%q does not exist\", kPath))\n\t\t\t\t}\n\t\t\t\tdelMapKey_%s_%d(st, kVal)\n\t\t\t\trt.clearPrefix(kPath)\n\t\t\t\trt.record(kPath, layer, cv.Span, true)\n\t\t\t\tcontinue\n\t\t\t}\n", sp.rt(), sp.rt(), sensLit, sid, idx)
	p("\t\t\tif cv.Mutation == %sMutationDeleteAll {\n\t\t\t\tif hasKey {\n\t\t\t\t\tdelMapKey_%s_%d(st, kVal)\n\t\t\t\t\trt.clearPrefix(kPath)\n\t\t\t\t\trt.record(kPath, layer, cv.Span, true)\n\t\t\t\t}\n\t\t\t\tcontinue\n\t\t\t}\n", sp.rt(), sid, idx)
	if vBase != nil && vBase.Kind == m.KindStruct {
		vsid := sp.mg.structIDs[vBase]
		p("\t\t\tif cv.TypeQualifier != \"\" {\n\t\t\t\treturn rt.errAt(%sStageCompose, kPath, cv.Span, %s, fmt.Errorf(\"type qualifier invalid on non-interface map value %%q\", cv.Name))\n\t\t\t}\n", sp.rt(), sensLit)
		p("\t\t\tswitch cv.Mutation {\n")
		p("\t\t\tcase %sMutationAdd:\n\t\t\t\tif hasKey {\n\t\t\t\t\treturn rt.errAt(%sStageCompose, kPath, cv.Span, %s, fmt.Errorf(\"map key %%q already exists for [+] insertion\", kPath))\n\t\t\t\t}\n\t\t\t\tex = newState_%s()\n\t\t\t\tex.set = true\n\t\t\t\tsetMapKey_%s_%d(st, kVal, cv.Name, ex)\n\t\t\t\trt.record(kPath, layer, cv.Span, false)\n", sp.rt(), sp.rt(), sensLit, vsid, sid, idx)
		p("\t\t\tcase %sMutationReplace, %sMutationReplaceAll, %sMutationUpsertReplace:\n", sp.rt(), sp.rt(), sp.rt())
		p("\t\t\t\tif cv.Mutation == %sMutationReplace && !hasKey {\n\t\t\t\t\treturn rt.errAt(%sStageCompose, kPath, cv.Span, %s, fmt.Errorf(\"replacement target %%q does not exist\", kPath))\n\t\t\t\t}\n", sp.rt(), sp.rt(), sensLit)
		p("\t\t\t\tif cv.Mutation == %sMutationReplaceAll && !hasKey {\n\t\t\t\t\tcontinue\n\t\t\t\t}\n", sp.rt())
		p("\t\t\t\trt.clearPrefix(kPath)\n\t\t\t\tex = newState_%s()\n\t\t\t\tex.set = true\n\t\t\t\tsetMapKey_%s_%d(st, kVal, cv.Name, ex)\n\t\t\t\trt.record(kPath, layer, cv.Span, hasKey)\n", vsid, sid, idx)
		p("\t\t\tcase %sMutationMutate:\n\t\t\t\tif !hasKey {\n\t\t\t\t\treturn rt.errAt(%sStageCompose, kPath, cv.Span, %s, fmt.Errorf(\"modification target %%q does not exist\", kPath))\n\t\t\t\t}\n", sp.rt(), sp.rt(), sensLit)
		p("\t\t\tcase %sMutationMutateAll:\n\t\t\t\tif !hasKey {\n\t\t\t\t\tcontinue\n\t\t\t\t}\n", sp.rt())
		p("\t\t\tcase %sMutationNone, %sMutationUpsertMutate:\n", sp.rt(), sp.rt())
		p("\t\t\t\tif !hasKey {\n\t\t\t\t\tex = newState_%s()\n\t\t\t\t\tex.set = true\n\t\t\t\t\tsetMapKey_%s_%d(st, kVal, cv.Name, ex)\n\t\t\t\t\trt.record(kPath, layer, cv.Span, false)\n\t\t\t\t}\n", vsid, sid, idx)
		p("\t\t\tdefault:\n\t\t\t\treturn rt.errAt(%sStageCompose, kPath, cv.Span, %s, fmt.Errorf(\"unsupported mutation %%s on map entry %%q\", cv.Mutation.String(), kPath))\n\t\t\t}\n", sp.rt(), sensLit)
		p("\t\t\tfor _, sub := range cv.Items {\n\t\t\t\tif err := applyItem_%s(rt, ex, sub, kPath, layer, strictConcrete); err != nil {\n\t\t\t\t\treturn err\n\t\t\t\t}\n\t\t\t}\n", vsid)
	} else if vBase != nil && vBase.Kind == m.KindInterface {
		viid := sp.mg.ifaceIDs[vBase]
		p("\t\t\tif cv.Mutation == %sMutationAdd && hasKey {\n\t\t\t\treturn rt.errAt(%sStageCompose, kPath, cv.Span, %s, fmt.Errorf(\"map key %%q already exists for [+] insertion\", kPath))\n\t\t\t}\n", sp.rt(), sp.rt(), sensLit)
		p("\t\t\tif !hasKey {\n\t\t\t\tif cv.Mutation == %sMutationReplace || cv.Mutation == %sMutationMutate {\n\t\t\t\t\treturn rt.errAt(%sStageCompose, kPath, cv.Span, %s, fmt.Errorf(\"target %%q does not exist for %%s\", kPath, cv.Mutation.String()))\n\t\t\t\t}\n", sp.rt(), sp.rt(), sp.rt(), sensLit)
		p("\t\t\t\tif cv.Mutation.IsStarred() {\n\t\t\t\t\tcontinue\n\t\t\t\t}\n")
		p("\t\t\t\tex = newIfaceState_%s()\n\t\t\t}\n", viid)
		p("\t\t\tif err := applySectionIface_%s(rt, ex, cv, kPath, layer); err != nil {\n\t\t\t\treturn err\n\t\t\t}\n", viid)
		p("\t\t\tif ex.set {\n\t\t\t\tsetMapKey_%s_%d(st, kVal, cv.Name, ex)\n\t\t\t}\n", sid, idx)
	} else if vBase != nil && vBase.Kind == m.KindSlice {
		p("\t\t\tif cv.Mutation == %sMutationAdd {\n\t\t\t\tif hasKey {\n\t\t\t\t\treturn rt.errAt(%sStageCompose, kPath, cv.Span, %s, fmt.Errorf(\"map key %%q already exists for [+] insertion\", kPath))\n\t\t\t\t}\n\t\t\t} else if !hasKey && (cv.Mutation == %sMutationReplace || cv.Mutation == %sMutationMutate) {\n\t\t\t\treturn rt.errAt(%sStageCompose, kPath, cv.Span, %s, fmt.Errorf(\"target %%q does not exist\", kPath))\n\t\t\t} else if !hasKey && cv.Mutation.IsStarred() {\n\t\t\t\tcontinue\n\t\t\t}\n",
			sp.rt(), sp.rt(), sensLit, sp.rt(), sp.rt(), sp.rt(), sensLit)
		elBase := unwrapPtr(vBase.ElemType)
		p("\t\t\tvar items %s\n", vStateGo)
		p("\t\t\tfor _, sub := range cv.Items {\n")
		p("\t\t\t\tswitch sv := sub.(type) {\n")
		p("\t\t\t\tcase %sEntry:\n", sp.rt())
		if elBase != nil && elBase.Kind == m.KindScalar {
			p("\t\t\t\t\tif !sv.Anonymous {\n\t\t\t\t\t\treturn rt.errAt(%sStageCompose, kPath, sv.Span, %s, fmt.Errorf(\"unexpected keyed entry in slice %%q\", kPath))\n\t\t\t\t\t}\n", sp.rt(), sensLit)
			p("\t\t\t\t\tvDec, err := decodeFieldScalar_%s_%d(rt, sv.Value, kPath, sv.Span, %s)\n\t\t\t\t\tif err != nil {\n\t\t\t\t\t\treturn err\n\t\t\t\t\t}\n\t\t\t\t\titems = append(items, vDec)\n", sid, idx, sensLit)
		} else {
			p("\t\t\t\t\treturn rt.errAt(%sStageCompose, kPath, sv.Span, %s, fmt.Errorf(\"expected structured element in slice %%q\", kPath))\n", sp.rt(), sensLit)
		}
		p("\t\t\t\tcase *%sSection:\n", sp.rt())
		if elBase != nil && elBase.Kind == m.KindStruct {
			esid := sp.mg.structIDs[elBase]
			p("\t\t\t\t\tif sv.Name != \"\" {\n\t\t\t\t\t\treturn rt.errAt(%sStageCompose, kPath, sv.Span, %s, fmt.Errorf(\"unexpected named block inside slice %%q\", kPath))\n\t\t\t\t\t}\n", sp.rt(), sensLit)
			p("\t\t\t\t\tePath := fmt.Sprintf(\"%%s[%%d]\", kPath, len(items))\n")
			p("\t\t\t\t\tel := newState_%s()\n\t\t\t\t\tel.set = true\n\t\t\t\t\tfor _, ss := range sv.Items {\n\t\t\t\t\t\tif err := applyItem_%s(rt, el, ss, ePath, layer, strictConcrete); err != nil {\n\t\t\t\t\t\t\treturn err\n\t\t\t\t\t\t}\n\t\t\t\t\t}\n\t\t\t\t\titems = append(items, el)\n", esid, esid)
		} else if elBase != nil && elBase.Kind == m.KindInterface {
			eiid := sp.mg.ifaceIDs[elBase]
			p("\t\t\t\t\tif sv.Name != \"\" {\n\t\t\t\t\t\treturn rt.errAt(%sStageCompose, kPath, sv.Span, %s, fmt.Errorf(\"unexpected named block inside slice %%q\", kPath))\n\t\t\t\t\t}\n", sp.rt(), sensLit)
			p("\t\t\t\t\tePath := fmt.Sprintf(\"%%s[%%d]\", kPath, len(items))\n")
			p("\t\t\t\t\tel := newIfaceState_%s()\n\t\t\t\t\tif err := applySectionIface_%s(rt, el, sv, ePath, layer); err != nil {\n\t\t\t\t\t\treturn err\n\t\t\t\t\t}\n\t\t\t\t\titems = append(items, el)\n", eiid, eiid)
		} else {
			p("\t\t\t\t\treturn rt.errAt(%sStageCompose, kPath, sv.Span, %s, fmt.Errorf(\"cannot populate scalar slice with block\"))\n", sp.rt(), sensLit)
		}
		p("\t\t\t\t}\n\t\t\t}\n")
		p("\t\t\tsetMapKey_%s_%d(st, kVal, cv.Name, items)\n\t\t\trt.record(kPath, layer, cv.Span, hasKey)\n", sid, idx)
	} else {
		p("\t\t\treturn rt.errAt(%sStageCompose, kPath, cv.Span, %s, fmt.Errorf(\"scalar map entry %%q does not accept a brace section\", kPath))\n", sp.rt(), sensLit)
	}
	p("\t\t}\n\t}\n\treturn nil\n}\n\n")
}

func (sp *schemaParserGen) emitSliceFieldHelpers(b *bytes.Buffer, sid string, idx int, f m.FieldModel, base *m.TypeModel) {
	p := func(fStr string, a ...any) { fmt.Fprintf(b, fStr, a...) }
	elemTM := base.ElemType
	elBase := unwrapPtr(elemTM)
	elStateGo := sp.sliceStateElemType(elemTM)
	sensLit := fmt.Sprintf("%t", f.Sensitive)

	// evalSliceItemPredicates & evalSliceItemFieldPred
	p("func evalSliceItemPredicates_%s_%d(rt *schemaComposeCtx, item %s, preds []%sPredicate, path string, sp %sSpan) (bool, error) {\n",
		sid, idx, elStateGo, sp.rt(), sp.rt())
	p("\tif len(preds) == 0 {\n\t\treturn true, nil\n\t}\n")
	p("\treturn evalSchemaPredList(preds, item, func(it %s, pred %sPredicate) (bool, error) {\n", elStateGo, sp.rt())
	p("\t\tswitch pr := pred.(type) {\n")
	p("\t\tcase %sAndPredicate:\n\t\t\treturn evalSliceItemPredicates_%s_%d(rt, it, pr.Items, path, pr.Span)\n", sp.rt(), sid, idx)
	p("\t\tcase *%sAndPredicate:\n\t\t\tif pr == nil {\n\t\t\t\treturn true, nil\n\t\t\t}\n\t\t\treturn evalSliceItemPredicates_%s_%d(rt, it, pr.Items, path, pr.Span)\n", sp.rt(), sid, idx)
	p("\t\tcase %sOrPredicate:\n\t\t\tfor _, sub := range pr.Items {\n\t\t\t\tok, err := evalSliceItemPredicates_%s_%d(rt, it, []%sPredicate{sub}, path, pr.Span)\n\t\t\t\tif err != nil {\n\t\t\t\t\treturn false, err\n\t\t\t\t}\n\t\t\t\tif ok {\n\t\t\t\t\treturn true, nil\n\t\t\t\t}\n\t\t\t}\n\t\t\treturn false, nil\n", sp.rt(), sid, idx, sp.rt())
	p("\t\tcase *%sOrPredicate:\n\t\t\tif pr == nil {\n\t\t\t\treturn false, nil\n\t\t\t}\n\t\t\tfor _, sub := range pr.Items {\n\t\t\t\tok, err := evalSliceItemPredicates_%s_%d(rt, it, []%sPredicate{sub}, path, pr.Span)\n\t\t\t\tif err != nil {\n\t\t\t\t\treturn false, err\n\t\t\t\t}\n\t\t\t\tif ok {\n\t\t\t\t\treturn true, nil\n\t\t\t\t}\n\t\t\t}\n\t\t\treturn false, nil\n", sp.rt(), sid, idx, sp.rt())
	p("\t\tcase %sNotPredicate:\n\t\t\tok, err := evalSliceItemPredicates_%s_%d(rt, it, []%sPredicate{pr.Inner}, path, pr.Span)\n\t\t\tif err != nil {\n\t\t\t\treturn false, err\n\t\t\t}\n\t\t\treturn !ok, nil\n", sp.rt(), sid, idx, sp.rt())
	p("\t\tcase *%sNotPredicate:\n\t\t\tif pr == nil || pr.Inner == nil {\n\t\t\t\treturn true, nil\n\t\t\t}\n\t\t\tok, err := evalSliceItemPredicates_%s_%d(rt, it, []%sPredicate{pr.Inner}, path, pr.Span)\n\t\t\tif err != nil {\n\t\t\t\treturn false, err\n\t\t\t}\n\t\t\treturn !ok, nil\n", sp.rt(), sid, idx, sp.rt())
	p("\t\tcase %sSelfValuePredicate:\n", sp.rt())
	if elBase != nil && elBase.Kind == m.KindScalar {
		p("\t\t\treturn compareScalarVal_%s_%d(rt, it, pr.Value, path, pr.Span, %s)\n", sid, idx, sensLit)
	} else {
		p("\t\t\treturn false, rt.errAt(%sStageCompose, path, pr.Span, %s, fmt.Errorf(\"self-value predicate [?=...] is only supported on scalar targets\"))\n", sp.rt(), sensLit)
	}
	p("\t\tcase *%sSelfValuePredicate:\n\t\t\tif pr == nil {\n\t\t\t\treturn false, nil\n\t\t\t}\n", sp.rt())
	if elBase != nil && elBase.Kind == m.KindScalar {
		p("\t\t\treturn compareScalarVal_%s_%d(rt, it, pr.Value, path, pr.Span, %s)\n", sid, idx, sensLit)
	} else {
		p("\t\t\treturn false, rt.errAt(%sStageCompose, path, pr.Span, %s, fmt.Errorf(\"self-value predicate [?=...] is only supported on scalar targets\"))\n", sp.rt(), sensLit)
	}
	p("\t\tcase %sFieldPredicate:\n\t\t\treturn evalSliceItemFieldPred_%s_%d(rt, it, pr.Steps, pr.Value, path, pr.Span)\n", sp.rt(), sid, idx)
	p("\t\tcase *%sFieldPredicate:\n\t\t\tif pr == nil {\n\t\t\t\treturn false, nil\n\t\t\t}\n\t\t\treturn evalSliceItemFieldPred_%s_%d(rt, it, pr.Steps, pr.Value, path, pr.Span)\n", sp.rt(), sid, idx)
	p("\t\tdefault:\n\t\t\treturn false, rt.errAt(%sStageCompose, path, sp, %s, fmt.Errorf(\"unsupported predicate %%T\", pred))\n\t\t}\n", sp.rt(), sensLit)
	p("\t})\n}\n\n")

	p("func evalSliceItemFieldPred_%s_%d(rt *schemaComposeCtx, item %s, steps []%sPredicateStep, want %sExpr, path string, sp %sSpan) (bool, error) {\n",
		sid, idx, elStateGo, sp.rt(), sp.rt(), sp.rt())
	p("\t_ = rt\n\t_ = want\n\t_ = path\n\t_ = sp\n")
	p("\tif len(steps) == 0 {\n\t\treturn false, nil\n\t}\n")
	if elBase != nil {
		switch elBase.Kind {
		case m.KindStruct:
			esid := sp.mg.structIDs[elBase]
			p("\tif item == nil {\n\t\treturn false, nil\n\t}\n")
			p("\treturn evalFieldPred_%s(rt, item, steps, want, path, sp)\n", esid)
		case m.KindInterface:
			eiid := sp.mg.ifaceIDs[elBase]
			p("\tif item == nil || !item.set {\n\t\treturn false, nil\n\t}\n")
			p("\treturn evalFieldPredIface_%s(rt, item, steps, want, path, sp)\n", eiid)
		default:
			p("\treturn false, nil\n")
		}
	} else {
		p("\treturn false, nil\n")
	}
	p("}\n\n")

	// applySliceEntry_<SID>_<idx>: inline list, [+] single scalar, [-], [-*], queried scalar element op.
	p("func applySliceEntry_%s_%d(rt *schemaComposeCtx, st *schemaState_%s, seg %sPathSegment, ent %sEntry, pathPrefix, layer string, strictConcrete bool) error {\n",
		sid, idx, sid, sp.rt(), sp.rt())
	p("\t_ = strictConcrete\n")
	p("\tif len(seg.Predicates) > 0 {\n")
	p("\t\tif seg.Mutation == %sMutationAdd {\n\t\t\treturn rt.errAt(%sStageCompose, pathPrefix, ent.Span, %s, fmt.Errorf(\"insertion operator [+] does not accept predicates\"))\n\t\t}\n", sp.rt(), sp.rt(), sensLit)
	p("\t\tif !st.f_%d_set || len(st.f_%d_sl) == 0 {\n\t\t\tif seg.Mutation.IsStarred() {\n\t\t\t\treturn nil\n\t\t\t}\n\t\t\treturn rt.errAt(%sStageCompose, pathPrefix, ent.Span, %s, fmt.Errorf(\"query on %%q matched 0 elements\", pathPrefix))\n\t\t}\n", idx, idx, sp.rt(), sensLit)
	p("\t\tvar matches []int\n\t\tfor i, el := range st.f_%d_sl {\n", idx)
	p("\t\t\tok, err := evalSliceItemPredicates_%s_%d(rt, el, seg.Predicates, pathPrefix, seg.Span)\n\t\t\tif err != nil {\n\t\t\t\treturn err\n\t\t\t}\n\t\t\tif ok {\n\t\t\t\tmatches = append(matches, i)\n\t\t\t}\n\t\t}\n", sid, idx)
	p("\t\tif len(matches) == 0 {\n\t\t\tif seg.Mutation.IsStarred() {\n\t\t\t\treturn nil\n\t\t\t}\n\t\t\treturn rt.errAt(%sStageCompose, pathPrefix, ent.Span, %s, fmt.Errorf(\"query on %%q matched 0 elements for strict %%s\", pathPrefix, seg.Mutation.String()))\n\t\t}\n", sp.rt(), sensLit)
	p("\t\tif !seg.Mutation.IsStarred() && len(matches) > 1 {\n\t\t\treturn rt.errAt(%sStageCompose, pathPrefix, ent.Span, %s, fmt.Errorf(\"query on %%q matched %%d elements; strict %%s requires 1\", pathPrefix, len(matches), seg.Mutation.String()))\n\t\t}\n", sp.rt(), sensLit)
	p("\t\tif seg.Mutation.IsDelete() || (seg.Mutation == %sMutationNone && ent.Bodyless && ent.Value == nil) {\n", sp.rt())
	p("\t\t\tdelSet := map[int]bool{}\n\t\t\tfor _, mi := range matches {\n\t\t\t\tdelSet[mi] = true\n\t\t\t}\n")
	p("\t\t\tvar kept []%s\n\t\t\tfor i, el := range st.f_%d_sl {\n\t\t\t\tif !delSet[i] {\n\t\t\t\t\tkept = append(kept, el)\n\t\t\t\t}\n\t\t\t}\n\t\t\tst.f_%d_sl = kept\n\t\t\trt.record(pathPrefix, layer, ent.Span, true)\n\t\t\treturn nil\n\t\t}\n", elStateGo, idx, idx)
	if elBase != nil && elBase.Kind == m.KindScalar {
		p("\t\tfor _, mi := range matches {\n\t\t\tv, err := decodeFieldScalar_%s_%d(rt, ent.Value, pathPrefix, ent.Span, %s)\n\t\t\tif err != nil {\n\t\t\t\treturn err\n\t\t\t}\n\t\t\tst.f_%d_sl[mi] = v\n\t\t}\n\t\trt.record(pathPrefix, layer, ent.Span, true)\n\t\treturn nil\n", sid, idx, sensLit, idx)
	} else {
		p("\t\treturn rt.errAt(%sStageCompose, pathPrefix, ent.Span, %s, fmt.Errorf(\"queried inline entry not supported for structured slice %%q\", pathPrefix))\n", sp.rt(), sensLit)
	}
	p("\t}\n")

	p("\tif seg.Mutation == %sMutationDelete || (seg.Mutation == %sMutationNone && ent.Bodyless && ent.Value == nil) {\n", sp.rt(), sp.rt())
	p("\t\tif !st.f_%d_set {\n\t\t\treturn rt.errAt(%sStageCompose, pathPrefix, ent.Span, %s, fmt.Errorf(\"deletion target %%q does not exist\", pathPrefix))\n\t\t}\n", idx, sp.rt(), sensLit)
	p("\t\tst.f_%d_sl = nil\n\t\tst.f_%d_set = false\n\t\tst.f_%d_deleted = true\n\t\trt.clearPrefix(pathPrefix)\n\t\trt.record(pathPrefix, layer, ent.Span, true)\n\t\treturn nil\n\t}\n", idx, idx, idx)
	p("\tif seg.Mutation == %sMutationDeleteAll {\n\t\tif st.f_%d_set {\n\t\t\tst.f_%d_sl = nil\n\t\t\tst.f_%d_set = false\n\t\t\tst.f_%d_deleted = true\n\t\t\trt.clearPrefix(pathPrefix)\n\t\t\trt.record(pathPrefix, layer, ent.Span, true)\n\t\t}\n\t\treturn nil\n\t}\n", sp.rt(), idx, idx, idx, idx)

	if elBase != nil && elBase.Kind == m.KindScalar {
		p("\tif seg.Mutation == %sMutationAdd {\n", sp.rt())
		p("\t\tif _, isList := ent.Value.(%sList); isList {\n\t\t\treturn rt.errAt(%sStageCompose, pathPrefix, ent.Span, %s, fmt.Errorf(\"batch insertion is not supported for [+]; insert one element per operation\"))\n\t\t}\n", sp.rt(), sp.rt(), sensLit)
		p("\t\tv, err := decodeFieldScalar_%s_%d(rt, ent.Value, pathPrefix, ent.Span, %s)\n\t\tif err != nil {\n\t\t\treturn err\n\t\t}\n", sid, idx, sensLit)
		p("\t\tst.f_%d_sl = append(st.f_%d_sl, v)\n\t\tst.f_%d_set = true\n\t\tst.f_%d_deleted = false\n\t\treturn nil\n\t}\n", idx, idx, idx, idx)
		p("\tif seg.Mutation == %sMutationReplace && !st.f_%d_set {\n\t\treturn rt.errAt(%sStageCompose, pathPrefix, ent.Span, %s, fmt.Errorf(\"replacement target %%q does not exist\", pathPrefix))\n\t}\n", sp.rt(), idx, sp.rt(), sensLit)
		p("\tif seg.Mutation == %sMutationReplaceAll && !st.f_%d_set {\n\t\treturn nil\n\t}\n", sp.rt(), idx)
		p("\tlist, isList := ent.Value.(%sList)\n\tif !isList {\n\t\treturn rt.errAt(%sStageCompose, pathPrefix, ent.Span, %s, fmt.Errorf(\"slice field %%q requires a list or brace block\", pathPrefix))\n\t}\n", sp.rt(), sp.rt(), sensLit)
		p("\titems, err := decodeSliceScalarExpr_%s_%d(rt, list, pathPrefix, ent.Span, %s)\n\tif err != nil {\n\t\treturn err\n\t}\n", sid, idx, sensLit)
		p("\toverwrote := st.f_%d_set\n\tst.f_%d_sl = items\n\tst.f_%d_set = true\n\tst.f_%d_deleted = false\n\trt.record(pathPrefix, layer, ent.Span, overwrote)\n\treturn nil\n}\n\n", idx, idx, idx, idx)
	} else {
		p("\tif list, isList := ent.Value.(%sList); isList && len(list.Items) == 0 && (seg.Mutation == %sMutationNone || seg.Mutation == %sMutationReplace || seg.Mutation == %sMutationReplaceAll || seg.Mutation == %sMutationUpsertReplace) {\n", sp.rt(), sp.rt(), sp.rt(), sp.rt(), sp.rt())
		p("\t\tif seg.Mutation == %sMutationReplace && !st.f_%d_set {\n\t\t\treturn rt.errAt(%sStageCompose, pathPrefix, ent.Span, %s, fmt.Errorf(\"replacement target %%q does not exist\", pathPrefix))\n\t\t}\n", sp.rt(), idx, sp.rt(), sensLit)
		p("\t\tif seg.Mutation == %sMutationReplaceAll && !st.f_%d_set {\n\t\t\treturn nil\n\t\t}\n", sp.rt(), idx)
		p("\t\toverwrote := st.f_%d_set\n\t\tst.f_%d_sl = nil\n\t\tst.f_%d_set = true\n\t\tst.f_%d_deleted = false\n\t\trt.record(pathPrefix, layer, ent.Span, overwrote)\n\t\treturn nil\n\t}\n", idx, idx, idx, idx)
		p("\treturn rt.errAt(%sStageCompose, pathPrefix, ent.Span, %s, fmt.Errorf(\"slice field %%q requires structured elements\", pathPrefix))\n}\n\n", sp.rt(), sensLit)
	}

	// applySliceSection_<SID>_<idx>: mirrors { ... }, mirrors {}, jobs { { ... } { ... } }, jobs[+] { ... }, jobs[?command="sync"][~] { ... }.
	p("func applySliceSection_%s_%d(rt *schemaComposeCtx, st *schemaState_%s, sec *%sSection, pathPrefix, layer string, strictConcrete bool) error {\n",
		sid, idx, sid, sp.rt())
	p("\t_ = strictConcrete\n")
	p("\tif len(sec.Predicates) > 0 {\n")
	p("\t\tif sec.Mutation == %sMutationAdd {\n\t\t\treturn rt.errAt(%sStageCompose, pathPrefix, sec.Span, %s, fmt.Errorf(\"insertion operator [+] does not accept query predicates\"))\n\t\t}\n", sp.rt(), sp.rt(), sensLit)
	p("\t\tif !st.f_%d_set || len(st.f_%d_sl) == 0 {\n\t\t\tif sec.Mutation.IsStarred() {\n\t\t\t\treturn nil\n\t\t\t}\n\t\t\treturn rt.errAt(%sStageCompose, pathPrefix, sec.Span, %s, fmt.Errorf(\"query on %%q matched 0 elements for strict %%s\", pathPrefix, sec.Mutation.String()))\n\t\t}\n", idx, idx, sp.rt(), sensLit)
	p("\t\tvar matches []int\n\t\tfor i, el := range st.f_%d_sl {\n", idx)
	p("\t\t\tok, err := evalSliceItemPredicates_%s_%d(rt, el, sec.Predicates, pathPrefix, sec.Span)\n\t\t\tif err != nil {\n\t\t\t\treturn err\n\t\t\t}\n\t\t\tif ok {\n\t\t\t\tmatches = append(matches, i)\n\t\t\t}\n\t\t}\n", sid, idx)
	p("\t\tif len(matches) == 0 {\n\t\t\tif sec.Mutation.IsStarred() {\n\t\t\t\treturn nil\n\t\t\t}\n\t\t\treturn rt.errAt(%sStageCompose, pathPrefix, sec.Span, %s, fmt.Errorf(\"query on %%q matched 0 elements for strict %%s\", pathPrefix, sec.Mutation.String()))\n\t\t}\n", sp.rt(), sensLit)
	p("\t\tif !sec.Mutation.IsStarred() && len(matches) > 1 {\n\t\t\treturn rt.errAt(%sStageCompose, pathPrefix, sec.Span, %s, fmt.Errorf(\"query on %%q matched %%d elements; strict %%s requires 1\", pathPrefix, len(matches), sec.Mutation.String()))\n\t\t}\n", sp.rt(), sensLit)
	p("\t\tif sec.Mutation.IsDelete() {\n")
	p("\t\t\tdelSet := map[int]bool{}\n\t\t\tfor _, mi := range matches {\n\t\t\t\tdelSet[mi] = true\n\t\t\t}\n")
	p("\t\t\tvar kept []%s\n\t\t\tfor i, el := range st.f_%d_sl {\n\t\t\t\tif !delSet[i] {\n\t\t\t\t\tkept = append(kept, el)\n\t\t\t\t}\n\t\t\t}\n\t\t\tst.f_%d_sl = kept\n\t\t\trt.record(pathPrefix, layer, sec.Span, true)\n\t\t\treturn nil\n\t\t}\n", elStateGo, idx, idx)
	if elBase != nil && elBase.Kind == m.KindStruct {
		esid := sp.mg.structIDs[elBase]
		p("\t\tisReplace := sec.Mutation == %sMutationReplace || sec.Mutation == %sMutationReplaceAll || sec.Mutation == %sMutationUpsertReplace\n", sp.rt(), sp.rt(), sp.rt())
		p("\t\tfor _, mi := range matches {\n")
		p("\t\t\tePath := fmt.Sprintf(\"%%s[%%d]\", pathPrefix, mi)\n")
		p("\t\t\tel := st.f_%d_sl[mi]\n", idx)
		p("\t\t\tif isReplace || el == nil {\n\t\t\t\trt.clearPrefix(ePath)\n\t\t\t\tel = newState_%s()\n\t\t\t\tel.set = true\n\t\t\t\tst.f_%d_sl[mi] = el\n\t\t\t\trt.record(ePath, layer, sec.Span, true)\n\t\t\t}\n", esid, idx)
		p("\t\t\tfor _, ch := range sec.Items {\n\t\t\t\tif err := applyItem_%s(rt, el, ch, ePath, layer, strictConcrete); err != nil {\n\t\t\t\t\treturn err\n\t\t\t\t}\n\t\t\t}\n", esid)
		p("\t\t}\n\t\treturn nil\n")
	} else if elBase != nil && elBase.Kind == m.KindInterface {
		eiid := sp.mg.ifaceIDs[elBase]
		p("\t\tfor _, mi := range matches {\n")
		p("\t\t\tePath := fmt.Sprintf(\"%%s[%%d]\", pathPrefix, mi)\n")
		p("\t\t\tel := st.f_%d_sl[mi]\n", idx)
		p("\t\t\tif el == nil {\n\t\t\t\tel = newIfaceState_%s()\n\t\t\t\tst.f_%d_sl[mi] = el\n\t\t\t}\n", eiid, idx)
		p("\t\t\tif err := applySectionIface_%s(rt, el, sec, ePath, layer); err != nil {\n\t\t\t\treturn err\n\t\t\t}\n", eiid)
		p("\t\t}\n\t\treturn nil\n")
	} else {
		p("\t\treturn rt.errAt(%sStageCompose, pathPrefix, sec.Span, %s, fmt.Errorf(\"queried block mutation requires structured slice elements\"))\n", sp.rt(), sensLit)
	}
	p("\t}\n")

	p("\tswitch sec.Mutation {\n")
	p("\tcase %sMutationDelete:\n\t\tif !st.f_%d_set {\n\t\t\treturn rt.errAt(%sStageCompose, pathPrefix, sec.Span, %s, fmt.Errorf(\"deletion target %%q does not exist\", pathPrefix))\n\t\t}\n\t\tst.f_%d_sl = nil\n\t\tst.f_%d_set = false\n\t\tst.f_%d_deleted = true\n\t\trt.clearPrefix(pathPrefix)\n\t\trt.record(pathPrefix, layer, sec.Span, true)\n\t\treturn nil\n", sp.rt(), idx, sp.rt(), sensLit, idx, idx, idx)
	p("\tcase %sMutationDeleteAll:\n\t\tif st.f_%d_set {\n\t\t\tst.f_%d_sl = nil\n\t\t\tst.f_%d_set = false\n\t\t\tst.f_%d_deleted = true\n\t\t\trt.clearPrefix(pathPrefix)\n\t\t\trt.record(pathPrefix, layer, sec.Span, true)\n\t\t}\n\t\treturn nil\n", sp.rt(), idx, idx, idx, idx)
	p("\tcase %sMutationAdd:\n", sp.rt())
	if elBase != nil && elBase.Kind == m.KindStruct {
		esid := sp.mg.structIDs[elBase]
		p("\t\tfor _, ch := range sec.Items {\n\t\t\tif cs, ok := ch.(*%sSection); ok && cs.Name == \"\" {\n\t\t\t\treturn rt.errAt(%sStageCompose, pathPrefix, cs.Span, %s, fmt.Errorf(\"batch insertion is not supported for [+]; insert one element per operation\"))\n\t\t\t}\n\t\t}\n", sp.rt(), sp.rt(), sensLit)
		p("\t\tif sec.TypeQualifier != \"\" {\n\t\t\treturn rt.errAt(%sStageCompose, pathPrefix, sec.Span, %s, fmt.Errorf(\"type qualifier invalid on struct slice %%q\", pathPrefix))\n\t\t}\n", sp.rt(), sensLit)
		p("\t\tePath := fmt.Sprintf(\"%%s[%%d]\", pathPrefix, len(st.f_%d_sl))\n", idx)
		p("\t\tel := newState_%s()\n\t\tel.set = true\n", esid)
		p("\t\tfor _, ch := range sec.Items {\n\t\t\tif err := applyItem_%s(rt, el, ch, ePath, layer, strictConcrete); err != nil {\n\t\t\t\treturn err\n\t\t\t}\n\t\t}\n", esid)
		p("\t\tst.f_%d_sl = append(st.f_%d_sl, el)\n\t\tst.f_%d_set = true\n\t\tst.f_%d_deleted = false\n\t\treturn nil\n", idx, idx, idx, idx)
	} else if elBase != nil && elBase.Kind == m.KindInterface {
		eiid := sp.mg.ifaceIDs[elBase]
		p("\t\ttargetSec := sec\n")
		p("\t\tanonBlocks := 0\n\t\tvar onlyAnon *%sSection\n", sp.rt())
		p("\t\tfor _, ch := range sec.Items {\n\t\t\tif cs, ok := ch.(*%sSection); ok && cs.Name == \"\" {\n\t\t\t\tanonBlocks++\n\t\t\t\tonlyAnon = cs\n\t\t\t}\n\t\t}\n", sp.rt())
		p("\t\tif anonBlocks > 1 {\n\t\t\treturn rt.errAt(%sStageCompose, pathPrefix, sec.Span, %s, fmt.Errorf(\"batch insertion is not supported for [+]; insert one element per operation\"))\n\t\t}\n", sp.rt(), sensLit)
		p("\t\tif anonBlocks == 1 && len(sec.Items) == 1 && onlyAnon != nil {\n\t\t\ttargetSec = onlyAnon\n\t\t}\n")
		p("\t\tePath := fmt.Sprintf(\"%%s[%%d]\", pathPrefix, len(st.f_%d_sl))\n", idx)
		p("\t\tel := newIfaceState_%s()\n", eiid)
		p("\t\treplSec := *targetSec\n\t\treplSec.Mutation = %sMutationNone\n", sp.rt())
		p("\t\tif err := applySectionIface_%s(rt, el, &replSec, ePath, layer); err != nil {\n\t\t\treturn err\n\t\t}\n", eiid)
		p("\t\tst.f_%d_sl = append(st.f_%d_sl, el)\n\t\tst.f_%d_set = true\n\t\tst.f_%d_deleted = false\n\t\treturn nil\n", idx, idx, idx, idx)
	} else {
		p("\t\treturn rt.errAt(%sStageCompose, pathPrefix, sec.Span, %s, fmt.Errorf(\"block [+] on scalar slice %%q is ambiguous; pass a single scalar value per [+] operation\", pathPrefix))\n", sp.rt(), sensLit)
	}
	p("\tcase %sMutationNone, %sMutationReplace, %sMutationReplaceAll, %sMutationUpsertReplace:\n", sp.rt(), sp.rt(), sp.rt(), sp.rt())
	p("\t\tif sec.Mutation == %sMutationReplace && !st.f_%d_set {\n\t\t\treturn rt.errAt(%sStageCompose, pathPrefix, sec.Span, %s, fmt.Errorf(\"replacement target %%q does not exist\", pathPrefix))\n\t\t}\n", sp.rt(), idx, sp.rt(), sensLit)
	p("\t\tif sec.Mutation == %sMutationReplaceAll && !st.f_%d_set {\n\t\t\treturn nil\n\t\t}\n", sp.rt(), idx)
	p("\t\toverwrote := st.f_%d_set\n\t\trt.clearPrefix(pathPrefix)\n\t\trt.record(pathPrefix, layer, sec.Span, overwrote)\n\t\tvar newItems []%s\n", idx, elStateGo)
	p("\t\tif !sec.EmptyBrace {\n")
	p("\t\t\tnewItems = make([]%s, 0, len(sec.Items))\n", elStateGo)
	p("\t\t\tfor _, ch := range sec.Items {\n")
	p("\t\t\t\tswitch cv := ch.(type) {\n")
	p("\t\t\t\tcase %sEntry:\n", sp.rt())
	p("\t\t\t\t\tif !cv.Anonymous {\n\t\t\t\t\t\treturn rt.errAt(%sStageCompose, pathPrefix, cv.Span, %s, fmt.Errorf(\"unexpected keyed entry %%q inside slice %%q\", cv.Key, pathPrefix))\n\t\t\t\t\t}\n", sp.rt(), sensLit)
	if elBase != nil && elBase.Kind == m.KindScalar {
		p("\t\t\t\t\tvDec, err := decodeFieldScalar_%s_%d(rt, cv.Value, fmt.Sprintf(\"%%s[%%d]\", pathPrefix, len(newItems)), cv.Span, %s)\n\t\t\t\t\tif err != nil {\n\t\t\t\t\t\treturn err\n\t\t\t\t\t}\n\t\t\t\t\tnewItems = append(newItems, vDec)\n", sid, idx, sensLit)
	} else {
		p("\t\t\t\t\treturn rt.errAt(%sStageCompose, pathPrefix, cv.Span, %s, fmt.Errorf(\"expected structured element for slice %%q, got scalar\", pathPrefix))\n", sp.rt(), sensLit)
	}
	p("\t\t\t\tcase *%sSection:\n", sp.rt())
	p("\t\t\t\t\tif cv.Name != \"\" {\n\t\t\t\t\t\treturn rt.errAt(%sStageCompose, pathPrefix, cv.Span, %s, fmt.Errorf(\"unexpected named block %%q inside anonymous slice %%q\", cv.Name, pathPrefix))\n\t\t\t\t\t}\n", sp.rt(), sensLit)
	if elBase != nil && elBase.Kind == m.KindStruct {
		esid := sp.mg.structIDs[elBase]
		p("\t\t\t\t\tif cv.TypeQualifier != \"\" {\n\t\t\t\t\t\treturn rt.errAt(%sStageCompose, pathPrefix, cv.Span, %s, fmt.Errorf(\"type qualifier invalid on struct slice %%q\", pathPrefix))\n\t\t\t\t\t}\n", sp.rt(), sensLit)
		p("\t\t\t\t\tePath := fmt.Sprintf(\"%%s[%%d]\", pathPrefix, len(newItems))\n")
		p("\t\t\t\t\tel := newState_%s()\n\t\t\t\t\tel.set = true\n\t\t\t\t\tfor _, sub := range cv.Items {\n\t\t\t\t\t\tif err := applyItem_%s(rt, el, sub, ePath, layer, strictConcrete); err != nil {\n\t\t\t\t\t\t\treturn err\n\t\t\t\t\t\t}\n\t\t\t\t\t}\n\t\t\t\t\tnewItems = append(newItems, el)\n", esid, esid)
	} else if elBase != nil && elBase.Kind == m.KindInterface {
		eiid := sp.mg.ifaceIDs[elBase]
		p("\t\t\t\t\tePath := fmt.Sprintf(\"%%s[%%d]\", pathPrefix, len(newItems))\n")
		p("\t\t\t\t\tel := newIfaceState_%s()\n\t\t\t\t\tif err := applySectionIface_%s(rt, el, cv, ePath, layer); err != nil {\n\t\t\t\t\t\treturn err\n\t\t\t\t\t}\n\t\t\t\t\tnewItems = append(newItems, el)\n", eiid, eiid)
	} else {
		p("\t\t\t\t\treturn rt.errAt(%sStageCompose, pathPrefix, cv.Span, %s, fmt.Errorf(\"cannot populate scalar slice %%q with structured block\", pathPrefix))\n", sp.rt(), sensLit)
	}
	p("\t\t\t\t}\n\t\t\t}\n\t\t}\n")
	p("\t\tst.f_%d_sl = newItems\n\t\tst.f_%d_set = true\n\t\tst.f_%d_deleted = false\n\t\treturn nil\n", idx, idx, idx)
	p("\tdefault:\n\t\treturn rt.errAt(%sStageCompose, pathPrefix, sec.Span, %s, fmt.Errorf(\"unsupported slice block operator %%s on %%q\", sec.Mutation.String(), pathPrefix))\n\t}\n}\n\n", sp.rt(), sensLit)
}

func (sp *schemaParserGen) emitStructPredicates(b *bytes.Buffer, tm *m.TypeModel, sid string) {
	p := func(fStr string, a ...any) { fmt.Fprintf(b, fStr, a...) }

	p("func evalPredicates_%s(rt *schemaComposeCtx, st *schemaState_%s, preds []%sPredicate, path string, sp %sSpan) (bool, error) {\n",
		sid, sid, sp.rt(), sp.rt())
	p("\tif len(preds) == 0 {\n\t\treturn true, nil\n\t}\n")
	p("\treturn evalSchemaPredList(preds, st, func(item *schemaState_%s, pred %sPredicate) (bool, error) {\n", sid, sp.rt())
	p("\t\tswitch pr := pred.(type) {\n")
	p("\t\tcase %sAndPredicate:\n\t\t\treturn evalPredicates_%s(rt, item, pr.Items, path, pr.Span)\n", sp.rt(), sid)
	p("\t\tcase *%sAndPredicate:\n\t\t\tif pr == nil {\n\t\t\t\treturn true, nil\n\t\t\t}\n\t\t\treturn evalPredicates_%s(rt, item, pr.Items, path, pr.Span)\n", sp.rt(), sid)
	p("\t\tcase %sOrPredicate:\n\t\t\tfor _, sub := range pr.Items {\n\t\t\t\tok, err := evalPredicates_%s(rt, item, []%sPredicate{sub}, path, pr.Span)\n\t\t\t\tif err != nil {\n\t\t\t\t\treturn false, err\n\t\t\t\t}\n\t\t\t\tif ok {\n\t\t\t\t\treturn true, nil\n\t\t\t\t}\n\t\t\t}\n\t\t\treturn false, nil\n", sp.rt(), sid, sp.rt())
	p("\t\tcase *%sOrPredicate:\n\t\t\tif pr == nil {\n\t\t\t\treturn false, nil\n\t\t\t}\n\t\t\tfor _, sub := range pr.Items {\n\t\t\t\tok, err := evalPredicates_%s(rt, item, []%sPredicate{sub}, path, pr.Span)\n\t\t\t\tif err != nil {\n\t\t\t\t\treturn false, err\n\t\t\t\t}\n\t\t\t\tif ok {\n\t\t\t\t\treturn true, nil\n\t\t\t\t}\n\t\t\t}\n\t\t\treturn false, nil\n", sp.rt(), sid, sp.rt())
	p("\t\tcase %sNotPredicate:\n\t\t\tok, err := evalPredicates_%s(rt, item, []%sPredicate{pr.Inner}, path, pr.Span)\n\t\t\tif err != nil {\n\t\t\t\treturn false, err\n\t\t\t}\n\t\t\treturn !ok, nil\n", sp.rt(), sid, sp.rt())
	p("\t\tcase *%sNotPredicate:\n\t\t\tif pr == nil || pr.Inner == nil {\n\t\t\t\treturn true, nil\n\t\t\t}\n\t\t\tok, err := evalPredicates_%s(rt, item, []%sPredicate{pr.Inner}, path, pr.Span)\n\t\t\tif err != nil {\n\t\t\t\treturn false, err\n\t\t\t}\n\t\t\treturn !ok, nil\n", sp.rt(), sid, sp.rt())
	p("\t\tcase %sSelfValuePredicate:\n\t\t\treturn false, rt.errAt(%sStageCompose, path, pr.Span, false, fmt.Errorf(\"self-value predicate [?=...] is only supported on scalar targets\"))\n", sp.rt(), sp.rt())
	p("\t\tcase *%sSelfValuePredicate:\n\t\t\treturn false, rt.errAt(%sStageCompose, path, sp, false, fmt.Errorf(\"self-value predicate [?=...] is only supported on scalar targets\"))\n", sp.rt(), sp.rt())
	p("\t\tcase %sFieldPredicate:\n\t\t\treturn evalFieldPred_%s(rt, item, pr.Steps, pr.Value, path, pr.Span)\n", sp.rt(), sid)
	p("\t\tcase *%sFieldPredicate:\n\t\t\tif pr == nil {\n\t\t\t\treturn false, nil\n\t\t\t}\n\t\t\treturn evalFieldPred_%s(rt, item, pr.Steps, pr.Value, path, pr.Span)\n", sp.rt(), sid)
	p("\t\tdefault:\n\t\t\treturn false, rt.errAt(%sStageCompose, path, sp, false, fmt.Errorf(\"unsupported predicate %%T\", pred))\n\t\t}\n\t})\n}\n\n", sp.rt())

	p("func evalFieldPred_%s(rt *schemaComposeCtx, st *schemaState_%s, steps []%sPredicateStep, want %sExpr, path string, sp %sSpan) (bool, error) {\n",
		sid, sid, sp.rt(), sp.rt(), sp.rt())
	p("\t_ = rt\n\t_ = want\n\t_ = sp\n")
	p("\tif st == nil || len(steps) == 0 {\n\t\treturn false, nil\n\t}\n")
	p("\tstep := steps[0]\n")
	p("\tfp := rt.joinPath(path, step.Field)\n")
	p("\tswitch step.Field {\n")
	for idx, f := range tm.Fields {
		if f.InputOnly || f.RuntimeOnly {
			continue
		}
		base := unwrapPtr(f.Type)
		if base == nil {
			continue
		}
		p("\tcase %s:\n", fieldCaseNames(f))
		switch base.Kind {
		case m.KindScalar:
			p("\t\tif len(steps) > 1 || len(step.Predicates) > 0 {\n\t\t\treturn false, nil\n\t\t}\n")
			p("\t\tif !st.f_%d_set {\n\t\t\treturn false, nil\n\t\t}\n", idx)
			if f.Policy == m.ProviderBacked {
				p("\t\treturn false, nil\n")
			} else {
				p("\t\treturn compareScalarVal_%s_%d(rt, st.val.%s, want, fp, sp, %t)\n", sid, idx, f.GoName, f.Sensitive)
			}
		case m.KindStruct:
			csid := sp.mg.structIDs[base]
			p("\t\tif st.f_%d_st == nil {\n\t\t\treturn false, nil\n\t\t}\n", idx)
			p("\t\tif len(step.Predicates) > 0 {\n\t\t\tok, err := evalPredicates_%s(rt, st.f_%d_st, step.Predicates, fp, step.Span)\n\t\t\tif err != nil || !ok {\n\t\t\t\treturn false, err\n\t\t\t}\n\t\t}\n", csid, idx)
			p("\t\tif len(steps) == 1 {\n\t\t\treturn false, nil\n\t\t}\n")
			p("\t\treturn evalFieldPred_%s(rt, st.f_%d_st, steps[1:], want, fp, sp)\n", csid, idx)
		case m.KindInterface:
			iid := sp.mg.ifaceIDs[base]
			p("\t\tif st.f_%d_if == nil || !st.f_%d_if.set {\n\t\t\treturn false, nil\n\t\t}\n", idx, idx)
			p("\t\tif len(step.Predicates) > 0 {\n\t\t\tok, err := evalPredicatesIface_%s(rt, st.f_%d_if, step.Predicates, fp, step.Span)\n\t\t\tif err != nil || !ok {\n\t\t\t\treturn false, err\n\t\t\t}\n\t\t}\n", iid, idx)
			p("\t\tif len(steps) == 1 {\n\t\t\treturn false, nil\n\t\t}\n")
			p("\t\treturn evalFieldPredIface_%s(rt, st.f_%d_if, steps[1:], want, fp, sp)\n", iid, idx)
		case m.KindSlice:
			elBase := unwrapPtr(base.ElemType)
			p("\t\tif !st.f_%d_set || len(st.f_%d_sl) == 0 {\n\t\t\treturn false, nil\n\t\t}\n", idx, idx)
			p("\t\tfor _, el := range st.f_%d_sl {\n", idx)
			p("\t\t\tif len(step.Predicates) > 0 {\n\t\t\t\tok, err := evalSliceItemPredicates_%s_%d(rt, el, step.Predicates, fp, step.Span)\n\t\t\t\tif err != nil {\n\t\t\t\t\treturn false, err\n\t\t\t\t}\n\t\t\t\tif !ok {\n\t\t\t\t\tcontinue\n\t\t\t\t}\n\t\t\t}\n", sid, idx)
			p("\t\t\tif len(steps) == 1 {\n")
			if elBase != nil && elBase.Kind == m.KindScalar {
				p("\t\t\t\tok, err := compareScalarVal_%s_%d(rt, el, want, fp, sp, %t)\n\t\t\t\tif err != nil {\n\t\t\t\t\treturn false, err\n\t\t\t\t}\n\t\t\t\tif ok {\n\t\t\t\t\treturn true, nil\n\t\t\t\t}\n", sid, idx, f.Sensitive)
			} else {
				p("\t\t\t\treturn false, nil\n")
			}
			p("\t\t\t} else {\n")
			if elBase != nil && elBase.Kind == m.KindStruct {
				esid := sp.mg.structIDs[elBase]
				p("\t\t\t\tok, err := evalFieldPred_%s(rt, el, steps[1:], want, fp, sp)\n\t\t\t\tif err != nil {\n\t\t\t\t\treturn false, err\n\t\t\t\t}\n\t\t\t\tif ok {\n\t\t\t\t\treturn true, nil\n\t\t\t\t}\n", esid)
			} else if elBase != nil && elBase.Kind == m.KindInterface {
				eiid := sp.mg.ifaceIDs[elBase]
				p("\t\t\t\tok, err := evalFieldPredIface_%s(rt, el, steps[1:], want, fp, sp)\n\t\t\t\tif err != nil {\n\t\t\t\t\treturn false, err\n\t\t\t\t}\n\t\t\t\tif ok {\n\t\t\t\t\treturn true, nil\n\t\t\t\t}\n", eiid)
			} else {
				p("\t\t\t\treturn false, nil\n")
			}
			p("\t\t\t}\n")
			p("\t\t}\n\t\treturn false, nil\n")
		case m.KindMap:
			vBase := unwrapPtr(base.ElemType)
			p("\t\tif !st.f_%d_set || len(st.f_%d_keys) == 0 {\n\t\t\treturn false, nil\n\t\t}\n", idx, idx)
			p("\t\tfor _, mk := range st.f_%d_keys {\n", idx)
			p("\t\t\tmv := st.f_%d_vals[mk]\n\t\t\tmkPath := rt.joinPath(fp, st.f_%d_kstr[mk])\n", idx, idx)
			p("\t\t\tif len(step.Predicates) > 0 {\n\t\t\t\tok, err := evalMapEntryPredicates_%s_%d(rt, mv, step.Predicates, mkPath, step.Span)\n\t\t\t\tif err != nil {\n\t\t\t\t\treturn false, err\n\t\t\t\t}\n\t\t\t\tif !ok {\n\t\t\t\t\tcontinue\n\t\t\t\t}\n\t\t\t}\n", sid, idx)
			p("\t\t\tif len(steps) == 1 {\n")
			if vBase != nil && vBase.Kind == m.KindScalar {
				p("\t\t\t\tok, err := compareScalarVal_%s_%d(rt, mv, want, mkPath, sp, %t)\n\t\t\t\tif err != nil {\n\t\t\t\t\treturn false, err\n\t\t\t\t}\n\t\t\t\tif ok {\n\t\t\t\t\treturn true, nil\n\t\t\t\t}\n", sid, idx, f.Sensitive)
			} else {
				p("\t\t\t\treturn false, nil\n")
			}
			p("\t\t\t} else {\n")
			if vBase != nil && vBase.Kind == m.KindStruct {
				vsid := sp.mg.structIDs[vBase]
				p("\t\t\t\tok, err := evalFieldPred_%s(rt, mv, steps[1:], want, mkPath, sp)\n\t\t\t\tif err != nil {\n\t\t\t\t\treturn false, err\n\t\t\t\t}\n\t\t\t\tif ok {\n\t\t\t\t\treturn true, nil\n\t\t\t\t}\n", vsid)
			} else if vBase != nil && vBase.Kind == m.KindInterface {
				viid := sp.mg.ifaceIDs[vBase]
				p("\t\t\t\tok, err := evalFieldPredIface_%s(rt, mv, steps[1:], want, mkPath, sp)\n\t\t\t\tif err != nil {\n\t\t\t\t\treturn false, err\n\t\t\t\t}\n\t\t\t\tif ok {\n\t\t\t\t\treturn true, nil\n\t\t\t\t}\n", viid)
			} else {
				p("\t\t\t\treturn false, nil\n")
			}
			p("\t\t\t}\n")
			p("\t\t}\n\t\treturn false, nil\n")
		}
	}
	p("\tdefault:\n\t\treturn false, nil\n\t}\n}\n\n")
}

func (sp *schemaParserGen) emitStructPathPresent(b *bytes.Buffer, tm *m.TypeModel, sid string) {
	p := func(fStr string, a ...any) { fmt.Fprintf(b, fStr, a...) }
	p("func schemaPathPresent_%s(st *schemaState_%s, parts []string) bool {\n", sid, sid)
	p("\tif st == nil || len(parts) == 0 {\n\t\treturn st != nil\n\t}\n")
	p("\tswitch parts[0] {\n")
	for idx, f := range tm.Fields {
		if f.InputOnly || f.RuntimeOnly {
			continue
		}
		base := unwrapPtr(f.Type)
		if base == nil {
			continue
		}
		p("\tcase %s:\n", fieldCaseNames(f))
		switch base.Kind {
		case m.KindScalar:
			p("\t\tif len(parts) > 1 {\n\t\t\treturn false\n\t\t}\n\t\treturn st.f_%d_set\n", idx)
		case m.KindSlice:
			p("\t\tif len(parts) > 1 {\n\t\t\treturn false\n\t\t}\n\t\treturn st.f_%d_set\n", idx)
		case m.KindStruct:
			csid := sp.mg.structIDs[base]
			p("\t\tif len(parts) == 1 {\n\t\t\treturn st.f_%d_set\n\t\t}\n", idx)
			p("\t\treturn schemaPathPresent_%s(st.f_%d_st, parts[1:])\n", csid, idx)
		case m.KindInterface:
			iid := sp.mg.ifaceIDs[base]
			p("\t\tif st.f_%d_if == nil || !st.f_%d_if.set {\n\t\t\treturn false\n\t\t}\n", idx, idx)
			p("\t\tif len(parts) == 1 {\n\t\t\treturn true\n\t\t}\n")
			p("\t\treturn schemaPathPresentIface_%s(st.f_%d_if, parts[1:])\n", iid, idx)
		case m.KindMap:
			p("\t\tif !st.f_%d_set {\n\t\t\treturn false\n\t\t}\n", idx)
			p("\t\tif len(parts) == 1 {\n\t\t\treturn true\n\t\t}\n")
			p("\t\tkStr := parts[1]\n\t\tfor _, mk := range st.f_%d_keys {\n\t\t\tif st.f_%d_kstr[mk] == kStr {\n", idx, idx)
			vBase := unwrapPtr(base.ElemType)
			if vBase != nil && vBase.Kind == m.KindStruct {
				vsid := sp.mg.structIDs[vBase]
				p("\t\t\t\treturn schemaPathPresent_%s(st.f_%d_vals[mk], parts[2:])\n", vsid, idx)
			} else if vBase != nil && vBase.Kind == m.KindInterface {
				viid := sp.mg.ifaceIDs[vBase]
				p("\t\t\t\treturn schemaPathPresentIface_%s(st.f_%d_vals[mk], parts[2:])\n", viid, idx)
			} else {
				p("\t\t\t\treturn len(parts) == 2\n")
			}
			p("\t\t\t}\n\t\t}\n\t\treturn false\n")
		}
	}
	p("\tdefault:\n\t\treturn false\n\t}\n}\n\n")
}

func (sp *schemaParserGen) typeNeedsFinalizeInit(tm *m.TypeModel, seen map[*m.TypeModel]bool) bool {
	if tm == nil || seen[tm] {
		return false
	}
	seen[tm] = true
	if sp.mg.model.EffectiveInitializer(nil, tm) != nil {
		return true
	}
	for _, f := range tm.Fields {
		if f.InputOnly || f.RuntimeOnly {
			continue
		}
		if f.Default != nil || f.Environment != "" || f.Required || f.Initializer != nil {
			return true
		}
		if f.Type != nil && f.Type.Kind == m.KindStruct && sp.typeNeedsFinalizeInit(f.Type, seen) {
			return true
		}
	}
	return false
}

func (sp *schemaParserGen) emitStructFinalize(b *bytes.Buffer, tm *m.TypeModel, sid, structGo string) {
	p := func(fStr string, a ...any) { fmt.Fprintf(b, fStr, a...) }
	p("func finalize_%s(rt *schemaComposeCtx, st *schemaState_%s, pathPrefix string) (%s, error) {\n", sid, sid, structGo)
	p("\tvar out %s\n\t_ = pathPrefix\n", structGo)
	p("\tif st == nil {\n\t\tst = newState_%s()\n\t}\n", sid)
	if initSpec := sp.mg.model.EffectiveInitializer(nil, tm); initSpec != nil && initSpec.ReturnsError {
		fn := sp.mg.qualifyFuncRef(initSpec.ImportPath, initSpec.FuncName, initSpec.FuncRef)
		p("\tinitSt, initErr := %s()\n\tif initErr != nil {\n\t\treturn out, rt.errAt(%sStageValidate, pathPrefix, %sSpan{}, false, initErr)\n\t}\n\tout = initSt\n",
			fn, sp.rt(), sp.rt())
		// Preserve explicitly set scalar fields from st.val over initializer output.
		for idx, f := range tm.Fields {
			if f.InputOnly || f.RuntimeOnly {
				continue
			}
			base := unwrapPtr(f.Type)
			if base != nil && base.Kind == m.KindScalar && f.Policy != m.ProviderBacked {
				p("\tif st.f_%d_set {\n\t\tout.%s = st.val.%s\n\t}\n", idx, f.GoName, f.GoName)
			}
		}
	} else {
		p("\tout = st.val\n")
	}

	for idx, f := range tm.Fields {
		if f.InputOnly || f.RuntimeOnly {
			continue
		}
		base := unwrapPtr(f.Type)
		if base == nil {
			continue
		}
		fPtr := f.Type != nil && f.Type.Kind == m.KindPointer
		p("\t{\n\t\tfPath := rt.joinPath(pathPrefix, %q)\n\t\t_ = fPath\n", f.Key)
		if f.Environment != "" && f.Policy != m.ProviderBacked && base.Kind == m.KindScalar {
			p("\t\tif !st.f_%d_set && !st.f_%d_deleted && rt.lookup != nil {\n", idx, idx)
			p("\t\t\tif ev, ok := rt.lookup(%q); ok", f.Environment)
			if f.EnvironmentNonEmpty {
				p(" && ev != \"\"")
			}
			p(" {\n")
			p("\t\t\t\tv, err := decodeFieldScalar_%s_%d(rt, %sLiteral{Value: ev}, fPath, %sSpan{}, %t)\n\t\t\t\tif err != nil {\n\t\t\t\t\treturn out, err\n\t\t\t\t}\n",
				sid, idx, sp.rt(), sp.rt(), f.Sensitive)
			p("\t\t\t\tout.%s = v\n\t\t\t\tst.f_%d_set = true\n\t\t\t}\n\t\t}\n", f.GoName, idx)
		}
		if f.Default != nil && f.Policy != m.ProviderBacked {
			if exCode, err := expressionWithPkg(f.Default, strings.TrimSuffix(sp.rt(), ".")); err == nil {
				switch base.Kind {
				case m.KindScalar:
					p("\t\tif !st.f_%d_set && !st.f_%d_deleted {\n", idx, idx)
					p("\t\t\tdv, err := decodeFieldScalar_%s_%d(rt, %s, fPath, %sSpan{}, %t)\n\t\t\tif err != nil {\n\t\t\t\treturn out, err\n\t\t\t}\n",
						sid, idx, exCode, sp.rt(), f.Sensitive)
					p("\t\t\tout.%s = dv\n\t\t\tst.f_%d_set = true\n\t\t}\n", f.GoName, idx)
				case m.KindSlice:
					elBase := unwrapPtr(base.ElemType)
					if elBase != nil && elBase.Kind == m.KindScalar {
						p("\t\tif !st.f_%d_set && !st.f_%d_deleted {\n", idx, idx)
						p("\t\t\tdv, err := decodeSliceScalarExpr_%s_%d(rt, %s, fPath, %sSpan{}, %t)\n\t\t\tif err != nil {\n\t\t\t\treturn out, err\n\t\t\t}\n",
							sid, idx, exCode, sp.rt(), f.Sensitive)
						p("\t\t\tst.f_%d_sl = dv\n\t\t\tst.f_%d_set = true\n\t\t}\n", idx, idx)
					}
				}
			}
		}

		if f.Required {
			p("\t\tif !st.f_%d_set {\n\t\t\treturn out, rt.errAt(%sStageValidate, fPath, %sSpan{}, %t, fmt.Errorf(\"missing required field %%q\", fPath))\n\t\t}\n",
				idx, sp.rt(), sp.rt(), f.Sensitive)
		}

		switch base.Kind {
		case m.KindScalar:
			if f.Policy == m.ProviderBacked {
				fullGo := sp.mg.fullGoType(f.Type)
				p("\t\tif st.f_%d_set && st.f_%d_prov != nil {\n", idx, idx)
				p("\t\t\tcv, err := %sResolveField[%s](rt.ctx, rt.r, st.f_%d_prov, fPath, %t)\n\t\t\tif err != nil {\n\t\t\t\treturn out, err\n\t\t\t}\n\t\t\tout.%s = cv\n\t\t}\n",
					sp.rt(), fullGo, idx, f.Sensitive, f.GoName)
			}
		case m.KindStruct:
			csid := sp.mg.structIDs[base]
			if !fPtr && sp.typeNeedsFinalizeInit(base, map[*m.TypeModel]bool{}) {
				p("\t\tif st.f_%d_st != nil || !st.f_%d_deleted {\n", idx, idx)
			} else {
				p("\t\tif st.f_%d_st != nil {\n", idx)
			}
			p("\t\t\tsv, err := finalize_%s(rt, st.f_%d_st, fPath)\n\t\t\tif err != nil {\n\t\t\t\treturn out, err\n\t\t\t}\n", csid, idx)
			if fPtr {
				p("\t\t\tout.%s = &sv\n", f.GoName)
			} else {
				p("\t\t\tout.%s = sv\n", f.GoName)
			}
			p("\t\t}\n")
		case m.KindInterface:
			iid := sp.mg.ifaceIDs[base]
			p("\t\tif st.f_%d_if != nil && st.f_%d_if.set {\n", idx, idx)
			p("\t\t\tiv, err := finalizeIface_%s(rt, st.f_%d_if, fPath)\n\t\t\tif err != nil {\n\t\t\t\treturn out, err\n\t\t\t}\n\t\t\tout.%s = iv\n\t\t}\n", iid, idx, f.GoName)
		case m.KindSlice:
			elTM := base.ElemType
			elBase := unwrapPtr(elTM)
			elGo := sp.mg.fullGoType(elTM)
			elPtr := elTM != nil && elTM.Kind == m.KindPointer
			p("\t\tif st.f_%d_set {\n", idx)
			if elBase != nil && elBase.Kind == m.KindStruct {
				esid := sp.mg.structIDs[elBase]
				p("\t\t\toutSl := make([]%s, len(st.f_%d_sl))\n", elGo, idx)
				p("\t\t\tfor i, it := range st.f_%d_sl {\n", idx)
				p("\t\t\t\tiv, err := finalize_%s(rt, it, fmt.Sprintf(\"%%s[%%d]\", fPath, i))\n\t\t\t\tif err != nil {\n\t\t\t\t\treturn out, err\n\t\t\t\t}\n", esid)
				if elPtr {
					p("\t\t\t\toutSl[i] = &iv\n")
				} else {
					p("\t\t\t\toutSl[i] = iv\n")
				}
				p("\t\t\t}\n\t\t\tout.%s = outSl\n", f.GoName)
			} else if elBase != nil && elBase.Kind == m.KindInterface {
				eiid := sp.mg.ifaceIDs[elBase]
				p("\t\t\toutSl := make([]%s, len(st.f_%d_sl))\n", elGo, idx)
				p("\t\t\tfor i, it := range st.f_%d_sl {\n", idx)
				p("\t\t\t\tiv, err := finalizeIface_%s(rt, it, fmt.Sprintf(\"%%s[%%d]\", fPath, i))\n\t\t\t\tif err != nil {\n\t\t\t\t\treturn out, err\n\t\t\t\t}\n\t\t\t\toutSl[i] = iv\n", eiid)
				p("\t\t\t}\n\t\t\tout.%s = outSl\n", f.GoName)
			} else {
				p("\t\t\tout.%s = append([]%s(nil), st.f_%d_sl...)\n", f.GoName, elGo, idx)
			}
			p("\t\t}\n")
		case m.KindMap:
			kGo := sp.mapKeyGoType(f)
			vTM := base.ElemType
			vBase := unwrapPtr(vTM)
			vGo := sp.mg.fullGoType(vTM)
			vPtr := vTM != nil && vTM.Kind == m.KindPointer
			p("\t\tif st.f_%d_set {\n", idx)
			p("\t\t\toutMap := make(map[%s]%s, len(st.f_%d_keys))\n", kGo, vGo, idx)
			p("\t\t\tfor _, mk := range st.f_%d_keys {\n", idx)
			p("\t\t\t\tmkPath := rt.joinPath(fPath, st.f_%d_kstr[mk])\n\t\t\t\t_ = mkPath\n", idx)
			if vBase != nil && vBase.Kind == m.KindStruct {
				vsid := sp.mg.structIDs[vBase]
				p("\t\t\t\tmv, err := finalize_%s(rt, st.f_%d_vals[mk], mkPath)\n\t\t\t\tif err != nil {\n\t\t\t\t\treturn out, err\n\t\t\t\t}\n", vsid, idx)
				if vPtr {
					p("\t\t\t\toutMap[mk] = &mv\n")
				} else {
					p("\t\t\t\toutMap[mk] = mv\n")
				}
			} else if vBase != nil && vBase.Kind == m.KindInterface {
				viid := sp.mg.ifaceIDs[vBase]
				p("\t\t\t\tmv, err := finalizeIface_%s(rt, st.f_%d_vals[mk], mkPath)\n\t\t\t\tif err != nil {\n\t\t\t\t\treturn out, err\n\t\t\t\t}\n\t\t\t\toutMap[mk] = mv\n", viid, idx)
			} else if vBase != nil && vBase.Kind == m.KindSlice {
				velTM := vBase.ElemType
				velBase := unwrapPtr(velTM)
				velGo := sp.mg.fullGoType(velTM)
				velPtr := velTM != nil && velTM.Kind == m.KindPointer
				if velBase != nil && velBase.Kind == m.KindStruct {
					esid := sp.mg.structIDs[velBase]
					p("\t\t\t\trawSl := st.f_%d_vals[mk]\n\t\t\t\tslOut := make([]%s, len(rawSl))\n\t\t\t\tfor si, sit := range rawSl {\n\t\t\t\t\tiv, err := finalize_%s(rt, sit, fmt.Sprintf(\"%%s[%%d]\", mkPath, si))\n\t\t\t\t\tif err != nil {\n\t\t\t\t\t\treturn out, err\n\t\t\t\t\t}\n", idx, velGo, esid)
					if velPtr {
						p("\t\t\t\t\tslOut[si] = &iv\n")
					} else {
						p("\t\t\t\t\tslOut[si] = iv\n")
					}
					p("\t\t\t\t}\n\t\t\t\toutMap[mk] = slOut\n")
				} else if velBase != nil && velBase.Kind == m.KindInterface {
					eiid := sp.mg.ifaceIDs[velBase]
					p("\t\t\t\trawSl := st.f_%d_vals[mk]\n\t\t\t\tslOut := make([]%s, len(rawSl))\n\t\t\t\tfor si, sit := range rawSl {\n\t\t\t\t\tiv, err := finalizeIface_%s(rt, sit, fmt.Sprintf(\"%%s[%%d]\", mkPath, si))\n\t\t\t\t\tif err != nil {\n\t\t\t\t\t\treturn out, err\n\t\t\t\t\t}\n\t\t\t\t\tslOut[si] = iv\n\t\t\t\t}\n\t\t\t\toutMap[mk] = slOut\n", idx, velGo, eiid)
				} else {
					p("\t\t\t\toutMap[mk] = append([]%s(nil), st.f_%d_vals[mk]...)\n", velGo, idx)
				}
			} else {
				p("\t\t\t\toutMap[mk] = st.f_%d_vals[mk]\n", idx)
			}
			p("\t\t\t}\n\t\t\tout.%s = outMap\n\t\t}\n", f.GoName)
		}

		p("\t\tif st.f_%d_set {\n", idx)
		p("\t\t\tif s, ok := any(&out.%s).(interface{ SanitizeConfig() error }); ok {\n", f.GoName)
		p("\t\t\t\tif err := s.SanitizeConfig(); err != nil {\n\t\t\t\t\treturn out, rt.errAt(%sStageValidate, fPath, %sSpan{}, %t, err)\n\t\t\t\t}\n\t\t\t}\n", sp.rt(), sp.rt(), f.Sensitive)
		p("\t\t\tif v, ok := any(&out.%s).(interface{ ValidateConfig() error }); ok {\n", f.GoName)
		p("\t\t\t\tif err := v.ValidateConfig(); err != nil {\n\t\t\t\t\treturn out, rt.errAt(%sStageValidate, fPath, %sSpan{}, %t, err)\n\t\t\t\t}\n\t\t\t}\n", sp.rt(), sp.rt(), f.Sensitive)
		p("\t\t}\n")
		p("\t}\n")
	}

	p("\tif s, ok := any(&out).(interface{ SanitizeConfig() error }); ok {\n")
	p("\t\tif err := s.SanitizeConfig(); err != nil {\n\t\t\treturn out, rt.errAt(%sStageValidate, pathPrefix, %sSpan{}, false, err)\n\t\t}\n\t}\n", sp.rt(), sp.rt())
	p("\tif v, ok := any(&out).(interface{ ValidateConfig() error }); ok {\n")
	p("\t\tif err := v.ValidateConfig(); err != nil {\n\t\t\treturn out, rt.errAt(%sStageValidate, pathPrefix, %sSpan{}, false, err)\n\t\t}\n\t}\n", sp.rt(), sp.rt())
	p("\treturn out, nil\n}\n\n")
}

func (sp *schemaParserGen) emitInterfaceEngines(b *bytes.Buffer) {
	mg := sp.mg
	p := func(fStr string, a ...any) { fmt.Fprintf(b, fStr, a...) }
	for _, tm := range mg.ifaceOrder {
		iid := mg.ifaceIDs[tm]
		ifaceGo := mg.resolveTypeExpr(tm.GoType, tm.ImportPath)

		// applyPathIface_<IID>
		p("func applyPathIface_%s(rt *schemaComposeCtx, ist *schemaIfaceState_%s, qual string, segs []%sPathSegment, ent %sEntry, pathPrefix, layer string, allowCreate, starredLeaf bool) error {\n",
			iid, iid, sp.rt(), sp.rt())
		p("\t_ = starredLeaf\n")
		p("\tif len(segs) == 0 {\n\t\treturn nil\n\t}\n")
		p("\tsp := ent.Span\n")
		p("\tif ist.set && ist.qual != \"\" {\n")
		p("\t\tif qual == \"\" {\n\t\t\treturn rt.errAt(%sStageCompose, pathPrefix, sp, false, fmt.Errorf(\"nested access on interface %%q requires explicit concrete type qualifier %%s:\", pathPrefix, ist.qual))\n\t\t}\n", sp.rt())
		p("\t\tif qual != ist.qual {\n\t\t\treturn rt.errAt(%sStageCompose, pathPrefix, sp, false, fmt.Errorf(\"cannot refine existing %%s implementation at %%q with incompatible type %%q\", ist.qual, pathPrefix, qual))\n\t\t}\n", sp.rt())
		p("\t} else {\n")
		p("\t\tif !allowCreate {\n\t\t\tif starredLeaf {\n\t\t\t\treturn nil\n\t\t\t}\n\t\t\treturn rt.errAt(%sStageCompose, pathPrefix, sp, false, fmt.Errorf(\"target interface %%q does not exist\", pathPrefix))\n\t\t}\n", sp.rt())
		p("\t\tif qual == \"\" {\n\t\t\treturn rt.errAt(%sStageCompose, pathPrefix, sp, false, fmt.Errorf(\"interface %%q requires an explicit concrete type qualifier (e.g. Type:field)\", pathPrefix))\n\t\t}\n", sp.rt())
		p("\t\tist.qual = qual\n\t\tist.set = true\n\t}\n")
		p("\tswitch ist.qual {\n")
		for idx, impl := range tm.Implementations {
			csid := mg.structIDs[impl.Type]
			p("\tcase %q:\n", impl.Name)
			p("\t\tif ist.c_%d == nil {\n\t\t\tist.c_%d = newState_%s()\n\t\t}\n", idx, idx, csid)
			p("\t\tist.c_%d.set = true\n", idx)
			p("\t\treturn applyPath_%s(rt, ist.c_%d, segs, ent, pathPrefix, layer, true)\n", csid, idx)
		}
		p("\tdefault:\n\t\treturn rt.errAt(%sStageCompose, pathPrefix, sp, false, fmt.Errorf(\"unknown concrete implementation %%q for interface %%q\", ist.qual, %q))\n\t}\n}\n\n",
			sp.rt(), tm.GoType)

		// applySectionIface_<IID>
		p("func applySectionIface_%s(rt *schemaComposeCtx, ist *schemaIfaceState_%s, sec *%sSection, pathPrefix, layer string) error {\n",
			iid, iid, sp.rt())
		p("\tif sec.Mutation == %sMutationDelete {\n\t\tif !ist.set {\n\t\t\treturn rt.errAt(%sStageCompose, pathPrefix, sec.Span, false, fmt.Errorf(\"cannot delete absent interface %%q\", pathPrefix))\n\t\t}\n", sp.rt(), sp.rt())
		p("\t\t*ist = schemaIfaceState_%s{}\n\t\trt.clearPrefix(pathPrefix)\n\t\trt.record(pathPrefix, layer, sec.Span, true)\n\t\treturn nil\n\t}\n", iid)
		p("\tif sec.Mutation == %sMutationDeleteAll {\n\t\tif ist.set {\n\t\t\t*ist = schemaIfaceState_%s{}\n\t\t\trt.clearPrefix(pathPrefix)\n\t\t\trt.record(pathPrefix, layer, sec.Span, true)\n\t\t}\n\t\treturn nil\n\t}\n", sp.rt(), iid)
		p("\tisReplace := sec.Mutation == %sMutationReplace || sec.Mutation == %sMutationReplaceAll || sec.Mutation == %sMutationUpsertReplace\n", sp.rt(), sp.rt(), sp.rt())
		p("\tif isReplace {\n")
		p("\t\tif sec.Mutation == %sMutationReplace && !ist.set {\n\t\t\treturn rt.errAt(%sStageCompose, pathPrefix, sec.Span, false, fmt.Errorf(\"replacement target %%q does not exist\", pathPrefix))\n\t\t}\n", sp.rt(), sp.rt())
		p("\t\tif sec.Mutation == %sMutationReplaceAll && !ist.set {\n\t\t\treturn nil\n\t\t}\n", sp.rt())
		p("\t\toverwrote := ist.set\n\t\tif sec.TypeQualifier == \"\" {\n\t\t\treturn rt.errAt(%sStageCompose, pathPrefix, sec.Span, false, fmt.Errorf(\"interface %%q requires an explicit concrete type qualifier\", pathPrefix))\n\t\t}\n", sp.rt())
		p("\t\t*ist = schemaIfaceState_%s{}\n\t\trt.clearPrefix(pathPrefix)\n\t\trt.record(pathPrefix, layer, sec.Span, overwrote)\n", iid)
		p("\t\tist.qual = sec.TypeQualifier\n\t\tist.set = true\n")
		p("\t} else {\n")
		p("\t\tif !ist.set {\n")
		p("\t\t\tif sec.Mutation == %sMutationMutate {\n\t\t\t\treturn rt.errAt(%sStageCompose, pathPrefix, sec.Span, false, fmt.Errorf(\"modification target %%q does not exist\", pathPrefix))\n\t\t\t}\n", sp.rt(), sp.rt())
		p("\t\t\tif sec.Mutation == %sMutationMutateAll {\n\t\t\t\treturn nil\n\t\t\t}\n", sp.rt())
		p("\t\t\tif sec.TypeQualifier == \"\" {\n\t\t\t\treturn rt.errAt(%sStageCompose, pathPrefix, sec.Span, false, fmt.Errorf(\"interface %%q requires an explicit concrete type qualifier\", pathPrefix))\n\t\t\t}\n", sp.rt())
		p("\t\t\tist.qual = sec.TypeQualifier\n\t\t\tist.set = true\n\t\t\trt.record(pathPrefix, layer, sec.Span, false)\n")
		p("\t\t} else {\n")
		p("\t\t\tif sec.TypeQualifier == \"\" {\n\t\t\t\treturn rt.errAt(%sStageCompose, pathPrefix, sec.Span, false, fmt.Errorf(\"nested access/modification on interface %%q requires explicit concrete type qualifier %%s:\", pathPrefix, ist.qual))\n\t\t\t}\n", sp.rt())
		p("\t\t\tif sec.TypeQualifier != ist.qual {\n\t\t\t\treturn rt.errAt(%sStageCompose, pathPrefix, sec.Span, false, fmt.Errorf(\"cannot refine existing %%s implementation at %%q with incompatible type %%q\", ist.qual, pathPrefix, sec.TypeQualifier))\n\t\t\t}\n", sp.rt())
		p("\t\t}\n\t}\n")
		p("\tswitch ist.qual {\n")
		for idx, impl := range tm.Implementations {
			csid := mg.structIDs[impl.Type]
			p("\tcase %q:\n", impl.Name)
			p("\t\tif ist.c_%d == nil {\n\t\t\tist.c_%d = newState_%s()\n\t\t}\n", idx, idx, csid)
			p("\t\tist.c_%d.set = true\n", idx)
			p("\t\tfor _, ch := range sec.Items {\n\t\t\tif err := applyItem_%s(rt, ist.c_%d, ch, pathPrefix, layer, true); err != nil {\n\t\t\t\treturn err\n\t\t\t}\n\t\t}\n\t\treturn nil\n", csid, idx)
		}
		p("\tdefault:\n\t\t*ist = schemaIfaceState_%s{}\n\t\treturn rt.errAt(%sStageCompose, pathPrefix, sec.Span, false, fmt.Errorf(\"unknown concrete implementation %%q for interface %%q\", sec.TypeQualifier, %q))\n\t}\n}\n\n",
			iid, sp.rt(), tm.GoType)

		// evalPredicatesIface_<IID> & evalFieldPredIface_<IID>
		p("func evalPredicatesIface_%s(rt *schemaComposeCtx, ist *schemaIfaceState_%s, preds []%sPredicate, path string, sp %sSpan) (bool, error) {\n",
			iid, iid, sp.rt(), sp.rt())
		p("\tif ist == nil || !ist.set {\n\t\treturn false, nil\n\t}\n")
		p("\tswitch ist.qual {\n")
		for idx, impl := range tm.Implementations {
			csid := mg.structIDs[impl.Type]
			p("\tcase %q:\n\t\treturn evalPredicates_%s(rt, ist.c_%d, preds, path, sp)\n", impl.Name, csid, idx)
		}
		p("\tdefault:\n\t\treturn false, nil\n\t}\n}\n\n")

		p("func evalFieldPredIface_%s(rt *schemaComposeCtx, ist *schemaIfaceState_%s, steps []%sPredicateStep, want %sExpr, path string, sp %sSpan) (bool, error) {\n",
			iid, iid, sp.rt(), sp.rt(), sp.rt())
		p("\tif ist == nil || !ist.set {\n\t\treturn false, nil\n\t}\n")
		p("\tswitch ist.qual {\n")
		for idx, impl := range tm.Implementations {
			csid := mg.structIDs[impl.Type]
			p("\tcase %q:\n\t\treturn evalFieldPred_%s(rt, ist.c_%d, steps, want, path, sp)\n", impl.Name, csid, idx)
		}
		p("\tdefault:\n\t\treturn false, nil\n\t}\n}\n\n")

		// schemaPathPresentIface_<IID>
		p("func schemaPathPresentIface_%s(ist *schemaIfaceState_%s, parts []string) bool {\n", iid, iid)
		p("\tif ist == nil || !ist.set {\n\t\treturn false\n\t}\n")
		p("\tif len(parts) == 0 {\n\t\treturn true\n\t}\n")
		p("\tswitch ist.qual {\n")
		for idx, impl := range tm.Implementations {
			csid := mg.structIDs[impl.Type]
			p("\tcase %q:\n\t\treturn schemaPathPresent_%s(ist.c_%d, parts)\n", impl.Name, csid, idx)
		}
		p("\tdefault:\n\t\treturn false\n\t}\n}\n\n")

		// finalizeIface_<IID>
		p("func finalizeIface_%s(rt *schemaComposeCtx, ist *schemaIfaceState_%s, pathPrefix string) (%s, error) {\n", iid, iid, ifaceGo)
		p("\tif ist == nil || !ist.set {\n\t\treturn nil, nil\n\t}\n")
		p("\tswitch ist.qual {\n")
		for idx, impl := range tm.Implementations {
			csid := mg.structIDs[impl.Type]
			p("\tcase %q:\n", impl.Name)
			p("\t\tv, err := finalize_%s(rt, ist.c_%d, pathPrefix)\n\t\tif err != nil {\n\t\t\treturn nil, err\n\t\t}\n", csid, idx)
			if strings.HasPrefix(impl.GoType, "*") {
				p("\t\treturn &v, nil\n")
			} else {
				p("\t\treturn v, nil\n")
			}
		}
		p("\tdefault:\n\t\treturn nil, rt.errAt(%sStageValidate, pathPrefix, %sSpan{}, false, fmt.Errorf(\"unknown implementation %%q\", ist.qual))\n\t}\n}\n\n", sp.rt(), sp.rt())
	}
}

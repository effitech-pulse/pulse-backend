package spreadsheet

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

func TestWorkWorkbookBudgetsAndThreats(t *testing.T) {
	raw := workTestExport(t, "archive_facts", []domain.WorkRecord{workTestRecord()})
	for name, edit := range map[string]func(map[string][]byte){
		"formula": func(p map[string][]byte) {
			p["xl/worksheets/sheet2.xml"] = bytes.Replace(p["xl/worksheets/sheet2.xml"], []byte("</sheetData>"), []byte(`<row r="3"><c r="A3"><f>1+1</f><v>2</v></c></row></sheetData>`), 1)
		},
		"hidden": func(p map[string][]byte) {
			p["xl/worksheets/sheet2.xml"] = bytes.Replace(p["xl/worksheets/sheet2.xml"], []byte("<sheetData>"), []byte(`<cols><col min="1" max="1" hidden="true"/></cols><sheetData>`), 1)
		},
		"merged": func(p map[string][]byte) {
			p["xl/worksheets/sheet2.xml"] = bytes.Replace(p["xl/worksheets/sheet2.xml"], []byte("</worksheet>"), []byte(`<mergeCells><mergeCell ref="A2:B2"/></mergeCells></worksheet>`), 1)
		},
		"external": func(p map[string][]byte) {
			p["xl/_rels/workbook.xml.rels"] = bytes.Replace(p["xl/_rels/workbook.xml.rels"], []byte("</Relationships>"), []byte(`<Relationship Id="evil" Target="https://example.invalid/" TargetMode="External"/></Relationships>`), 1)
		},
		"macro": func(p map[string][]byte) { p["xl/vbaProject.bin"] = []byte("x") }, "traversal": func(p map[string][]byte) { p["../evil.xml"] = []byte("x") },
		"expanded": func(p map[string][]byte) { p["extra.txt"] = []byte(strings.Repeat("x", passportMaxExpanded)) },
		"entries": func(p map[string][]byte) {
			for i := 0; i < 65; i++ {
				p[fmt.Sprintf("extra%d.txt", i)] = []byte("x")
			}
		},
		"cells": func(p map[string][]byte) {
			var b strings.Builder
			b.WriteString(`<row r="400">`)
			for i := 0; i < workMaxCells; i++ {
				fmt.Fprintf(&b, `<c r="A400" t="inlineStr"><is><t>x</t></is></c>`)
			}
			b.WriteString(`</row></sheetData>`)
			p["xl/worksheets/sheet2.xml"] = bytes.Replace(p["xl/worksheets/sheet2.xml"], []byte("</sheetData>"), []byte(b.String()), 1)
		},
	} {
		t.Run(name, func(t *testing.T) {
			_, e := (WorkCodec{}).Decode(context.Background(), bytes.NewReader(passportRewriteZIP(t, raw, edit)))
			if e == nil {
				t.Fatal("unsafe workbook accepted")
			}
		})
	}
}

package spreadsheet

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"testing"

	"github.com/xuri/excelize/v2"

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
			for row := 400; row < 403; row++ {
				fmt.Fprintf(&b, `<row r="%d">`, row)
				for col := 1; col <= 10000; col++ {
					name, _ := excelize.CoordinatesToCellName(col, row)
					fmt.Fprintf(&b, `<c r="%s" t="inlineStr"><is><t>x</t></is></c>`, name)
				}
				b.WriteString(`</row>`)
			}
			b.WriteString(`</sheetData>`)

			p["xl/worksheets/sheet2.xml"] = bytes.Replace(p["xl/worksheets/sheet2.xml"], []byte("</sheetData>"), []byte(b.String()), 1)
		},
	} {
		t.Run(name, func(t *testing.T) {
			_, e := (WorkCodec{}).Decode(context.Background(), bytes.NewReader(passportRewriteZIP(t, raw, edit)))
			if e == nil {
				t.Fatal("unsafe workbook accepted")
			}
			if name == "cells" {
				var pe *domain.PassportError
				if !errors.As(e, &pe) || pe.Code != "file_limit_exceeded" {
					t.Fatal("cell cap was not exercised", e)
				}
			}
		})
	}
}

func TestWorkUppercaseWorksheetFormulaRejected(t *testing.T) {
	raw := workTestExport(t, "archive_facts", []domain.WorkRecord{workTestRecord()})
	for _, formula := range []string{`<f>1+1</f><v>2</v>`, `<f t="shared" si="0"/><v>2</v>`} {
		candidate := passportRewriteZIP(t, raw, func(parts map[string][]byte) {
			old := "xl/worksheets/sheet2.xml"
			renamed := "xl/worksheets/sheet2.XML"
			sheet := regexp.MustCompile(`<c r="M2"[^>]*>.*?</c>`).ReplaceAll(parts[old], []byte(`<c r="M2">`+formula+`</c>`))
			parts[renamed] = sheet
			delete(parts, old)
			for _, name := range []string{"xl/_rels/workbook.xml.rels", "[Content_Types].xml"} {
				parts[name] = bytes.ReplaceAll(parts[name], []byte("sheet2.xml"), []byte("sheet2.XML"))
			}
		})
		_, e := (WorkCodec{}).Decode(context.Background(), bytes.NewReader(candidate))
		if e == nil {
			t.Fatal("renamed uppercase worksheet formula accepted")
		}
		var pe *domain.PassportError
		if !errors.As(e, &pe) || pe.Code != "formula_forbidden" {
			t.Fatal("formula guard not exercised", e)
		}
	}
}

func TestWorkNoncanonicalWorksheetPartRejected(t *testing.T) {
	raw := workTestExport(t, "archive_facts", []domain.WorkRecord{workTestRecord()})
	for _, body := range []string{`<f>1+1</f><v>2</v>`, `<v>2</v>`} {
		candidate := passportRewriteZIP(t, raw, func(parts map[string][]byte) {
			old := "xl/worksheets/sheet2.xml"
			parts["xl/worksheets/sheet2.part"] = regexp.MustCompile(`<c r="M2"[^>]*>.*?</c>`).ReplaceAll(parts[old], []byte(`<c r="M2">`+body+`</c>`))
			delete(parts, old)
			for _, name := range []string{"xl/_rels/workbook.xml.rels", "[Content_Types].xml"} {
				parts[name] = bytes.ReplaceAll(parts[name], []byte("sheet2.xml"), []byte("sheet2.part"))
			}
		})
		if _, e := (WorkCodec{}).Decode(context.Background(), bytes.NewReader(candidate)); e == nil {
			t.Fatal("noncanonical actual XML part accepted")
		}
	}
}

package spreadsheet

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/xuri/excelize/v2"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

// TableExportEncoder формирует экранный отчёт без чтения БД и разбора JSX.
type TableExportEncoder struct{}

func invalidExport() error { return domain.NewError(domain.Invalid, "invalid_table_export") }

func validateExportDocument(ctx context.Context, doc domain.ExportDocument) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(doc.Rows) > domain.MaxTableExportRows {
		return &domain.ExportLimitError{Reason: "rows"}
	}
	if len(doc.Columns) == 0 || len(doc.Columns) > domain.MaxTableExportColumns {
		return invalidExport()
	}
	seen := make(map[string]bool, len(doc.Columns))
	payload := 0
	checkText := func(s string) error {
		if !utf8.ValidString(s) {
			return invalidExport()
		}
		units := 0
		for _, r := range s {
			units++
			if r > 0xffff {
				units++
			}
			if units > domain.MaxTableExportCellUnits {
				return &domain.ExportLimitError{Reason: "cells"}
			}
		}
		payload += len(s)
		if payload > domain.MaxTableExportPayload {
			return &domain.ExportLimitError{Reason: "bytes"}
		}
		return nil
	}
	for _, col := range doc.Columns {
		if col.Key == "" || seen[col.Key] || col.Header == "" {
			return invalidExport()
		}
		seen[col.Key] = true
		switch col.Kind {
		case "text", "number", "boolean", "int64", "date", "datetime":
		default:
			return invalidExport()
		}
		if err := checkText(col.Header); err != nil {
			return err
		}
	}
	for _, row := range doc.Rows {
		if err := ctx.Err(); err != nil {
			return err
		}
		if len(row) != len(doc.Columns) {
			return invalidExport()
		}
		for i, cell := range row {
			branches := 0
			if cell.Text != nil {
				branches++
			}
			if cell.Number != nil {
				branches++
			}
			if cell.Boolean != nil {
				branches++
			}
			if branches == 0 {
				continue
			}
			if branches != 1 {
				return invalidExport()
			}
			switch doc.Columns[i].Kind {
			case "number":
				if cell.Number == nil || math.IsNaN(*cell.Number) || math.IsInf(*cell.Number, 0) {
					return invalidExport()
				}
				payload += 8
			case "boolean":
				if cell.Boolean == nil {
					return invalidExport()
				}
				payload++
			default:
				if cell.Text == nil {
					return invalidExport()
				}
				if doc.Columns[i].Kind == "int64" {
					n, err := strconv.ParseInt(*cell.Text, 10, 64)
					if err != nil || strconv.FormatInt(n, 10) != *cell.Text {
						return invalidExport()
					}
				}
				if err := checkText(*cell.Text); err != nil {
					return err
				}
			}
			if payload > domain.MaxTableExportPayload {
				return &domain.ExportLimitError{Reason: "bytes"}
			}
		}
	}
	return nil
}

func exportBoolean(value bool) string {
	if value {
		return "Да"
	}
	return "Нет"
}
func safeExportCSVText(value string) string {
	first := strings.TrimLeftFunc(value, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) })
	if strings.HasPrefix(value, "\t") || strings.HasPrefix(value, "\r") || strings.HasPrefix(value, "\n") || len(first) > 0 && strings.ContainsRune("=+-@", rune(first[0])) {
		return "'" + value
	}
	return value
}

func (TableExportEncoder) EncodeTableExport(ctx context.Context, doc domain.ExportDocument, format domain.ExportFormat) (domain.TableExportFile, error) {
	if format != "csv" && format != "xlsx" {
		return domain.TableExportFile{}, invalidExport()
	}
	if err := validateExportDocument(ctx, doc); err != nil {
		return domain.TableExportFile{}, err
	}
	if len(doc.Rows) == 0 {
		return domain.TableExportFile{Empty: true}, nil
	}
	data, err := encodeTableExportBytes(ctx, doc, string(format))
	if err != nil {
		return domain.TableExportFile{}, err
	}
	mime := "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"
	if format == "csv" {
		mime = "text/csv; charset=utf-8"
	}
	name := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' {
			return r
		}
		return '_'
	}, doc.Metadata.ReportKey)
	if name == "" {
		name = "report"
	}
	name += "_" + doc.Metadata.GeneratedAt.Format("2006-01-02_15-04-05")
	if doc.Metadata.RunID != nil {
		name += "_run-" + strconv.FormatInt(*doc.Metadata.RunID, 10)
	}
	return domain.TableExportFile{Body: data, MIME: mime, Filename: name + "." + string(format)}, nil
}

func encodeTableExportBytes(ctx context.Context, doc domain.ExportDocument, format string) ([]byte, error) {
	if format != "csv" && format != "xlsx" {
		return nil, invalidExport()
	}
	if err := validateExportDocument(ctx, doc); err != nil {
		return nil, err
	}
	var data []byte
	var err error
	if format == "csv" {
		data, err = encodeTableCSV(ctx, doc)
	} else {
		data, err = encodeTableXLSX(ctx, doc)
	}
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(data) > domain.MaxTableExportBytes {
		return nil, &domain.ExportLimitError{Reason: "bytes"}
	}
	return data, nil
}

func encodeTableCSV(ctx context.Context, doc domain.ExportDocument) ([]byte, error) {
	var out bytes.Buffer
	out.WriteString("\uFEFF")
	w := csv.NewWriter(&out)
	w.Comma = ';'
	w.UseCRLF = true
	headers := make([]string, len(doc.Columns))
	for i, col := range doc.Columns {
		headers[i] = safeExportCSVText(col.Header)
	}
	if err := w.Write(headers); err != nil {
		return nil, err
	}
	for _, row := range doc.Rows {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		values := make([]string, len(row))
		for i, cell := range row {
			switch {
			case cell.Text != nil:
				if doc.Columns[i].Kind == "int64" {
					values[i] = *cell.Text
				} else {
					values[i] = safeExportCSVText(*cell.Text)
				}
			case cell.Number != nil:
				values[i] = strings.ReplaceAll(strconv.FormatFloat(*cell.Number, 'f', -1, 64), ".", ",")
			case cell.Boolean != nil:
				values[i] = exportBoolean(*cell.Boolean)
			}
		}
		if err := w.Write(values); err != nil {
			return nil, err
		}
		w.Flush()
		if err := w.Error(); err != nil {
			return nil, err
		}
		if out.Len() > domain.MaxTableExportBytes {
			return nil, &domain.ExportLimitError{Reason: "bytes"}
		}
	}
	w.Flush()
	if err := w.Error(); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

func encodeTableXLSX(ctx context.Context, doc domain.ExportDocument) ([]byte, error) {
	book := excelize.NewFile()
	defer book.Close()
	if err := book.SetSheetName("Sheet1", "Данные"); err != nil {
		return nil, err
	}
	writer, err := book.NewStreamWriter("Данные")
	if err != nil {
		return nil, err
	}
	headers := make([]any, len(doc.Columns))
	for i, col := range doc.Columns {
		headers[i] = col.Header
	}
	if err = writer.SetRow("A1", headers); err != nil {
		return nil, err
	}
	for i, row := range doc.Rows {
		if err = ctx.Err(); err != nil {
			return nil, err
		}
		values := make([]any, len(row))
		for j, cell := range row {
			switch {
			case cell.Text != nil:
				values[j] = *cell.Text
			case cell.Number != nil:
				values[j] = *cell.Number
			case cell.Boolean != nil:
				values[j] = exportBoolean(*cell.Boolean)
			}
		}
		if err = writer.SetRow(fmt.Sprintf("A%d", i+2), values); err != nil {
			return nil, err
		}
	}
	if err = writer.Flush(); err != nil {
		return nil, err
	}
	if _, err = book.NewSheet("Параметры"); err != nil {
		return nil, err
	}
	query, err := json.Marshal(doc.Metadata.Query)
	if err != nil {
		return nil, err
	}
	meta := [][]any{{"Параметр", "Значение"}, {"Отчёт", doc.Metadata.ReportKey}, {"Представление", doc.Metadata.View}, {"Версия схемы", doc.Metadata.SchemaVersion}, {"Сформировано", doc.Metadata.GeneratedAt.Format(time.RFC3339Nano)}, {"Строк", len(doc.Rows)}, {"Условия", string(query)}}
	addID := func(label string, value *int64) {
		if value != nil {
			meta = append(meta, []any{label, strconv.FormatInt(*value, 10)})
		}
	}
	addID("Расчёт", doc.Metadata.RunID)
	addID("Ревизия доступа", doc.Metadata.GraphRevision)
	addID("Скважина", doc.Metadata.Context.WellID)
	addID("Запись работы", doc.Metadata.Context.RecordID)
	if doc.Metadata.AsOf != nil {
		meta = append(meta, []any{"Дата снимка", doc.Metadata.AsOf.Format(time.RFC3339Nano)})
	}
	if doc.Metadata.MLCapturedAt != nil {
		meta = append(meta, []any{"Снимок ML получен", doc.Metadata.MLCapturedAt.Format(time.RFC3339Nano)})
	}
	if doc.Metadata.PGCapturedAt != nil {
		meta = append(meta, []any{"Снимок реестра получен", doc.Metadata.PGCapturedAt.Format(time.RFC3339Nano)})
	}
	if doc.Metadata.Context.Start != nil {
		meta = append(meta, []any{"Начало периода", doc.Metadata.Context.Start.Format(time.RFC3339Nano)})
	}
	if doc.Metadata.Context.End != nil {
		meta = append(meta, []any{"Конец периода", doc.Metadata.Context.End.Format(time.RFC3339Nano)})
	}
	if doc.Metadata.Context.Archive != "" {
		meta = append(meta, []any{"Архив", doc.Metadata.Context.Archive})
	}
	if len(doc.Metadata.Context.Channels) > 0 {
		meta = append(meta, []any{"Каналы", strings.Join(doc.Metadata.Context.Channels, ", ")})
	}
	for i, row := range meta {
		if err = ctx.Err(); err != nil {
			return nil, err
		}
		if err = book.SetSheetRow("Параметры", fmt.Sprintf("A%d", i+1), &row); err != nil {
			return nil, err
		}
	}
	buffer, err := book.WriteToBuffer()
	if err != nil {
		return nil, err
	}
	return buffer.Bytes(), nil
}

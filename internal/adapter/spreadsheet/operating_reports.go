package spreadsheet

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strconv"

	"github.com/xuri/excelize/v2"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

type OperatingReportEncoder struct{}

func (OperatingReportEncoder) EncodeOperatingReport(ctx context.Context, w io.Writer, document domain.OperatingReportExport) error {
	if e := ctx.Err(); e != nil {
		return e
	}
	f := excelize.NewFile()
	defer f.Close()
	if e := f.SetSheetName("Sheet1", "Сводка"); e != nil {
		return e
	}
	if _, e := f.NewSheet("Скважины"); e != nil {
		return e
	}
	set := func(sheet string, row int, values []string) error {
		for n, v := range values {
			cell, _ := excelize.CoordinatesToCellName(n+1, row)
			if e := f.SetCellStr(sheet, cell, v); e != nil {
				return e
			}
		}
		return ctx.Err()
	}
	query, _ := json.Marshal(document.Report.NormalizedQuery)
	meta := [][2]string{{"Схема", document.Report.SchemaVersion}, {"View ID", document.Report.ViewID}, {"Режим", document.Report.NormalizedQuery.Mode}, {"Часовой пояс", "Europe/Moscow"}, {"Основание", "Текущая доступная выборка и текущая оргструктура для всего периода"}, {"Basis", document.Report.Basis}, {"Запрос", string(query)}, {"Срез прочитан", operatingExcelTime(document.Report.CapturedAt)}, {"Проверено", operatingExcelTime(document.RevalidatedAt)}, {"Сформировано", operatingExcelTime(document.GeneratedAt)}}
	if q := document.Report.NormalizedQuery; q.AsOf != nil {
		meta = append(meta, [2]string{"На момент", operatingExcelTime(*q.AsOf)})
	} else {
		if q.From != nil {
			meta = append(meta, [2]string{"С", operatingExcelTime(*q.From)})
		}
		if q.To != nil {
			meta = append(meta, [2]string{"До (не включая)", operatingExcelTime(*q.To)})
		}
	}
	row := 1
	for _, pair := range meta {
		if e := set("Сводка", row, pair[:]); e != nil {
			return e
		}
		row++
	}
	row++
	headers := []string{"Группа", "Скважин", "Работает", "Ремонт", "Простой", "Неизвестно", "Работа, ч", "Ремонт, ч", "Простой, ч", "Неизвестно, ч", "Работа, %", "Ремонт, %", "Простой, %", "Неизвестно, %", "Покрытие, %"}
	if e := set("Сводка", row, headers); e != nil {
		return e
	}
	row++
	summary := func(name string, s domain.OperatingSummary) error {
		values := []string{name, strconv.FormatInt(s.WellCount, 10)}
		for _, state := range domain.OperatingStates {
			values = append(values, strconv.FormatInt(s.StateCounts[state], 10))
		}
		values = append(values, operatingExcelMetrics(s.Period)...)
		if e := set("Сводка", row, values); e != nil {
			return e
		}
		if s.Period != nil {
			if e := operatingExcelNumbers(f, "Сводка", row, 7, values[6:]); e != nil {
				return e
			}
		}
		row++
		return nil
	}
	if e := summary("Всего", document.Report.Totals); e != nil {
		return e
	}
	for _, g := range document.Report.Groups {
		if e := summary("НГДУ: "+operatingExcelReference(g.NGDU), g.Summary); e != nil {
			return e
		}
		for _, d := range g.Departments {
			if e := summary("ЦДНГ: "+operatingExcelReference(d.Department), d.Summary); e != nil {
				return e
			}
		}
	}
	headers = []string{"Pulse ID", "Номер", "НГДУ", "ЦДНГ", "Архив", "Активна", "Состояние", "Основание", "Начало утверждения", "Конец утверждения", "Подтверждено", "Timeline revision", "Причина"}
	period := document.Report.NormalizedQuery.Mode == "period"
	if period {
		headers = append(headers, "Работа, ч", "Ремонт, ч", "Простой, ч", "Неизвестно, ч", "Работа, %", "Ремонт, %", "Простой, %", "Неизвестно, %", "Покрытие, %")
	}
	workAllowed := false
	for _, r := range document.Report.Items {
		if !r.StateBasis.WorkRefRedacted {
			workAllowed = true
			break
		}
	}
	if workAllowed {
		headers = append(headers, "Работа ID")
	}
	for _, field := range document.Report.SourceColumns {
		label := field.Name + " [" + field.SourceID + "]"
		if field.Unit != "" {
			label += " (" + field.Unit + ")"
		}
		headers = append(headers, label, label+": статус", label+": время", label+": действует с", label+": действует до", label+": причина")
	}
	if e := set("Скважины", 1, headers); e != nil {
		return e
	}
	for n, r := range document.Report.Items {
		number := ""
		if r.WellNumber != nil {
			number = *r.WellNumber
		}
		archived := ""
		if r.ArchivedAt != nil {
			archived = operatingExcelTime(*r.ArchivedAt)
		}
		basis := "Нет подтверждённой записи"
		if r.StateBasis.Kind == "interval" {
			basis = "Ручное подтверждение"
			if r.StateBasis.EffectiveTo == nil {
				basis += "; продолжается"
			}
		}
		from, to, confirmed := "", "", ""
		if r.StateBasis.EffectiveFrom != nil {
			from = operatingExcelTime(*r.StateBasis.EffectiveFrom)
		}
		if r.StateBasis.EffectiveTo != nil {
			to = operatingExcelTime(*r.StateBasis.EffectiveTo)
		}
		if r.StateBasis.LastConfirmedAt != nil {
			confirmed = operatingExcelTime(*r.StateBasis.LastConfirmedAt)
		}
		values := []string{strconv.FormatInt(int64(r.WellID), 10), number, operatingExcelReference(r.NGDU), operatingExcelReference(r.Department), archived, strconv.FormatBool(r.Active), string(r.State), basis, from, to, confirmed, strconv.FormatInt(int64(r.TimelineRevision), 10), r.StateBasis.Reason}
		if period {
			values = append(values, operatingExcelMetrics(r.Period)...)
		}
		if workAllowed {
			ref := ""
			if !r.StateBasis.WorkRefRedacted && r.StateBasis.WorkRef != nil && *r.StateBasis.WorkRef != nil {
				ref = strconv.FormatInt(int64(**r.StateBasis.WorkRef), 10)
			}
			values = append(values, ref)
		}
		for _, field := range document.Report.SourceColumns {
			v := r.SourceValues[field.FieldID]
			text := ""
			if v.Status == "present" && len(v.Value) > 0 && string(v.Value) != "null" {
				if field.Type == "string" || field.Type == "datetime" {
					_ = json.Unmarshal(v.Value, &text)
				} else {
					text = string(v.Value)
				}
			}
			at, from, to := "", "", ""
			if v.ObservedAt != nil {
				at = operatingExcelTime(*v.ObservedAt)
			}
			if v.ValidFrom != nil {
				from = operatingExcelTime(*v.ValidFrom)
			}
			if v.ValidTo != nil {
				to = operatingExcelTime(*v.ValidTo)
			}
			values = append(values, text, v.Status, at, from, to, v.Reason)
		}
		if e := set("Скважины", n+2, values); e != nil {
			return e
		}
		sourceStart := len(values) - len(document.Report.SourceColumns)*6
		for index, field := range document.Report.SourceColumns {
			v := r.SourceValues[field.FieldID]
			if v.Status != "present" || len(v.Value) == 0 || string(v.Value) == "null" {
				continue
			}
			cell, _ := excelize.CoordinatesToCellName(sourceStart+index*6+1, n+2)
			if field.Type == "number" {
				var number float64
				if json.Unmarshal(v.Value, &number) != nil {
					return fmt.Errorf("invalid source numeric value")
				}
				if e := f.SetCellFloat("Скважины", cell, number, -1, 64); e != nil {
					return e
				}
			} else if field.Type == "boolean" {
				var value bool
				if json.Unmarshal(v.Value, &value) != nil {
					return fmt.Errorf("invalid source boolean value")
				}
				if e := f.SetCellBool("Скважины", cell, value); e != nil {
					return e
				}
			}
		}
		if period {
			if e := operatingExcelNumbers(f, "Скважины", n+2, 14, values[13:22]); e != nil {
				return e
			}
		}
	}
	if e := ctx.Err(); e != nil {
		return e
	}
	return f.Write(w)
}
func operatingExcelTime(t domain.OperatingTime) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format("2006-01-02T15:04:05.000000Z")
}
func operatingExcelReference(r *domain.OperatingReference) string {
	if r == nil {
		return "Не указано"
	}
	return r.Name
}
func operatingExcelMetrics(m *domain.OperatingMetrics) []string {
	out := []string{}
	if m == nil {
		return []string{"", "", "", "", "", "", "", "", ""}
	}
	for _, s := range domain.OperatingStates {
		out = append(out, m.Hours[s])
	}
	for _, s := range domain.OperatingStates {
		v := ""
		if m.Percent[s] != nil {
			v = *m.Percent[s]
		}
		out = append(out, v)
	}
	v := ""
	if m.CoveragePercent != nil {
		v = *m.CoveragePercent
	}
	return append(out, v)
}
func operatingExcelNumbers(f *excelize.File, sheet string, row, start int, values []string) error {
	style, e := f.NewStyle(&excelize.Style{CustomNumFmt: func() *string { s := "0.00"; return &s }()})
	if e != nil {
		return e
	}
	for n, v := range values {
		if v == "" {
			continue
		}
		number, e := strconv.ParseFloat(v, 64)
		if e != nil {
			return fmt.Errorf("operating metric: %w", e)
		}
		cell, _ := excelize.CoordinatesToCellName(start+n, row)
		if e = f.SetCellFloat(sheet, cell, number, 2, 64); e != nil {
			return e
		}
		if e = f.SetCellStyle(sheet, cell, cell, style); e != nil {
			return e
		}
	}
	return nil
}

package spreadsheet

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/xuri/excelize/v2"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

const workMaxCells = 30000

var workHeaders = strings.Split("row_key,action,work_id,expected_revision,well_id,expected_well_revision,source_namespace,source_record_key,kind,started_on,completed_on,duration_hours,description,result,performer,source_reference,slot,target_installation_id,old_model,old_serial,new_model,new_serial,clear_fields,equipment_redacted", ",")
var workReplacementHeaders = append([]string{"row_key", "expected_passport_revision", "component_id", "installation_id"}, passportHeaders[12:len(passportHeaders)-1]...)

type WorkCodec struct{}

func workSheetColumns(sheet passportSheet, headers []string) (map[string]int, error) {
	cols := map[string]int{}
	for col, c := range sheet[1] {
		if !slicesContains(headers, c.value) || cols[c.value] != 0 {
			return nil, passportStructure("unknown or duplicate header")
		}
		cols[c.value] = col
	}
	if len(cols) != len(headers) {
		return nil, passportStructure("missing header")
	}
	return cols, nil
}
func slicesContains(values []string, v string) bool {
	for _, x := range values {
		if x == v {
			return true
		}
	}
	return false
}
func workSheetIndexes(sheet passportSheet) []int {
	out := []int{}
	for row := range sheet {
		if row > 1 {
			out = append(out, row)
		}
	}
	sort.Ints(out)
	return out
}
func workSheetRow(sheet passportSheet, index int, headers []string, cols map[string]int) (map[string]string, bool, error) {
	values := map[string]string{}
	nonempty := false
	for col, c := range sheet[index] {
		if col > len(headers) {
			return nil, false, passportStructure("extra column")
		}
		if c.value != "" {
			nonempty = true
		}
	}
	for _, h := range headers {
		values[h] = sheet[index][cols[h]].value
	}
	return values, nonempty, nil
}
func workRowFailure(row int, key, field, code string) error {
	f := field
	return domain.NewPassportError(domain.Invalid, code, "Проверьте строки книги", []domain.PassportIssue{{RowKey: key, Field: &f, Severity: "error", Code: code, Message: fmt.Sprintf("works, строка %d: %s", row, code)}})
}
func (WorkCodec) Decode(ctx context.Context, input io.Reader) (domain.WorkWorkbook, error) {
	empty := domain.WorkWorkbook{}
	raw, e := io.ReadAll(io.LimitReader(passportContextReader{ctx, input}, passportMaxBytes+1))
	if e != nil {
		return empty, e
	}
	if len(raw) > passportMaxBytes {
		return empty, passportFailure("file_limit_exceeded", nil)
	}
	sheets, e := boundedWorkbookPreflight(ctx, raw, []string{"meta", "works", "replacements"}, workMaxCells)
	if e != nil {
		return empty, e
	}
	meta := map[string]string{}
	if sheets["meta"][1][1].value != "key" || sheets["meta"][1][2].value != "value" {
		return empty, passportStructure("meta header")
	}
	for row, cells := range sheets["meta"] {
		if row == 1 {
			continue
		}
		if len(cells) > 2 {
			return empty, passportStructure("meta columns")
		}
		k, v := cells[1].value, cells[2].value
		if k == "" && v == "" {
			continue
		}
		if !slicesContains([]string{"template_version", "mode", "date_format", "exported_at", "correction_reason", "notice"}, k) {
			return empty, passportStructure("unknown metadata")
		}
		if _, ok := meta[k]; ok {
			return empty, passportStructure("duplicate metadata")
		}
		meta[k] = v
	}
	if meta["template_version"] != domain.WorkSchemaVersion || meta["date_format"] != "YYYY-MM-DD" || meta["mode"] != "archive_facts" && meta["mode"] != "apply_replacements" {
		return empty, passportFailure("unsupported_template", nil)
	}
	cols, e := workSheetColumns(sheets["works"], workHeaders)
	if e != nil {
		return empty, e
	}
	rcols, e := workSheetColumns(sheets["replacements"], workReplacementHeaders)
	if e != nil {
		return empty, e
	}
	replacements := map[string]domain.PassportMutation{}
	for _, index := range workSheetIndexes(sheets["replacements"]) {
		values, nonempty, e := workSheetRow(sheets["replacements"], index, workReplacementHeaders, rcols)
		if e != nil {
			return empty, e
		}
		if !nonempty {
			continue
		}
		if meta["mode"] != "apply_replacements" {
			return empty, passportStructure("archive replacements must be empty")
		}
		if len(replacements) >= 300 {
			return empty, passportFailure("file_limit_exceeded", nil)
		}
		key := values["row_key"]
		if key == "" {
			return empty, passportStructure("replacement row key")
		}
		if _, ok := replacements[key]; ok {
			return empty, passportStructure("duplicate replacement row")
		}
		wire := map[string]any{"row_key": key, "well_id": "1", "expected_well_revision": "0", "action": "replace"}
		for _, h := range workReplacementHeaders {
			v := values[h]
			if v == "" {
				continue
			}
			cell := sheets["replacements"][index][rcols[h]]
			if slicesContains([]string{"expected_passport_revision", "component_id", "installation_id", "serial_number"}, h) && !cell.text {
				return empty, workRowFailure(index, key, h, "text_cell_required")
			}
			if h == "pump_stage_count" {
				n, err := strconv.ParseInt(v, 10, 64)
				if err != nil || n < 1 || n > 100000 {
					return empty, workRowFailure(index, key, h, "invalid_integer")
				}
				wire[h] = n
			} else {
				wire[h] = v
			}
		}
		for _, h := range []string{"expected_passport_revision", "component_id", "installation_id"} {
			if values[h] == "" {
				return empty, workRowFailure(index, key, h, "required")
			}
		}
		encoded, _ := json.Marshal(wire)
		var m domain.PassportMutation
		if e = json.Unmarshal(encoded, &m); e != nil {
			return empty, workRowFailure(index, key, "replacement", "invalid_cell")
		}
		replacements[key] = m
	}
	out := domain.WorkWorkbook{Mode: meta["mode"], FileSHA256: fmt.Sprintf("%x", sha256.Sum256(raw)), ChangeSet: domain.WorkChangeSet{SchemaVersion: domain.WorkSchemaVersion, Rows: []domain.WorkMutation{}}, Rows: []domain.PassportRowSource{}}
	seen, identities, workIDs, slots := map[string]bool{}, map[string]bool{}, map[string]bool{}, map[string]bool{}
	wells := map[domain.PassportID]domain.PassportRevision{}
	passportRevisions := map[domain.PassportID]domain.PassportRevision{}
	for _, index := range workSheetIndexes(sheets["works"]) {
		if e = ctx.Err(); e != nil {
			return empty, e
		}
		values, nonempty, e := workSheetRow(sheets["works"], index, workHeaders, cols)
		if e != nil {
			return empty, e
		}
		if !nonempty {
			continue
		}
		if len(out.ChangeSet.Rows) >= 300 {
			return empty, passportFailure("file_limit_exceeded", nil)
		}
		key := values["row_key"]
		fail := func(field, code string) error { return workRowFailure(index, key, field, code) }
		for _, h := range []string{"row_key", "action", "well_id", "expected_well_revision", "source_namespace", "source_record_key"} {
			if values[h] == "" {
				return empty, fail(h, "required")
			}
		}
		if seen[key] || utf8.RuneCountInString(key) > 64 {
			return empty, fail("row_key", "duplicate_row_key")
		}
		seen[key] = true
		action := values["action"]
		if action != "create" && action != "correct" || meta["mode"] == "apply_replacements" && action != "create" {
			return empty, fail("action", "excel_action_not_allowed")
		}
		if action == "create" && strings.HasPrefix(values["source_namespace"], "passport:") {
			return empty, fail("source_namespace", "reserved_source_namespace")
		}
		if action == "correct" && (values["work_id"] == "" || values["expected_revision"] == "") {
			return empty, fail("work_id", "required")
		}
		if action == "create" && (values["work_id"] != "" || values["expected_revision"] != "" && values["expected_revision"] != "0") {
			return empty, fail("work_id", "create_work_id_forbidden")
		}
		if values["work_id"] != "" {
			if workIDs[values["work_id"]] {
				return empty, fail("work_id", "duplicate_work_id")
			}
			workIDs[values["work_id"]] = true
		}
		wire := map[string]any{}
		eq := map[string]any{}
		for _, h := range workHeaders {
			v := values[h]
			if v == "" {
				continue
			}
			cell := sheets["works"][index][cols[h]]
			if slicesContains([]string{"row_key", "work_id", "expected_revision", "well_id", "expected_well_revision", "source_namespace", "source_record_key", "started_on", "completed_on", "target_installation_id", "old_serial", "new_serial"}, h) && !cell.text {
				return empty, fail(h, "text_cell_required")
			}
			switch h {
			case "clear_fields", "equipment_redacted":
				continue
			case "slot", "target_installation_id", "old_model", "old_serial", "new_model", "new_serial":
				eq[h] = v
			default:
				wire[h] = v
			}
		}
		if values["equipment_redacted"] != "" && values["equipment_redacted"] != "true" && values["equipment_redacted"] != "false" {
			return empty, fail("equipment_redacted", "invalid_flag")
		}
		clearSeen := map[string]bool{}
		for _, h := range strings.Split(values["clear_fields"], ";") {
			if h == "" {
				if values["clear_fields"] != "" {
					return empty, fail("clear_fields", "invalid_clear_fields")
				}
				continue
			}
			if clearSeen[h] || action != "correct" || !slicesContains([]string{"started_on", "completed_on", "duration_hours", "result", "performer", "source_reference", "old_model", "old_serial", "new_model", "new_serial"}, h) || values[h] != "" {
				return empty, fail("clear_fields", "invalid_clear_fields")
			}
			clearSeen[h] = true
			if slicesContains([]string{"old_model", "old_serial", "new_model", "new_serial"}, h) {
				eq[h] = nil
			} else {
				wire[h] = nil
			}
		}
		if len(eq) > 0 {
			wire["equipment"] = eq
		}
		wire["intent"] = "historical_fact"
		if action == "correct" {
			wire["reason"] = strings.TrimSpace(meta["correction_reason"])
		}
		encoded, _ := json.Marshal(wire)
		var m domain.WorkMutation
		if e = json.Unmarshal(encoded, &m); e != nil {
			return empty, fail("row", "invalid_cell")
		}
		if m.SourceNamespace == "" || utf8.RuneCountInString(m.SourceNamespace) > 128 || utf8.RuneCountInString(m.SourceRecordKey) > 128 {
			return empty, fail("source_namespace", "invalid_source_identity")
		}
		identity := fmt.Sprintf("%d\x00%s\x00%s", m.WellID, m.SourceNamespace, m.SourceRecordKey)
		if identities[identity] {
			return empty, fail("source_record_key", "duplicate_source_identity")
		}
		identities[identity] = true
		if rev, ok := wells[m.WellID]; ok && rev != m.ExpectedWellRevision {
			return empty, fail("expected_well_revision", "mixed_revisions")
		}
		wells[m.WellID] = m.ExpectedWellRevision
		if len(wells) > 100 {
			return empty, passportFailure("file_limit_exceeded", nil)
		}
		if meta["mode"] == "apply_replacements" {
			replacement, ok := replacements[key]
			if !ok || m.Equipment == nil || m.Kind.Value != "replacement" {
				return empty, fail("replacement", "matching_replacement_required")
			}
			replacement.WellID = m.WellID
			replacement.ExpectedWellRevision = m.ExpectedWellRevision
			replacement.Slot = m.Equipment.Slot
			replacement.ReplacementOn = m.CompletedOn
			if !replacement.ReplacementOn.Present {
				replacement.ReplacementOn = domain.Field[domain.PassportDate]{Present: true, Null: true}
			}
			replacement.ChangeReason = m.Description.Value
			for _, h := range workReplacementHeaders {
				if passportNumeric(h) && !passportFieldForSlot(h, string(replacement.Slot)) { // Typed reducer also validates slot attributes.
					raw, _ := json.Marshal(replacement)
					var fields map[string]json.RawMessage
					_ = json.Unmarshal(raw, &fields)
					if value, exists := fields[h]; exists && string(value) != "null" {
						return empty, fail(h, "foreign_slot_field")
					}
				}
			}
			slot := fmt.Sprintf("%d:%s", m.WellID, m.Equipment.Slot)
			if slots[slot] {
				return empty, fail("slot", "duplicate_replacement_slot")
			}
			slots[slot] = true
			if rev, ok := passportRevisions[m.WellID]; ok && rev != replacement.ExpectedPassportRevision {
				return empty, fail("expected_passport_revision", "mixed_revisions")
			}
			passportRevisions[m.WellID] = replacement.ExpectedPassportRevision
			m.Intent = "apply_replacement"
			m.Replacement = &replacement
			delete(replacements, key)
		}
		out.ChangeSet.Rows = append(out.ChangeSet.Rows, m)
		out.Rows = append(out.Rows, domain.PassportRowSource{RowKey: key, Sheet: "works", Index: index})
	}
	if len(replacements) > 0 {
		return empty, passportStructure("orphan replacement row")
	}
	if len(out.ChangeSet.Rows) == 0 {
		return empty, passportStructure("empty works")
	}
	return out, nil
}

func (WorkCodec) Encode(ctx context.Context, output io.Writer, in domain.WorkExport) error {
	if len(in.Wells) > 100 || len(in.Records) > 1000 || len(in.History) > 1000 {
		return passportFailure("file_limit_exceeded", nil)
	}
	if in.Mode != "archive_facts" && in.Mode != "apply_replacements" && in.Mode != "history" {
		return passportFailure("unsupported_template", nil)
	}
	book := excelize.NewFile()
	defer book.Close()
	if e := book.SetSheetName("Sheet1", "meta"); e != nil {
		return e
	}
	for _, name := range []string{"works", "replacements"} {
		if _, e := book.NewSheet(name); e != nil {
			return e
		}
	}
	cells := 0
	set := func(sheet string, row, col int, value string, readonly bool) error {
		if e := ctx.Err(); e != nil {
			return e
		}
		cells++
		if cells > workMaxCells {
			return passportFailure("file_limit_exceeded", nil)
		}
		limit := 512
		if readonly {
			limit = passportMaxJSONChars
		}
		if utf8.RuneCountInString(value) > limit {
			return passportFailure("file_limit_exceeded", nil)
		}
		cell, e := excelize.CoordinatesToCellName(col, row)
		if e != nil {
			return e
		}
		return book.SetCellStr(sheet, cell, passportEscapeText(value))
	}
	meta := [][]string{{"key", "value"}, {"template_version", domain.WorkSchemaVersion}, {"mode", in.Mode}, {"date_format", "YYYY-MM-DD"}, {"correction_reason", ""}, {"notice", "Новый source key означает новый факт. Архив не изменяет текущий паспорт."}}
	if !in.Template {
		meta = append(meta, []string{"exported_at", in.ExportedAt.UTC().Format(time.RFC3339Nano)})
	}
	for i, row := range meta {
		for j, v := range row {
			if e := set("meta", i+1, j+1, v, false); e != nil {
				return e
			}
		}
	}
	headers := workHeaders
	if in.Mode == "history" {
		headers = []string{"work_id", "revision", "recorded_at", "actor", "action", "reason", "before", "after"}
	}
	for j, h := range headers {
		if e := set("works", 1, j+1, h, false); e != nil {
			return e
		}
	}
	for j, h := range workReplacementHeaders {
		if e := set("replacements", 1, j+1, h, false); e != nil {
			return e
		}
	}
	wellRevisions := map[domain.PassportID]domain.PassportRevision{}
	for _, v := range in.Wells {
		wellRevisions[v.WellID] = v.WellRevision
	}
	rows := []map[string]string{}
	replacements := []map[string]string{}
	if in.Template {
		namespace := "upload:" + uuid.NewString()
		for _, w := range in.Wells {
			targets := []*domain.PassportInstallation{nil}
			if in.Mode == "apply_replacements" {
				targets = nil
				for _, v := range w.Slots {
					if v.Status == "current" {
						v := v
						targets = append(targets, &v)
					}
				}
			}
			for _, target := range targets {
				key := uuid.NewString()
				row := map[string]string{"row_key": key, "action": "create", "well_id": fmt.Sprint(w.WellID), "expected_well_revision": fmt.Sprint(w.WellRevision), "source_namespace": namespace, "source_record_key": key, "kind": "other", "equipment_redacted": "false"}
				if target != nil {
					row["kind"] = "replacement"
					row["slot"] = string(target.Slot)
					replacement := map[string]string{"row_key": key, "expected_passport_revision": fmt.Sprint(w.Revision), "component_id": fmt.Sprint(*target.ComponentID), "installation_id": fmt.Sprint(*target.ID)}
					replacements = append(replacements, replacement)
				}
				rows = append(rows, row)
			}
		}
	} else if in.Mode == "history" {
		for _, ev := range in.History {
			before, _ := json.Marshal(ev.Before)
			after, _ := json.Marshal(ev.After)
			actor, _ := json.Marshal(ev.Actor)
			rows = append(rows, map[string]string{"work_id": fmt.Sprint(ev.WorkID), "revision": fmt.Sprint(ev.Revision), "recorded_at": ev.RecordedAt.Format(time.RFC3339Nano), "actor": string(actor), "action": ev.Action, "reason": ev.Reason, "before": string(before), "after": string(after)})
		}
	} else {
		for _, w := range in.Records {
			rows = append(rows, workExportRow(w, wellRevisions[w.WellID]))
		}
	}
	for i, row := range rows {
		for j, h := range headers {
			if e := set("works", i+2, j+1, row[h], in.Mode == "history" && (h == "before" || h == "after")); e != nil {
				return e
			}
		}
	}
	for i, row := range replacements {
		for j, h := range workReplacementHeaders {
			if e := set("replacements", i+2, j+1, row[h], false); e != nil {
				return e
			}
		}
	}
	var buf bytes.Buffer
	if e := book.Write(&buf); e != nil {
		return e
	}
	if buf.Len() > passportMaxBytes {
		return passportFailure("file_limit_exceeded", nil)
	}
	if e := ctx.Err(); e != nil {
		return e
	}
	z, e := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	if e != nil {
		return e
	}
	size := uint64(0)
	for _, f := range z.File {
		size += f.UncompressedSize64
	}
	if size > passportMaxExpanded {
		return passportFailure("file_limit_exceeded", nil)
	}
	_, e = output.Write(buf.Bytes())
	return e
}
func workExportRow(w domain.WorkRecord, wellRevision domain.PassportRevision) map[string]string {
	row := map[string]string{"row_key": fmt.Sprintf("work:%d", w.ID), "action": "correct", "work_id": fmt.Sprint(w.ID), "expected_revision": fmt.Sprint(w.Revision), "well_id": fmt.Sprint(w.WellID), "expected_well_revision": fmt.Sprint(wellRevision), "source_namespace": w.SourceNamespace, "source_record_key": w.SourceRecordKey, "kind": w.Kind, "description": w.Description, "equipment_redacted": strconv.FormatBool(w.EquipmentRedacted)}
	if w.StartedOn != nil {
		row["started_on"] = string(*w.StartedOn)
	}
	if w.CompletedOn != nil {
		row["completed_on"] = string(*w.CompletedOn)
	}
	if w.DurationHours != nil {
		row["duration_hours"] = string(*w.DurationHours)
	}
	for h, p := range map[string]*string{"result": w.Result, "performer": w.Performer, "source_reference": w.SourceReference} {
		if p != nil {
			row[h] = *p
		}
	}
	if eq := w.Equipment; eq != nil {
		row["slot"] = string(eq.Slot)
		if eq.TargetInstallationID != nil {
			row["target_installation_id"] = fmt.Sprint(*eq.TargetInstallationID)
		}
		for h, p := range map[string]*string{"old_model": eq.OldModel, "old_serial": eq.OldSerial, "new_model": eq.NewModel, "new_serial": eq.NewSerial} {
			if p != nil {
				row[h] = *p
			}
		}
	}
	return row
}

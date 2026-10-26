package domain

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

func WorkError(kind Kind, code string) error { return NewPassportError(kind, code, code, nil) }
func workValue[T any](old *T, f Field[T]) *T {
	if !f.Present {
		return old
	}
	if f.Null {
		return nil
	}
	v := f.Value
	return &v
}
func workContent(m WorkMutation, c WorkContent) WorkContent {
	if m.Kind.Present && !m.Kind.Null {
		c.Kind = strings.TrimSpace(m.Kind.Value)
	}
	if m.Description.Present {
		c.Description = ""
		if !m.Description.Null {
			c.Description = strings.TrimSpace(m.Description.Value)
		}
	}
	c.StartedOn = workValue(c.StartedOn, m.StartedOn)
	c.CompletedOn = workValue(c.CompletedOn, m.CompletedOn)
	c.DurationHours = workValue(c.DurationHours, m.DurationHours)
	c.Result = workValue(c.Result, m.Result)
	c.Performer = workValue(c.Performer, m.Performer)
	c.SourceReference = workValue(c.SourceReference, m.SourceReference)
	return c
}

// WorkCreateFingerprint исключает concurrency/provenance, но хранит исходный physical intent.
func WorkCreateFingerprint(m WorkMutation) (string, error) {
	if m.Intent == "" {
		m.Intent = "historical_fact"
	}
	var replacement *PassportMutation
	if m.Replacement != nil {
		v := *m.Replacement
		v.RowKey = ""
		v.Action = "replace"
		v.WellID = m.WellID
		v.ChangeReason = ""
		v.SourceReference = nil
		v.ReplacementOn = Field[PassportDate]{}
		if m.Equipment != nil {
			v.Slot = m.Equipment.Slot
		}
		v.ExpectedWellRevision = 0
		v.ExpectedPassportRevision = 0
		replacement = &v
	}
	raw, err := json.Marshal(struct {
		Content     WorkContent
		Intent      string
		Equipment   *WorkEquipment
		Replacement *PassportMutation
	}{workContent(m, WorkContent{}), m.Intent, workEquipmentValue(m.Equipment, nil), replacement})
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

var workDuration = regexp.MustCompile(`^(0|[1-9][0-9]{0,7})(\.[0-9]{1,2})?$`)

func PrepareWorkChanges(in WorkChangeSet, basis WorkBasis, today PassportDate) (WorkPrepared, error) {
	out := WorkPrepared{ChangeSet: in, Diff: []WorkDiff{}, Issues: []PassportIssue{}, Passport: PassportPrepared{Diff: []PassportDiff{}, Issues: []PassportIssue{}}, Unchanged: []WorkRecord{}}
	if in.SchemaVersion != WorkSchemaVersion || len(in.Rows) < 1 || len(in.Rows) > 300 {
		return out, WorkError(Invalid, "invalid_work_change_set")
	}
	out.ChangeSet.Rows = slices.Clone(in.Rows)
	seen := map[string]bool{}
	identities := map[string]bool{}
	works := map[PassportID]bool{}
	slots := map[string]bool{}
	passportRows := []PassportMutation{}
	issue := func(m WorkMutation, field, code string) {
		f := field
		out.Issues = append(out.Issues, PassportIssue{RowKey: m.RowKey, Field: &f, Code: code, Severity: "error", Message: code})
	}
	for rowIndex, m := range in.Rows {
		if m.RowKey == "" || len(m.RowKey) > 64 || seen[m.RowKey] {
			return out, WorkError(Invalid, "duplicate_row_key")
		}
		seen[m.RowKey] = true
		if m.WellID <= 0 || m.SourceNamespace == "" || m.SourceRecordKey == "" || utf8.RuneCountInString(m.SourceNamespace) > 128 || utf8.RuneCountInString(m.SourceRecordKey) > 128 {
			return out, WorkError(Invalid, "invalid_source_identity")
		}
		if m.Action == "create" && strings.HasPrefix(m.SourceNamespace, "passport:") {
			return out, WorkError(Invalid, "reserved_source_namespace")
		}
		key := stringID(m.WellID) + "\x00" + m.SourceNamespace + "\x00" + m.SourceRecordKey
		if identities[key] {
			return out, WorkError(Invalid, "duplicate_source_identity")
		}
		identities[key] = true
		var old *WorkRecord
		for _, r := range basis.Records {
			if m.Action == "create" && r.WellID == m.WellID && r.SourceNamespace == m.SourceNamespace && r.SourceRecordKey == m.SourceRecordKey || m.WorkID != nil && r.ID == *m.WorkID {
				v := r
				old = &v
				break
			}
		}
		fp, err := WorkCreateFingerprint(m)
		if err != nil {
			return out, err
		}
		if m.Action == "create" && old != nil {
			if old.CreateFingerprint != fp {
				return out, WorkError(Duplicate, "source_identity_conflict")
			}
			out.UnchangedCount++
			out.Unchanged = append(out.Unchanged, *old)
			continue
		}
		if m.Action != "create" {
			if m.WorkID == nil || old == nil {
				return out, WorkError(Missing, "work_unavailable")
			}
			if works[*m.WorkID] {
				return out, WorkError(Invalid, "duplicate_work_id")
			}
			works[*m.WorkID] = true
			if old.WellID != m.WellID || old.SourceNamespace != m.SourceNamespace || old.SourceRecordKey != m.SourceRecordKey {
				return out, WorkError(Duplicate, "source_identity_mismatch")
			}
			if old.Revision != m.ExpectedRevision {
				return out, WorkError(Duplicate, "revision_mismatch")
			}
		}
		var pb *PassportBasis
		for _, b := range basis.Passports {
			if PassportID(b.Well.ID) == m.WellID {
				v := b
				pb = &v
				break
			}
		}
		if pb == nil {
			return out, WorkError(Missing, "well_unavailable")
		}
		if PassportRevision(pb.Well.Revision) != m.ExpectedWellRevision {
			return out, WorkError(Duplicate, "revision_mismatch")
		}
		next := WorkRecord{WellID: m.WellID, Revision: 1, State: "recorded", SourceNamespace: m.SourceNamespace, SourceRecordKey: m.SourceRecordKey, Origin: "work_record", Effect: "none", CreateFingerprint: fp}
		if old != nil {
			next = *old
			next.Revision++
			if old.State == "voided" {
				if m.Action == "void" || m.Action == "correct" && !m.Kind.Null && !m.Description.Null && m.Replacement == nil && reflect.DeepEqual(workContent(m, old.WorkContent), old.WorkContent) && reflect.DeepEqual(workEquipmentValue(m.Equipment, old.Equipment), old.Equipment) {
					out.UnchangedCount++
					out.Unchanged = append(out.Unchanged, *old)
					continue
				}
				return out, WorkError(Duplicate, "work_voided")
			}
		}
		switch m.Action {
		case "create", "correct":
			next.WorkContent = workContent(m, next.WorkContent)
			if m.Kind.Present && m.Kind.Null {
				issue(m, "kind", "kind_required")
			}
			if m.Action == "create" && m.WorkID != nil {
				return out, WorkError(Invalid, "create_work_id_forbidden")
			}
			if m.Intent != "apply_replacement" && m.Replacement != nil {
				return out, WorkError(Invalid, "unexpected_replacement")
			}
			if old != nil && m.Equipment != nil {
				merged := workEquipmentValue(m.Equipment, old.Equipment)
				if old.Equipment == nil {
					issue(m, "equipment", "equipment_link_immutable")
				} else {
					before, after := *old.Equipment, *merged
					before.OldModel = nil
					before.OldSerial = nil
					before.NewModel = nil
					before.NewSerial = nil
					after.OldModel = nil
					after.OldSerial = nil
					after.NewModel = nil
					after.NewSerial = nil
					if !reflect.DeepEqual(before, after) {
						issue(m, "equipment", "equipment_link_immutable")
					} else {
						next.Equipment = merged
					}
				}
			}
			if m.Action == "create" {
				next.Equipment = workEquipmentValue(m.Equipment, nil)
				if m.Intent != "" && m.Intent != "historical_fact" && m.Intent != "apply_replacement" {
					return out, WorkError(Invalid, "invalid_intent")
				}
			}
			if old != nil && old.Effect == "applied_replacement" && (next.Kind != old.Kind || !reflect.DeepEqual(next.StartedOn, old.StartedOn) || !reflect.DeepEqual(next.CompletedOn, old.CompletedOn) || m.Equipment != nil && !reflect.DeepEqual(next.Equipment, old.Equipment) || m.Replacement != nil) {
				issue(m, "equipment", "applied_fields_immutable")
			}
			if !slices.Contains([]string{"maintenance", "repair", "inspection", "replacement", "other"}, next.Kind) {
				issue(m, "kind", "invalid_kind")
			}
			if next.Description == "" || utf8.RuneCountInString(next.Description) > 512 {
				issue(m, "description", "description_required")
			}
			for _, d := range []*PassportDate{next.StartedOn, next.CompletedOn} {
				if d != nil {
					if _, err := ParsePassportDate(string(*d)); err != nil || *d > today {
						issue(m, "completed_on", "invalid_date")
					}
				}
			}
			if next.StartedOn != nil && next.CompletedOn != nil && *next.StartedOn > *next.CompletedOn {
				issue(m, "started_on", "date_order")
			}
			if next.DurationHours != nil && !workDuration.MatchString(string(*next.DurationHours)) {
				issue(m, "duration_hours", "invalid_duration")
			}
			for _, v := range []struct {
				p     *string
				max   int
				field string
			}{{next.Performer, 256, "performer"}, {next.Result, 512, "result"}, {next.SourceReference, 512, "source_reference"}} {
				if v.p != nil && utf8.RuneCountInString(*v.p) > v.max {
					issue(m, v.field, "text_limit")
				}
			}
			if next.Kind == "replacement" && (next.Equipment == nil || next.Equipment.Slot == "") {
				issue(m, "equipment", "slot_required")
			}
			if next.Equipment != nil {
				for _, v := range []*string{next.Equipment.OldModel, next.Equipment.OldSerial, next.Equipment.NewModel, next.Equipment.NewSerial} {
					if v != nil && utf8.RuneCountInString(*v) > 512 {
						issue(m, "equipment", "text_limit")
					}
				}

				if !slices.Contains([]PassportSlot{"pump", "motor", "control_station"}, next.Equipment.Slot) {
					issue(m, "equipment", "invalid_slot")
				}

				if old == nil && next.Equipment.AppliedSnapshot != nil {
					issue(m, "equipment", "server_equipment_fields")
				}
				if old == nil && (next.Equipment.OldInstallationID != nil || next.Equipment.NewInstallationID != nil || next.Equipment.PassportEventID != nil) {
					eq := next.Equipment
					if m.Intent == "apply_replacement" || eq.OldInstallationID == nil || eq.NewInstallationID == nil || next.Kind != "replacement" {
						issue(m, "equipment", "invalid_existing_replacement")
					} else {
						var before, after *PassportInstallation
						for _, i := range pb.Installations {
							v := i
							if i.ID != nil && *i.ID == *eq.OldInstallationID && i.Slot == eq.Slot {
								before = &v
							}
							if i.ID != nil && *i.ID == *eq.NewInstallationID && i.Slot == eq.Slot {
								after = &v
							}
						}
						if before == nil || after == nil || after.PredecessorID == nil || *after.PredecessorID != *eq.OldInstallationID {
							issue(m, "equipment", "installation_mismatch")
						} else {
							next.Effect = "existing_replacement"
						}
						if eq.PassportEventID != nil {
							found := false
							for _, ev := range basis.Events {
								if ev.ID == *eq.PassportEventID && ev.WellID == m.WellID && ev.Action == "replace" && ev.Slot == eq.Slot {
									oldFound, newFound := false, false
									for _, i := range ev.Diff.Before {
										if i.ID != nil && *i.ID == *eq.OldInstallationID {
											oldFound = true
										}
									}
									for _, i := range ev.Diff.After {
										if i.ID != nil && *i.ID == *eq.NewInstallationID && i.PredecessorID != nil && *i.PredecessorID == *eq.OldInstallationID {
											newFound = true
										}
									}
									found = oldFound && newFound
								}
							}
							if !found {
								issue(m, "equipment", "passport_event_mismatch")
							}
						}
					}
				}
				if old == nil && next.Equipment.TargetInstallationID != nil && m.Intent != "apply_replacement" {
					found := slices.ContainsFunc(pb.Installations, func(i PassportInstallation) bool {
						return i.ID != nil && *i.ID == *next.Equipment.TargetInstallationID && i.Slot == next.Equipment.Slot
					})
					if !found {
						issue(m, "equipment", "installation_mismatch")
					} else {
						next.Effect = "existing_installation"
					}
				}
			}
			if m.Intent == "apply_replacement" {
				if old != nil || next.Kind != "replacement" || m.Replacement == nil || next.Equipment == nil {
					return out, WorkError(Invalid, "invalid_replacement")
				}
				if pb.Well.ArchivedAt != nil {
					return out, WorkError(Duplicate, "well_archived")
				}
				if next.Equipment.TargetInstallationID != nil && (m.Replacement.InstallationID == nil || *next.Equipment.TargetInstallationID != *m.Replacement.InstallationID) {
					issue(m, "equipment", "installation_mismatch")
				}
				v := *m.Replacement
				v.RowKey = m.RowKey
				v.WellID = m.WellID
				v.ExpectedWellRevision = m.ExpectedWellRevision
				v.Action = "replace"
				v.Slot = next.Equipment.Slot
				v.ReplacementOn = Field[PassportDate]{Present: true, Null: next.CompletedOn == nil}
				if next.CompletedOn != nil {
					v.ReplacementOn.Value = *next.CompletedOn
				}
				v.ChangeReason = workPassportReason(next.Description)
				out.ChangeSet.Rows[rowIndex].Replacement = &v
				k := stringID(m.WellID) + string(v.Slot)
				if slots[k] {
					return out, WorkError(Invalid, "duplicate_replacement_slot")
				}
				slots[k] = true
				passportRows = append(passportRows, v)
				next.Effect = "applied_replacement"
			}
			if next.StartedOn == nil || next.CompletedOn == nil {
				out.Issues = append(out.Issues, PassportIssue{RowKey: m.RowKey, Code: "unknown_work_date", Severity: "warning", Message: "Дата работы неизвестна"})
			}
		case "void":
			if strings.TrimSpace(m.Reason) == "" {
				issue(m, "reason", "reason_required")
			}
			next.State = "voided"
			if old.Effect == "applied_replacement" || old.Effect == "existing_replacement" {
				out.Issues = append(out.Issues, PassportIssue{RowKey: m.RowKey, Severity: "warning", Code: "passport_preserved", Message: "Запись работы аннулирована. Замена в паспорте сохранена"})
			}
		default:
			return out, WorkError(Invalid, "invalid_work_action")
		}
		if utf8.RuneCountInString(m.Reason) > 512 {
			issue(m, "reason", "text_limit")
		}
		if old != nil && reflect.DeepEqual(next.WorkContent, old.WorkContent) && reflect.DeepEqual(next.Equipment, old.Equipment) && next.State == old.State {
			out.UnchangedCount++
			out.Unchanged = append(out.Unchanged, *old)
			continue
		}
		if m.Action == "correct" && strings.TrimSpace(m.Reason) == "" {
			issue(m, "reason", "reason_required")
		}
		out.Diff = append(out.Diff, WorkDiff{RowKey: m.RowKey, Before: old, After: next})
		out.ChangedCount++
	}
	if len(passportRows) > 0 {
		p, err := PreparePassportChanges(PassportChangeSet{SchemaVersion: PassportSchemaVersion, Rows: passportRows}, basis.Passports, today)
		if err != nil {
			return out, err
		}
		out.Passport = p
		out.Issues = append(out.Issues, p.Issues...)
	}
	return out, nil
}
func stringID(id PassportID) string { raw, _ := json.Marshal(id); return string(raw) }

// RedactWorkEquipment оставляет факты работ без структурированных паспортных данных.
func RedactWorkEquipment(r WorkRecord, allowed bool) WorkRecord {
	if !allowed {
		r.Equipment = nil
		r.EquipmentRedacted = true
	}
	return r
}

func workEquipmentValue(p *WorkEquipmentPatch, old *WorkEquipment) *WorkEquipment {
	if p == nil {
		return old
	}
	v := WorkEquipment{}
	if old != nil {
		v = *old
	}
	if p.Slot != "" {
		v.Slot = p.Slot
	}
	if p.TargetInstallationID != nil {
		v.TargetInstallationID = p.TargetInstallationID
	}
	if p.OldInstallationID != nil {
		v.OldInstallationID = p.OldInstallationID
	}
	if p.NewInstallationID != nil {
		v.NewInstallationID = p.NewInstallationID
	}
	if p.PassportEventID != nil {
		v.PassportEventID = p.PassportEventID
	}
	if p.AppliedSnapshot != nil {
		v.AppliedSnapshot = p.AppliedSnapshot
	}
	v.OldModel = workValue(v.OldModel, p.OldModel)
	v.OldSerial = workValue(v.OldSerial, p.OldSerial)
	v.NewModel = workValue(v.NewModel, p.NewModel)
	v.NewSerial = workValue(v.NewSerial, p.NewSerial)
	return &v
}

// workPassportReason keeps the full work fact while fitting its linked passport
// audit summary into the existing 500-code-point passport contract.
func workPassportReason(description string) string {
	if utf8.RuneCountInString(description) <= 500 {
		return description
	}
	return string([]rune(description)[:499]) + "…"
}

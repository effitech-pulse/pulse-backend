package postgres

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	sq "github.com/Masterminds/squirrel"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

func workPermission(source domain.PassportSource) domain.Permission {
	if source == "excel" {
		return "work_records.import"
	}
	return "work_records.update"
}
func workIDs(in domain.WorkChangeSet) []domain.PassportID {
	ids := []domain.PassportID{}
	for _, m := range in.Rows {
		ids = append(ids, m.WellID)
	}
	slices.Sort(ids)
	return slices.Compact(ids)
}
func workActivation(ctx context.Context, tx pgx.Tx) (domain.WorkCapabilities, error) {
	return one[domain.WorkCapabilities](ctx, tx, sqlBuilder.Select("mode,generation::text AS generation,activation_id::text,activated_at").From("work_record_activation").Where(sq.Eq{"singleton": true}).Suffix("FOR SHARE"))
}
func workActive(c domain.WorkCapabilities) error {
	if c.Mode == "off" {
		return domain.WorkError(domain.Unavailable, "work_records_inactive")
	}
	if c.Mode != "active" {
		return domain.WorkError(domain.Unavailable, "work_records_paused")
	}
	return nil
}
func (r *Repository) WorkCapabilities(ctx context.Context, policy domain.WorkPolicy) (domain.WorkCapabilities, error) {
	var out domain.WorkCapabilities
	tx, e := passportTx(ctx, r, true)
	if e != nil {
		return out, e
	}
	defer tx.Rollback(ctx)
	a, _, e := passportAuthority(ctx, tx)
	if e != nil {
		return out, e
	}
	if a.Require("work_records.read") != nil && a.Require("equipment_passports.read") != nil {
		return out, domain.WorkError(domain.Forbidden, "work_records_read_required")
	}
	out, e = workActivation(ctx, tx)
	if e != nil {
		return out, e
	}
	return out, tx.Commit(ctx)
}

// SetWorkActivation is maintenance-only, never reachable from HTTP/session handlers.
func (r *Repository) SetWorkActivation(ctx context.Context, requestID, mode string) (domain.WorkCapabilities, error) {
	var out domain.WorkCapabilities
	k, e := uuid.Parse(requestID)
	if e != nil || k.String() != requestID || (mode != "active" && mode != "writes_paused") {
		return out, domain.WorkError(domain.Invalid, "invalid_activation")
	}
	tx, e := passportTx(ctx, r, false)
	if e != nil {
		return out, e
	}
	defer tx.Rollback(ctx)
	if _, e = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(74019322)`); e != nil {
		return out, e
	}
	var version int
	if e = tx.QueryRow(ctx, `SELECT max(version) FROM backend_schema_migration`).Scan(&version); e != nil || version != 20 {
		return out, domain.WorkError(domain.Unavailable, "work_schema_not_ready")
	}
	var prior string
	e = tx.QueryRow(ctx, `SELECT mode FROM work_activation_event WHERE request_id=$1`, requestID).Scan(&prior)
	if e == nil {
		if prior != mode {
			return out, domain.WorkError(domain.Duplicate, "activation_identity_conflict")
		}
		out, e = workActivation(ctx, tx)
		return out, e
	}
	if !errors.Is(e, pgx.ErrNoRows) {
		return out, e
	}
	var current string
	if e = tx.QueryRow(ctx, `SELECT mode FROM work_record_activation WHERE singleton FOR UPDATE`).Scan(&current); e != nil {
		return out, e
	}
	if current == "off" && mode != "active" {
		return out, domain.WorkError(domain.Invalid, "activation_required")
	}
	if _, e = execute(ctx, tx, sqlBuilder.Update("work_record_activation").Set("mode", mode).Set("generation", sq.Expr("generation+1")).Set("activation_id", sq.Expr("COALESCE(activation_id,?::uuid)", requestID)).Set("activated_at", sq.Expr("COALESCE(activated_at,clock_timestamp())")).Where(sq.Eq{"singleton": true})); e != nil {
		return out, e
	}
	out, e = workActivation(ctx, tx)
	if e != nil {
		return out, e
	}
	if _, e = execute(ctx, tx, sqlBuilder.Insert("work_activation_event").Columns("request_id", "mode", "generation").Values(requestID, mode, int64(out.Generation))); e != nil {
		return out, e
	}
	return out, tx.Commit(ctx)
}
func workBasis(ctx context.Context, tx pgx.Tx, policy domain.WorkPolicy, a domain.AuthorizationSnapshot, in domain.WorkChangeSet, write bool) (domain.WorkBasis, error) {
	out := domain.WorkBasis{}
	// Archived documentary facts are allowed; take FOR UPDATE explicitly without passport archive policy.
	wells, e := passportScopedWells(ctx, tx, policy, a, workIDs(in), write, true)
	if e != nil {
		return out, e
	}
	for _, m := range in.Rows {
		if m.Action == "create" && strings.HasPrefix(m.SourceNamespace, "passport:") {
			return out, domain.WorkError(domain.Invalid, "reserved_source_namespace")
		}
		if m.Replacement != nil {
			if e = a.Require("equipment_passports.read", "equipment_passports.update"); e != nil {
				return out, e
			}
		}
		if m.Equipment != nil {
			if e = a.Require("equipment_passports.read"); e != nil {
				return out, e
			}
		}
	}
	ids := []int64{}
	for _, w := range wells {
		ids = append(ids, w.ID)
	}
	// Sorted current heads; fingerprints never enter public JSON.
	q := sqlBuilder.Select("payload,create_fingerprint").From("work_record").Where(sq.Eq{"well_id": ids}).Where(workHeadPredicate(in)).OrderBy("id")
	if write {
		q = q.Suffix("FOR UPDATE")
	}
	heads, e := list[struct {
		Payload           domain.WorkRecord
		CreateFingerprint string `json:"create_fingerprint"`
	}](ctx, tx, q)
	if e != nil {
		return out, e
	}
	for _, h := range heads {
		h.Payload.CreateFingerprint = h.CreateFingerprint
		out.Records = append(out.Records, h.Payload)
	}
	eventIDs := []int64{}
	for _, m := range in.Rows {
		if m.Equipment != nil && m.Equipment.PassportEventID != nil {
			eventIDs = append(eventIDs, int64(*m.Equipment.PassportEventID))
		}
	}
	if len(eventIDs) > 0 {
		events, err := list[struct{ Payload domain.PassportEvent }](ctx, tx, sqlBuilder.Select("payload").From("equipment_passport_event").Where(sq.Eq{"id": eventIDs, "well_id": ids}))
		if err != nil {
			return out, err
		}
		for _, ev := range events {
			out.Events = append(out.Events, ev.Payload)
		}
	}
	for _, w := range wells {
		b, e := passportLoadBasis(ctx, tx, w, write)
		if e != nil {
			return out, e
		}
		out.Passports = append(out.Passports, b)
	}
	return out, nil
}
func workHeadPredicate(in domain.WorkChangeSet) sq.Or {
	where := sq.Or{}
	for _, m := range in.Rows {
		if m.Action == "create" {
			where = append(where, sq.Eq{"well_id": int64(m.WellID), "source_namespace": m.SourceNamespace, "source_record_key": m.SourceRecordKey})
		} else if m.WorkID != nil {
			where = append(where, sq.Eq{"id": int64(*m.WorkID)})
		}
	}
	if len(where) == 0 {
		return sq.Or{sq.Expr("false")}
	}
	return where
}
func workValidateIssues(issues []domain.PassportIssue, ack bool) error {
	for _, i := range issues {
		if i.Severity == "error" {
			k := domain.Invalid
			if strings.Contains(i.Code, "mismatch") {
				k = domain.Duplicate
			}
			return domain.NewPassportError(k, i.Code, i.Message, issues)
		}
		if i.Severity == "warning" && !ack {
			return domain.WorkError(domain.Invalid, "warnings_not_acknowledged")
		}
	}
	return nil
}
func workPersistHead(ctx context.Context, tx pgx.Tx, w domain.WorkRecord) (domain.WorkRecord, error) {
	if w.ID == 0 {
		id, e := one[struct {
			ID domain.PassportID `json:"id"`
		}](ctx, tx, sqlBuilder.Select("nextval(pg_get_serial_sequence('work_record','id'))::text AS id"))
		if e != nil {
			return w, e
		}
		w.ID = id.ID
	}
	raw, e := json.Marshal(w)
	if e != nil {
		return w, e
	}
	values := sq.Eq{"well_id": int64(w.WellID), "revision": int64(w.Revision), "state": w.State, "source_namespace": w.SourceNamespace, "source_record_key": w.SourceRecordKey, "origin": w.Origin, "effect": w.Effect, "kind": w.Kind, "description": w.Description, "started_on": w.StartedOn, "completed_on": w.CompletedOn, "duration_hours": w.DurationHours, "create_fingerprint": w.CreateFingerprint, "payload": raw}
	var q sq.Sqlizer
	if w.Revision == 1 {
		values["id"] = int64(w.ID)
		q = sqlBuilder.Insert("work_record").SetMap(values)
	} else {
		q = sqlBuilder.Update("work_record").SetMap(values).Where(sq.Eq{"id": int64(w.ID), "revision": int64(w.Revision - 1)})
	}
	if _, e = execute(ctx, tx, q); e != nil {
		return w, e
	}
	return w, nil
}
func workPersistLink(ctx context.Context, tx pgx.Tx, w domain.WorkRecord) error {
	if w.Equipment == nil {
		return nil
	}
	eq := w.Equipment
	raw, e := json.Marshal(eq)
	if e != nil {
		return e
	}
	_, e = execute(ctx, tx, sqlBuilder.Insert("work_record_equipment_link").Columns("work_id", "well_id", "slot", "installation_id", "old_installation_id", "new_installation_id", "passport_event_id", "snapshot").Values(int64(w.ID), int64(w.WellID), string(eq.Slot), eq.TargetInstallationID, eq.OldInstallationID, eq.NewInstallationID, eq.PassportEventID, raw))
	return e
}
func workPersistEvent(ctx context.Context, tx pgx.Tx, event domain.WorkEvent, passportReceipt *domain.PassportID) error {
	id, e := one[struct {
		ID domain.PassportID `json:"id"`
	}](ctx, tx, sqlBuilder.Select("nextval(pg_get_serial_sequence('work_record_event','id'))::text AS id"))
	if e != nil {
		return e
	}
	event.ID = id.ID
	var workReceipt *domain.PassportID
	if passportReceipt == nil {
		workReceipt = &event.ReceiptID
	}
	raw, e := json.Marshal(event)
	if e != nil {
		return e
	}
	_, e = execute(ctx, tx, sqlBuilder.Insert("work_record_event").Columns("id", "work_id", "well_id", "revision", "receipt_id", "passport_receipt_id", "recorded_at", "action", "payload").Values(int64(event.ID), int64(event.WorkID), int64(event.After.WellID), int64(event.Revision), workReceipt, passportReceipt, event.RecordedAt, event.Action, raw))
	return e
}
func workAttachPassport(ctx context.Context, tx pgx.Tx, record *domain.WorkRecord, receipt domain.PassportReceipt, row string) error {
	ev, e := one[struct{ Payload domain.PassportEvent }](ctx, tx, sqlBuilder.Select("payload").From("equipment_passport_event").Where(sq.Eq{"receipt_id": int64(receipt.ID), "row_key": row}))
	if e != nil {
		return e
	}
	d := ev.Payload.Diff
	eq := record.Equipment
	if eq == nil {
		eq = &domain.WorkEquipment{Slot: d.Slot}
		record.Equipment = eq
	}
	eq.PassportEventID = &ev.Payload.ID
	eq.AppliedSnapshot = &d
	for _, i := range d.Before {
		if i.Status == "current" {
			eq.OldInstallationID = i.ID
			eq.OldModel = i.Attributes.Model
			eq.OldSerial = i.Attributes.SerialNumber
		}
	}
	for _, i := range d.After {
		if i.Status == "current" {
			eq.NewInstallationID = i.ID
			eq.NewModel = i.Attributes.Model
			eq.NewSerial = i.Attributes.SerialNumber
		}
	}
	return nil
}
func workCommitTx(ctx context.Context, tx pgx.Tx) error {
	if e := tx.Commit(ctx); e != nil {
		return &domain.PassportError{Err: &domain.Error{Kind: domain.Unavailable, Message: "commit_outcome_unknown", Cause: e}, Code: "commit_outcome_unknown"}
	}
	return nil
}
func workRedactPreview(v domain.WorkPreview, allowed bool) domain.WorkPreview {
	if allowed {
		return v
	}
	for i := range v.WorkDiff {
		d := &v.WorkDiff[i]
		d.After = domain.RedactWorkEquipment(d.After, false)
		if d.Before != nil {
			b := domain.RedactWorkEquipment(*d.Before, false)
			d.Before = &b
		}
	}
	v.PassportDiff = []domain.PassportDiff{}
	return v
}
func workRedactReceipt(v domain.WorkReceipt, allowed bool) domain.WorkReceipt {
	if allowed {
		return v
	}
	v.Passport = nil
	for i := range v.Rows {
		v.Rows[i].Work = domain.RedactWorkEquipment(v.Rows[i].Work, false)
	}
	return v
}
func workStamp(ctx context.Context, tx pgx.Tx, sequence string) (domain.PassportID, time.Time, error) {
	var id int64
	var stamp time.Time
	e := tx.QueryRow(ctx, `SELECT nextval($1::regclass),clock_timestamp()`, sequence).Scan(&id, &stamp)
	return domain.PassportID(id), stamp, e
}
func workSourceValid(in domain.WorkChangeSet, s domain.PassportProvenance) error {
	if s.Source == "manual" {
		if s.SourceFileSHA256 != nil || s.TemplateVersion != nil || len(s.Rows) > 0 {
			return domain.WorkError(domain.Invalid, "invalid_source")
		}
		return nil
	}
	if s.Source != "excel" || s.SourceFileSHA256 == nil || !passportDigestPattern.MatchString(*s.SourceFileSHA256) || s.TemplateVersion == nil || *s.TemplateVersion != domain.WorkSchemaVersion || len(s.Rows) != len(in.Rows) {
		return domain.WorkError(domain.Invalid, "invalid_source")
	}
	seen := map[string]bool{}
	for _, r := range s.Rows {
		if r.Sheet != "works" || r.Index < 2 || seen[r.RowKey] {
			return domain.WorkError(domain.Invalid, "invalid_source")
		}
		seen[r.RowKey] = true
	}
	for _, r := range in.Rows {
		if !seen[r.RowKey] || r.Action == "void" {
			return domain.WorkError(domain.Invalid, "invalid_source")
		}
	}
	return nil
}

// workDerivePassport creates only the minimal server-owned fact of this already authorized replace.
func workDerivePassport(ctx context.Context, tx pgx.Tx, receipt domain.PassportReceipt, source domain.PassportProvenance, prepared domain.PassportPrepared) error {
	for _, d := range prepared.Diff {
		if d.Action != "replace" {
			continue
		}
		ev, e := one[struct {
			Payload    domain.PassportEvent
			PassportID domain.PassportID `json:"passport_id"`
		}](ctx, tx, sqlBuilder.Select("payload,passport_id::text AS passport_id").From("equipment_passport_event").Where(sq.Eq{"receipt_id": int64(receipt.ID), "row_key": d.RowKey}))
		if e != nil {
			return e
		}
		var m domain.PassportMutation
		for _, v := range prepared.ChangeSet.Rows {
			if v.RowKey == d.RowKey {
				m = v
				break
			}
		}
		record := domain.WorkRecord{WellID: d.WellID, Revision: 1, State: "recorded", SourceNamespace: fmt.Sprintf("passport:%d", ev.PassportID), SourceRecordKey: fmt.Sprintf("replace:%d", ev.Payload.ID), Origin: "passport_replace", Effect: "applied_replacement", WorkContent: domain.WorkContent{Kind: "replacement", Description: m.ChangeReason, SourceReference: m.SourceReference}, RecordedAt: receipt.RecordedAt, Actor: &receipt.Actor, InputChannel: receipt.Source}
		if m.ReplacementOn.Present && !m.ReplacementOn.Null {
			v := m.ReplacementOn.Value
			record.CompletedOn = &v
		}
		raw, e := json.Marshal(m)
		if e != nil {
			return e
		}
		record.CreateFingerprint = fmt.Sprintf("%x", sha256.Sum256(raw))
		if e = workAttachPassport(ctx, tx, &record, receipt, d.RowKey); e != nil {
			return e
		}
		record, e = workPersistHead(ctx, tx, record)
		if e != nil {
			return e
		}
		if e = workPersistLink(ctx, tx, record); e != nil {
			return e
		}
		event := domain.WorkEvent{WorkID: record.ID, Revision: 1, RecordedAt: receipt.RecordedAt, Actor: receipt.Actor, Action: "create", After: record, Provenance: source}
		if e = workPersistEvent(ctx, tx, event, &receipt.ID); e != nil {
			return e
		}
	}
	return nil
}

func workPassportPreviewDiff(p domain.PassportPrepared) []domain.WorkDiff {
	out := []domain.WorkDiff{}
	for _, d := range p.Diff {
		if d.Action != "replace" {
			continue
		}
		for _, m := range p.ChangeSet.Rows {
			if m.RowKey != d.RowKey {
				continue
			}
			w := domain.WorkRecord{WellID: m.WellID, Revision: 1, State: "recorded", Origin: "passport_replace", Effect: "applied_replacement", WorkContent: domain.WorkContent{Kind: "replacement", Description: m.ChangeReason, SourceReference: m.SourceReference}, Equipment: &domain.WorkEquipment{Slot: m.Slot, AppliedSnapshot: &d}}
			if m.ReplacementOn.Present && !m.ReplacementOn.Null {
				v := m.ReplacementOn.Value
				w.CompletedOn = &v
			}
			out = append(out, domain.WorkDiff{RowKey: m.RowKey, After: w})
		}
	}
	return out
}
func workHydratePassportReceipt(ctx context.Context, tx pgx.Tx, receipt *domain.PassportReceipt) error {
	rows, e := list[struct{ Payload domain.WorkEvent }](ctx, tx, sqlBuilder.Select("payload").From("work_record_event").Where(sq.Eq{"passport_receipt_id": int64(receipt.ID)}).OrderBy("id"))
	if e != nil {
		return e
	}
	for _, row := range rows {
		receipt.WorkRows = append(receipt.WorkRows, row.Payload.After)
	}
	return nil
}

func (r *Repository) ValidateWorkRecords(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var ready bool
	e := r.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM backend_schema_migration WHERE version=20)
 AND to_regclass('work_record') IS NOT NULL AND to_regclass('work_record_event') IS NOT NULL
 AND to_regclass('work_preview') IS NOT NULL AND to_regclass('work_receipt') IS NOT NULL
 AND to_regclass('work_record_equipment_link') IS NOT NULL AND to_regclass('work_record_activation') IS NOT NULL
 AND EXISTS(SELECT 1 FROM pg_trigger WHERE tgrelid='equipment_passport_event'::regclass AND tgname='passport_replace_work_required' AND tgdeferrable AND tginitdeferred AND tgenabled='O')`).Scan(&ready)
	if e != nil {
		return e
	}
	if !ready {
		return domain.WorkError(domain.Unavailable, "work_records_schema_required")
	}
	return nil
}

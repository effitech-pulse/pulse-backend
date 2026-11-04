package postgres

import (
	"context"
	"time"

	sq "github.com/Masterminds/squirrel"
	"github.com/jackc/pgx/v5"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

func workReadRecord(ctx context.Context, tx pgx.Tx, id domain.PassportID) (domain.WorkRecord, error) {
	v, e := one[struct{ Payload domain.WorkRecord }](ctx, tx, sqlBuilder.Select("payload").From("work_record").Where(sq.Eq{"id": int64(id)}))
	return v.Payload, e
}
func (r *Repository) ReadWork(ctx context.Context, policy domain.WorkPolicy, id domain.PassportID) (domain.WorkRecord, error) {
	var zero domain.WorkRecord
	tx, e := passportTx(ctx, r, true)
	if e != nil {
		return zero, e
	}
	defer tx.Rollback(ctx)
	a, _, e := passportAuthority(ctx, tx, "work_records.read")
	if e != nil {
		return zero, e
	}
	w, e := workReadRecord(ctx, tx, id)
	if e != nil {
		return zero, e
	}
	if _, e = passportWells(ctx, tx, policy, a, []domain.PassportID{w.WellID}, false); e != nil {
		return zero, e
	}
	return domain.RedactWorkEquipment(w, a.Require("equipment_passports.read") == nil), tx.Commit(ctx)
}
func workRows(ctx context.Context, tx pgx.Tx, ids []int64, req domain.TableRequest, allowed bool) (domain.TableRows[domain.WorkRecord], error) {
	rows, e := tableRows[struct{ Payload domain.WorkRecord }](ctx, tx, sqlBuilder.Select("w.payload").From("work_record w").Where(sq.Eq{"w.well_id": ids}), "workrecords", req)
	out := domain.TableRows[domain.WorkRecord]{Items: []domain.WorkRecord{}, Keys: rows.Keys, HasMore: rows.HasMore}
	for _, v := range rows.Items {
		out.Items = append(out.Items, domain.RedactWorkEquipment(v.Payload, allowed))
	}
	return out, e
}
func (r *Repository) WorkTable(ctx context.Context, policy domain.WorkPolicy, id domain.PassportID, req domain.TableRequest) (domain.TableRows[domain.WorkRecord], error) {
	var zero domain.TableRows[domain.WorkRecord]
	if req.PageSize < 1 || req.PageSize > 50 && req.PageSize != domain.MaxTableExportRows {
		return zero, domain.WorkError(domain.Invalid, "invalid_table_query")
	}
	tx, e := passportTx(ctx, r, true)
	if e != nil {
		return zero, e
	}
	defer tx.Rollback(ctx)
	permissions := []domain.Permission{"work_records.read"}
	if req.PageSize == domain.MaxTableExportRows {
		permissions = append(permissions, "work_records.export")
	}
	a, _, e := passportAuthority(ctx, tx, permissions...)
	if e != nil {
		return zero, e
	}
	if _, e = passportWells(ctx, tx, policy, a, []domain.PassportID{id}, false); e != nil {
		return zero, e
	}
	out, e := workRows(ctx, tx, []int64{int64(id)}, req, a.Require("equipment_passports.read") == nil)
	if e != nil {
		return zero, e
	}
	return out, tx.Commit(ctx)
}
func workHistoryRows(ctx context.Context, tx pgx.Tx, workID *domain.PassportID, ids []int64, req domain.TableRequest, allowed bool) (domain.TableRows[domain.WorkEvent], error) {
	q := sqlBuilder.Select("e.payload").From("work_record_event e")
	if workID != nil {
		q = q.Where(sq.Eq{"e.work_id": int64(*workID)})
	} else {
		q = q.Where(sq.Eq{"e.well_id": ids})
	}
	rows, e := tableRows[struct{ Payload domain.WorkEvent }](ctx, tx, q, "workhistory", req)
	out := domain.TableRows[domain.WorkEvent]{Items: []domain.WorkEvent{}, Keys: rows.Keys, HasMore: rows.HasMore}
	for _, v := range rows.Items {
		ev := v.Payload
		ev.After = domain.RedactWorkEquipment(ev.After, allowed)
		if ev.Before != nil {
			b := domain.RedactWorkEquipment(*ev.Before, allowed)
			ev.Before = &b
		}
		out.Items = append(out.Items, ev)
	}
	return out, e
}
func (r *Repository) WorkHistory(ctx context.Context, policy domain.WorkPolicy, id domain.PassportID, req domain.TableRequest) (domain.TableRows[domain.WorkEvent], error) {
	var zero domain.TableRows[domain.WorkEvent]
	if req.PageSize < 1 || req.PageSize > 50 && req.PageSize != domain.MaxTableExportRows {
		return zero, domain.WorkError(domain.Invalid, "invalid_table_query")
	}
	tx, e := passportTx(ctx, r, true)
	if e != nil {
		return zero, e
	}
	defer tx.Rollback(ctx)
	permissions := []domain.Permission{"work_records.history.read"}
	if req.PageSize == domain.MaxTableExportRows {
		permissions = append(permissions, "work_records.export")
	}
	a, _, e := passportAuthority(ctx, tx, permissions...)
	if e != nil {
		return zero, e
	}
	w, e := workReadRecord(ctx, tx, id)
	if e != nil {
		return zero, e
	}
	if _, e = passportWells(ctx, tx, policy, a, []domain.PassportID{w.WellID}, false); e != nil {
		return zero, e
	}
	out, e := workHistoryRows(ctx, tx, &id, nil, req, a.Require("equipment_passports.read") == nil)
	if e != nil {
		return zero, e
	}
	return out, tx.Commit(ctx)
}
func (r *Repository) LoadWorkExport(ctx context.Context, policy domain.WorkPolicy, in domain.WorkExportRequest, template bool) (domain.WorkExport, error) {
	out := domain.WorkExport{Mode: in.Mode, Template: template, Records: []domain.WorkRecord{}, History: []domain.WorkEvent{}, Wells: []domain.PassportView{}}
	if in.Mode != "archive_facts" && in.Mode != "apply_replacements" && in.Mode != "history" || template && in.Mode == "history" {
		return out, domain.WorkError(domain.Invalid, "invalid_export")
	}
	tx, e := passportTx(ctx, r, true)
	if e != nil {
		return out, e
	}
	defer tx.Rollback(ctx)
	permission := domain.Permission("work_records.export")
	if template {
		permission = "work_records.import"
	}
	a, _, e := passportAuthority(ctx, tx, permission)
	if e != nil {
		return out, e
	}
	if in.Mode == "history" {
		if e = a.Require("work_records.history.read"); e != nil {
			return out, e
		}
	}
	wells, e := passportWells(ctx, tx, policy, a, in.WellIDs, false)
	if e != nil {
		return out, e
	}
	out.ExportedAt = time.Now()
	allowed := a.Require("equipment_passports.read") == nil
	ids := []int64{}
	for _, w := range wells {
		ids = append(ids, w.ID)
		v := domain.PassportView{WellID: domain.PassportID(w.ID), WellRevision: domain.PassportRevision(w.Revision), Slots: []domain.PassportInstallation{}, Provenance: []domain.PassportSlotProvenance{}}
		if template && in.Mode == "apply_replacements" {
			if e = a.Require("equipment_passports.read", "equipment_passports.update"); e != nil {
				return out, e
			}
			v, e = passportView(ctx, tx, w)
			if e != nil {
				return out, e
			}
		}
		out.Wells = append(out.Wells, v)
	}
	if !template {
		req := domain.TableRequest{Query: in.Query, PageSize: 1000}
		if in.Mode == "history" {
			rows, e := workHistoryRows(ctx, tx, nil, ids, req, allowed)
			if e != nil {
				return out, e
			}
			if rows.HasMore {
				return out, domain.WorkError(domain.Invalid, "file_limit_exceeded")
			}
			out.History = rows.Items
		} else {
			if in.Mode != "archive_facts" {
				return out, domain.WorkError(domain.Invalid, "current_export_archive_only")
			}
			rows, e := workRows(ctx, tx, ids, req, allowed)
			if e != nil {
				return out, e
			}
			if rows.HasMore {
				return out, domain.WorkError(domain.Invalid, "file_limit_exceeded")
			}
			out.Records = rows.Items
		}
	}
	return out, tx.Commit(ctx)
}

// ReadWorkEvent возвращает только exact event; current work не подменяет history.
func (r *Repository) ReadWorkEvent(ctx context.Context, policy domain.WorkPolicy, workID, eventID domain.PassportID) (domain.WorkEvent, error) {
	var zero domain.WorkEvent
	tx, e := passportTx(ctx, r, true)
	if e != nil {
		return zero, e
	}
	defer tx.Rollback(ctx)
	a, _, e := passportAuthority(ctx, tx, "work_records.history.read")
	if e != nil {
		return zero, e
	}
	record, e := workReadRecord(ctx, tx, workID)
	if e != nil {
		return zero, e
	}
	if _, e = passportWells(ctx, tx, policy, a, []domain.PassportID{record.WellID}, false); e != nil {
		return zero, e
	}
	row, e := one[struct{ Payload domain.WorkEvent }](ctx, tx, sqlBuilder.Select("payload").From("work_record_event").Where(sq.Eq{"id": int64(eventID), "work_id": int64(workID), "well_id": int64(record.WellID)}))
	if e != nil {
		return zero, e
	}
	event := row.Payload
	event.After = domain.RedactWorkEquipment(event.After, a.Require("equipment_passports.read") == nil)
	if event.Before != nil {
		v := domain.RedactWorkEquipment(*event.Before, a.Require("equipment_passports.read") == nil)
		event.Before = &v
	}
	return event, tx.Commit(ctx)
}

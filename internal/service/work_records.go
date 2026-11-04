package service

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

type WorkOptions = PassportOptions
type WorkRecords struct {
	store WorkRecordStore
	codec WorkWorkbookCodec
	opts  WorkOptions
}

func NewWorkRecords(store WorkRecordStore, codec WorkWorkbookCodec, opts WorkOptions) (*WorkRecords, error) {
	if store == nil || codec == nil || opts.AppScope != "research" && opts.AppScope != "cohort" || opts.AppScope == "cohort" && (opts.Scope == nil || opts.CohortVersion == "") {
		return nil, fmt.Errorf("work records require store/codec/policy/scope")
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Location == nil {
		var e error
		opts.Location, e = time.LoadLocation("Europe/Moscow")
		if e != nil {
			return nil, e
		}
	}
	return &WorkRecords{store, codec, opts}, nil
}
func (s *WorkRecords) policy() domain.WorkPolicy {
	return domain.WorkPolicy{AppScope: s.opts.AppScope, CohortVersion: s.opts.CohortVersion}
}
func (s *WorkRecords) today() domain.PassportDate {
	return domain.PassportDate(s.opts.Now().In(s.opts.Location).Format("2006-01-02"))
}
func (s *WorkRecords) Capabilities(ctx context.Context) (domain.WorkCapabilities, error) {
	p, ok := domain.CurrentPrincipal(ctx)
	if !ok || p.Authorization == nil || p.Authorization.Require("work_records.read") != nil && p.Authorization.Require("equipment_passports.read") != nil {
		return domain.WorkCapabilities{}, domain.WorkError(domain.Forbidden, "work_records_read_required")
	}
	v, e := s.store.WorkCapabilities(ctx, s.policy())
	return v, passportServiceError(e)
}
func (s *WorkRecords) Read(ctx context.Context, id domain.PassportID) (domain.WorkRecord, error) {
	if e := passportServiceAuthority(ctx, "work_records.read"); e != nil {
		return domain.WorkRecord{}, e
	}
	v, e := s.store.ReadWork(ctx, s.policy(), id)
	return v, passportServiceError(e)
}
func (s *WorkRecords) Table(ctx context.Context, id domain.PassportID, raw string, size int, cursor string) (domain.TablePage[domain.WorkRecord], error) {
	if e := passportServiceAuthority(ctx, "work_records.read"); e != nil {
		return domain.TablePage[domain.WorkRecord]{}, e
	}
	req, e := s.tableRequest(ctx, "workrecords", id, raw, size, cursor)
	if e != nil {
		return domain.TablePage[domain.WorkRecord]{}, e
	}
	v, e := s.store.WorkTable(ctx, s.policy(), id, req)
	return tablePage(req, v, passportServiceError(e))
}
func (s *WorkRecords) History(ctx context.Context, id domain.PassportID, raw string, size int, cursor string) (domain.TablePage[domain.WorkEvent], error) {
	if e := passportServiceAuthority(ctx, "work_records.history.read"); e != nil {
		return domain.TablePage[domain.WorkEvent]{}, e
	}
	req, e := s.tableRequest(ctx, "workhistory", id, raw, size, cursor)
	if e != nil {
		return domain.TablePage[domain.WorkEvent]{}, e
	}
	v, e := s.store.WorkHistory(ctx, s.policy(), id, req)
	return tablePage(req, v, passportServiceError(e))
}
func (s *WorkRecords) tableRequest(ctx context.Context, dataset string, id domain.PassportID, raw string, size int, cursor string) (domain.TableRequest, error) {
	if size == 0 {
		size = 25
	}
	if size < 1 || size > 50 {
		return domain.TableRequest{}, tableInvalid()
	}
	if raw == "" {
		raw = `{"version":1,"filters":[],"sort":[]}`
	}
	return parseTableRequest(ctx, dataset, int64(id), raw, size, cursor, s.opts.AppScope, s.opts.CohortVersion)
}
func (s *WorkRecords) Prepare(ctx context.Context, in domain.WorkChangeSet) (domain.WorkPreview, error) {
	if e := passportServiceAuthority(ctx, "work_records.update"); e != nil {
		return domain.WorkPreview{}, e
	}
	v, e := s.store.PrepareWork(ctx, s.policy(), in, domain.PassportProvenance{Source: "manual"}, s.today())
	return v, passportServiceError(e)
}
func (s *WorkRecords) Preview(ctx context.Context, id domain.PassportID) (domain.WorkPreview, error) {
	if e := passportServiceAuthority(ctx, "work_records.read"); e != nil {
		return domain.WorkPreview{}, e
	}
	v, e := s.store.ReadWorkPreview(ctx, s.policy(), id)
	return v, passportServiceError(e)
}
func (s *WorkRecords) CancelPreview(ctx context.Context, id domain.PassportID) error {
	if e := passportServiceAuthority(ctx, "work_records.read"); e != nil {
		return e
	}
	return passportServiceError(s.store.CancelWorkPreview(ctx, s.policy(), id))
}
func (s *WorkRecords) Commit(ctx context.Context, in domain.WorkCommitRequest) (domain.WorkReceipt, error) {
	if e := passportServiceAuthority(ctx, "work_records.read"); e != nil {
		return domain.WorkReceipt{}, e
	}
	if !passportCommitKey.MatchString(in.IdempotencyKey) {
		return domain.WorkReceipt{}, domain.WorkError(domain.Invalid, "invalid_commit_identity")
	}
	v, e := s.store.CommitWork(ctx, s.policy(), in, s.today())
	return v, passportServiceError(e)
}
func (s *WorkRecords) Receipt(ctx context.Context, id domain.PassportID) (domain.WorkReceipt, error) {
	if e := passportServiceAuthority(ctx, "work_records.read"); e != nil {
		return domain.WorkReceipt{}, e
	}
	v, e := s.store.ReadWorkReceipt(ctx, s.policy(), id)
	return v, passportServiceError(e)
}
func (s *WorkRecords) Import(ctx context.Context, r io.Reader) (domain.WorkPreview, error) {
	if e := passportServiceAuthority(ctx, "work_records.import"); e != nil {
		return domain.WorkPreview{}, e
	}
	ctx, release, e := passportWorkContext(ctx)
	if e != nil {
		return domain.WorkPreview{}, e
	}
	defer release()
	book, e := s.codec.Decode(ctx, r)
	if e != nil {
		return domain.WorkPreview{}, e
	}
	version := domain.WorkSchemaVersion
	v, e := s.store.PrepareWork(ctx, s.policy(), book.ChangeSet, domain.PassportProvenance{Source: "excel", SourceFileSHA256: &book.FileSHA256, TemplateVersion: &version, Rows: book.Rows}, s.today())
	return v, passportServiceError(e)
}
func (s *WorkRecords) WriteWorkbook(ctx context.Context, in domain.WorkExportRequest, template bool, w io.Writer) error {
	perm := domain.Permission("work_records.export")
	if template {
		perm = "work_records.import"
	}
	if e := passportServiceAuthority(ctx, perm); e != nil {
		return e
	}
	dataset := "workrecords"
	if in.Mode == "history" {
		dataset = "workhistory"
	}
	raw, e := json.Marshal(in.Query)
	if e != nil {
		return e
	}
	if in.Query.Version == 0 {
		raw = []byte(`{"version":1,"filters":[],"sort":[]}`)
	}
	req, e := s.tableRequest(ctx, dataset, 0, string(raw), 50, "")
	if e != nil {
		return e
	}
	in.Query = req.Query
	ctx, release, e := passportWorkContext(ctx)
	if e != nil {
		return e
	}
	defer release()
	v, e := s.store.LoadWorkExport(ctx, s.policy(), in, template)
	if e != nil {
		return passportServiceError(e)
	}
	return passportServiceError(s.codec.Encode(ctx, w, v))
}

// Event reads one immutable event and never falls back to the current record.
func (s *WorkRecords) Event(ctx context.Context, workID, eventID domain.PassportID) (domain.WorkEvent, error) {
	if e := passportServiceAuthority(ctx, "work_records.history.read"); e != nil {
		return domain.WorkEvent{}, e
	}
	if workID <= 0 || eventID <= 0 {
		return domain.WorkEvent{}, domain.WorkError(domain.Missing, "resource_unavailable")
	}
	store, ok := s.store.(interface {
		ReadWorkEvent(context.Context, domain.WorkPolicy, domain.PassportID, domain.PassportID) (domain.WorkEvent, error)
	})
	if !ok {
		return domain.WorkEvent{}, domain.WorkError(domain.Unavailable, "work_records_unavailable")
	}
	v, e := store.ReadWorkEvent(ctx, s.policy(), workID, eventID)
	return v, passportServiceError(e)
}

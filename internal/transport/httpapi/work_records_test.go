package httpapi

import (
	"context"
	"errors"
	"io"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/service"
)

type workHTTPStore struct {
	service.WorkRecordStore
	in  domain.WorkChangeSet
	err error
}

func (s *workHTTPStore) PrepareWork(_ context.Context, _ domain.WorkPolicy, in domain.WorkChangeSet, _ domain.PassportProvenance, _ domain.PassportDate) (domain.WorkPreview, error) {
	s.in = in
	return domain.WorkPreview{ID: 1, Commands: in}, s.err
}

type workHTTPCodec struct{}

func (workHTTPCodec) Decode(context.Context, io.Reader) (domain.WorkWorkbook, error) {
	return domain.WorkWorkbook{}, errors.New("test codec")
}
func (workHTTPCodec) Encode(context.Context, io.Writer, domain.WorkExport) error { return nil }
func TestWorkHTTPExactScalarsAndClosedDTO(t *testing.T) {
	gin.SetMode(gin.TestMode)
	store := &workHTTPStore{}
	svc, e := service.NewWorkRecords(store, workHTTPCodec{}, service.WorkOptions{AppScope: "research"})
	if e != nil {
		t.Fatal(e)
	}
	s := &Server{WorkRecords: svc}
	r := gin.New()
	r.Use(func(c *gin.Context) {
		id := int64(1)
		a := domain.AuthorizationSnapshot{Active: true, AccountID: id, Epoch: 1, Permissions: []domain.Permission{"wells.read", "work_records.read", "work_records.update"}}
		c.Request = c.Request.WithContext(domain.WithRBACMode(domain.WithPrincipal(c.Request.Context(), domain.Principal{AccountID: &id, Authorization: &a, Authenticated: true, Mechanism: "session"}), domain.RBACEnforce))
	})
	s.registerWorkRecordRoutes(r.Group("/api/v1"))
	request := func(body string) int {
		w := httptest.NewRecorder()
		req := httptest.NewRequest("POST", "/api/v1/work-records/previews", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		r.ServeHTTP(w, req)
		return w.Code
	}
	valid := `{"schema_version":"work-history-v1","rows":[{"row_key":"r","action":"create","well_id":"9007199254740993","expected_well_revision":"1","source_namespace":"archive","source_record_key":"001","kind":"repair","description":"Ремонт","duration_hours":"0","performer":null}]}`
	if got := request(valid); got != 200 {
		t.Fatal(got)
	}
	m := store.in.Rows[0]
	if m.WellID != 9007199254740993 || !m.Performer.Null || m.Result.Present || m.DurationHours.Value != "0" || m.SourceRecordKey != "001" {
		t.Fatalf("scalar loss %+v", m)
	}
	for _, body := range []string{strings.Replace(valid, `"kind":"repair"`, `"origin":"passport_replace","kind":"repair"`, 1), strings.Replace(valid, `"well_id":"9007199254740993"`, `"well_id":9007199254740993`, 1), strings.Replace(valid, `"kind":"repair"`, `"kind":"repair","kind":"other"`, 1)} {
		if got := request(body); got != 400 {
			t.Fatalf("closed DTO got%d", got)
		}
	}
	store.err = domain.WorkError(domain.Invalid, "reserved_source_namespace")
	if got := request(valid); got != 422 {
		t.Fatal(got)
	}
	store.err = domain.WorkError(domain.Duplicate, "preview_consumed")
	if got := request(valid); got != 409 {
		t.Fatal(got)
	}
}

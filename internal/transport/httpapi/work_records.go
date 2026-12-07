package httpapi

import (
	"bytes"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"strconv"

	"github.com/gin-gonic/gin"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

func (s *Server) workWrap(fn handler) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		ctx := c.Request.Context()
		p, ok := domain.CurrentPrincipal(ctx)
		var e error
		if !ok || !p.Authenticated || p.AccountID == nil || p.Mechanism != "session" {
			e = domain.WorkError(domain.Unauthorized, "personal_session_required")
		} else if !domain.RBACEnforced(ctx) {
			e = domain.WorkError(domain.Forbidden, "work_records_require_enforce")
		} else if s.WorkRecords == nil {
			e = domain.WorkError(domain.Unavailable, "work_records_unavailable")
		}
		if e == nil {
			_, cleanup, err := passportBodyContext(c)
			if err != nil {
				e = err
			} else {
				defer cleanup()
				e = fn(c)
			}
		}
		if e != nil {
			writeWorkError(c, e)
			c.Abort()
		}
	}
}
func writeWorkError(c *gin.Context, e error) {
	var pe *domain.PassportError
	var de *domain.Error
	var retired *domain.WorkPreviewRetiredError
	if errors.As(e, &retired) {
		_ = writeJSON(c, 410, workProblemDTO{Code: "preview_consumed", Message: "Превью использовано. Доступна сохранённая квитанция.", Detail: workProblemDetailDTO{ReceiptID: &retired.ReceiptID}})
		return
	}
	if errors.As(e, &pe) && errors.As(e, &de) && pe.Code == "preview_consumed" && de.Kind == domain.Duplicate {
		_ = writeJSON(c, 409, workProblemDTO{Code: pe.Code, Message: de.Message})
		return
	}
	if errors.As(e, &pe) && errors.As(e, &de) && de.Kind == domain.Invalid && pe.Code != "file_limit_exceeded" && pe.Code != "invalid_json" {
		_ = writeJSON(c, 422, struct {
			Code    string `json:"code"`
			Message string `json:"message"`
			Detail  struct {
				Issues []domain.PassportIssue `json:"issues"`
			} `json:"detail"`
		}{pe.Code, de.Message, struct {
			Issues []domain.PassportIssue `json:"issues"`
		}{pe.Issues}})
		return
	}
	writePassportError(c, e)
}
func (s *Server) registerWorkRecordRoutes(api *gin.RouterGroup) {
	api.GET("/wells/:well_id/work-records", s.workWrap(s.workTable))
	api.GET("/work-records/capabilities", s.workWrap(s.workCapabilities))
	api.GET("/work-records/:work_id", s.workWrap(s.workRead))
	api.GET("/work-records/:work_id/events/:event_id", s.workWrap(s.workEvent))
	api.GET("/work-records/:work_id/history", s.workWrap(s.workHistory))
	api.POST("/work-records/previews", s.workWrap(s.workPrepare))
	api.GET("/work-records/previews/:preview_id", s.workWrap(s.workPreview))
	api.DELETE("/work-records/previews/:preview_id", s.workWrap(s.workCancel))
	api.POST("/work-records/previews/:preview_id/commit", s.workWrap(s.workCommit))
	api.GET("/work-records/receipts/:receipt_id", s.workWrap(s.workReceipt))
	api.POST("/work-records/import/previews", s.workWrap(s.workImport))
	api.POST("/work-records/template", s.workWrap(s.workTemplate))
	api.POST("/work-records/export", s.workWrap(s.workExport))
}
func workTableInput(c *gin.Context) (string, int, string, error) {
	q, e := url.ParseQuery(c.Request.URL.RawQuery)
	if e != nil {
		return "", 0, "", domain.WorkError(domain.Invalid, "invalid_table_query")
	}
	size := 25
	for k, v := range q {
		if len(v) != 1 || k != "table_query" && k != "page_size" && k != "cursor" {
			return "", 0, "", domain.WorkError(domain.Invalid, "invalid_table_query")
		}
	}
	if q.Has("page_size") {
		size, e = strconv.Atoi(q.Get("page_size"))
		if e != nil || size < 1 || size > 50 {
			return "", 0, "", domain.WorkError(domain.Invalid, "invalid_table_query")
		}
	}
	return q.Get("table_query"), size, q.Get("cursor"), nil
}
func (s *Server) workTable(c *gin.Context) error {
	id, e := passportPathID(c, "well_id")
	if e != nil {
		return e
	}
	raw, size, cursor, e := workTableInput(c)
	if e != nil {
		return e
	}
	v, e := s.WorkRecords.Table(c.Request.Context(), id, raw, size, cursor)
	return respond(c, 200, v, e)
}
func (s *Server) workRead(c *gin.Context) error {
	id, e := passportPathID(c, "work_id")
	if e != nil {
		return e
	}
	v, e := s.WorkRecords.Read(c.Request.Context(), id)
	return respond(c, 200, v, e)
}
func (s *Server) workHistory(c *gin.Context) error {
	id, e := passportPathID(c, "work_id")
	if e != nil {
		return e
	}
	raw, size, cursor, e := workTableInput(c)
	if e != nil {
		return e
	}
	v, e := s.WorkRecords.History(c.Request.Context(), id, raw, size, cursor)
	return respond(c, 200, v, e)
}
func (s *Server) workCapabilities(c *gin.Context) error {
	v, e := s.WorkRecords.Capabilities(c.Request.Context())
	return respond(c, 200, v, e)
}
func (s *Server) workPrepare(c *gin.Context) error {
	var in workChangeSetDTO
	if e := passportJSON(c, &in); e != nil {
		return e
	}
	v, e := s.WorkRecords.Prepare(c.Request.Context(), domain.WorkChangeSet{SchemaVersion: in.SchemaVersion, Rows: in.Rows})
	return respond(c, 200, v, e)
}
func (s *Server) workPreview(c *gin.Context) error {
	id, e := passportPathID(c, "preview_id")
	if e != nil {
		return e
	}
	v, e := s.WorkRecords.Preview(c.Request.Context(), id)
	return respond(c, 200, v, e)
}
func (s *Server) workCancel(c *gin.Context) error {
	id, e := passportPathID(c, "preview_id")
	if e != nil {
		return e
	}
	if e = s.WorkRecords.CancelPreview(c.Request.Context(), id); e != nil {
		return e
	}
	c.Status(204)
	return nil
}
func (s *Server) workCommit(c *gin.Context) error {
	id, e := passportPathID(c, "preview_id")
	if e != nil {
		return e
	}
	var in workCommitDTO
	if e = passportJSON(c, &in); e != nil {
		return e
	}
	v, e := s.WorkRecords.Commit(c.Request.Context(), domain.WorkCommitRequest{PreviewID: id, Digest: in.Digest, AcknowledgeWarnings: in.AcknowledgeWarnings, IdempotencyKey: c.GetHeader("Idempotency-Key")})
	return respond(c, 200, v, e)
}
func (s *Server) workReceipt(c *gin.Context) error {
	id, e := passportPathID(c, "receipt_id")
	if e != nil {
		return e
	}
	v, e := s.WorkRecords.Receipt(c.Request.Context(), id)
	return respond(c, 200, v, e)
}
func (s *Server) workImport(c *gin.Context) error {
	media, params, e := mime.ParseMediaType(c.GetHeader("Content-Type"))
	if e != nil || media != "multipart/form-data" || params["boundary"] == "" {
		return domain.WorkError(domain.Invalid, "workbook_structure")
	}
	release, e := passportWorkAdmission(c)
	if e != nil {
		return e
	}
	defer release()
	raw, e := passportBody(c, passportUploadMax+65536)
	if e != nil {
		return e
	}
	reader := multipart.NewReader(bytes.NewReader(raw), params["boundary"])
	part, e := reader.NextPart()
	if e != nil {
		return domain.WorkError(domain.Invalid, "workbook_structure")
	}
	defer part.Close()
	if part.FormName() != "file" || part.FileName() == "" {
		return domain.WorkError(domain.Invalid, "workbook_structure")
	}
	file, e := io.ReadAll(io.LimitReader(part, passportUploadMax+1))
	if e != nil {
		return e
	}
	if len(file) > passportUploadMax {
		return domain.WorkError(domain.Invalid, "file_limit_exceeded")
	}
	if _, e = reader.NextPart(); e != io.EOF {
		return domain.WorkError(domain.Invalid, "workbook_structure")
	}
	v, e := s.WorkRecords.Import(c.Request.Context(), bytes.NewReader(file))
	return respond(c, 200, v, e)
}
func (s *Server) workTemplate(c *gin.Context) error { return s.workWorkbook(c, true) }
func (s *Server) workExport(c *gin.Context) error   { return s.workWorkbook(c, false) }
func (s *Server) workWorkbook(c *gin.Context, template bool) error {
	var in workExportDTO
	if e := passportJSON(c, &in); e != nil {
		return e
	}
	release, e := passportWorkAdmission(c)
	if e != nil {
		return e
	}
	defer release()
	var out bytes.Buffer
	if e = s.WorkRecords.WriteWorkbook(c.Request.Context(), in, template, &out); e != nil {
		return e
	}
	c.Header("Content-Disposition", `attachment; filename="work-history.xlsx"`)
	c.Data(http.StatusOK, "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet", out.Bytes())
	return nil
}

func (s *Server) workEvent(c *gin.Context) error {
	id, e := passportPathID(c, "work_id")
	if e != nil {
		return e
	}
	event, e := passportPathID(c, "event_id")
	if e != nil {
		return e
	}
	if c.Request.URL.RawQuery != "" {
		return domain.WorkError(domain.Invalid, "invalid_table_query")
	}
	v, e := s.WorkRecords.Event(c.Request.Context(), id, event)
	return respond(c, 200, v, e)
}

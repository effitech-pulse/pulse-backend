package httpapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	exportschema "github.com/effitech-pulse/pulse-contracts/http/tableexports/v1"
	"github.com/gin-gonic/gin"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/service"
)

func invalidTableExport() error { return domain.NewError(domain.Invalid, "invalid_table_export") }
func decodeExportJSON(raw []byte, dst any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(dst) != nil || dec.Decode(new(any)) != io.EOF {
		return invalidTableExport()
	}
	return nil
}
func readTableExportRequest(c *gin.Context, report string) (domain.TableExportRequest, error) {
	var out domain.TableExportRequest
	var wire struct {
		Format        domain.ExportFormat `json:"format"`
		SchemaVersion int                 `json:"schema_version"`
		View          string              `json:"view"`
		Query         json.RawMessage     `json:"table_query"`
		Context       json.RawMessage     `json:"context"`
		Columns       []string            `json:"columns"`
	}
	raw, e := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, 64*1024))
	if e != nil {
		return out, invalidTableExport()
	}
	if e = decodeExportJSON(raw, &wire); e != nil {
		return out, e
	}
	schema, ok := exportschema.Get(report, wire.View, wire.SchemaVersion)
	if !ok || wire.Format != "xlsx" && wire.Format != "csv" || len(wire.Columns) == 0 || len(wire.Columns) > 64 {
		return out, invalidTableExport()
	}
	seen := map[string]bool{}
	for _, key := range wire.Columns {
		known := false
		for _, col := range schema.Columns {
			if col.Key == key {
				known = true
				break
			}
		}
		if !known || seen[key] {
			return out, invalidTableExport()
		}
		seen[key] = true
	}
	var keys map[string]json.RawMessage
	if json.Unmarshal(wire.Context, &keys) != nil || keys == nil {
		return out, invalidTableExport()
	}
	for key := range keys {
		if !slices.Contains(schema.ContextKeys, key) {
			return out, invalidTableExport()
		}
	}
	var ctx struct {
		WellID        *string  `json:"well_id"`
		RecordID      *string  `json:"record_id"`
		RunID         *string  `json:"run_id"`
		GraphRevision *string  `json:"graph_revision"`
		Archive       string   `json:"archive"`
		Start         *string  `json:"start"`
		End           *string  `json:"end"`
		Channels      []string `json:"channels"`
	}
	if e = decodeExportJSON(wire.Context, &ctx); e != nil {
		return out, e
	}
	for _, id := range []struct {
		src *string
		dst **int64
	}{{ctx.WellID, &out.Context.WellID}, {ctx.RecordID, &out.Context.RecordID}, {ctx.RunID, &out.Context.RunID}, {ctx.GraphRevision, &out.Context.GraphRevision}} {
		if id.src == nil {
			continue
		}
		n, e := strconv.ParseInt(*id.src, 10, 64)
		if e != nil || n < 1 || strconv.FormatInt(n, 10) != *id.src {
			return out, invalidTableExport()
		}
		*id.dst = &n
	}
	for _, stamp := range []struct {
		src *string
		dst **time.Time
	}{{ctx.Start, &out.Context.Start}, {ctx.End, &out.Context.End}} {
		if stamp.src != nil {
			v, e := time.Parse(time.RFC3339Nano, *stamp.src)
			if e != nil {
				return out, invalidTableExport()
			}
			*stamp.dst = &v
		}
	}
	out.Context.Archive = ctx.Archive
	out.Context.Channels = ctx.Channels
	out.ReportKey = report
	out.View = wire.View
	out.SchemaVersion = wire.SchemaVersion
	out.Format = wire.Format
	if len(wire.Query) > 16384 || decodeExportJSON(wire.Query, &out.Query) != nil {
		return out, invalidTableExport()
	}
	out.Columns = wire.Columns
	return out, nil
}
func (s *Server) tableExport(c *gin.Context) error {
	c.Header("Cache-Control", "no-store")
	c.Header("X-Content-Type-Options", "nosniff")
	if s.TableExports == nil {
		return domain.NewError(domain.Unavailable, "table_export_unavailable")
	}
	in, e := readTableExportRequest(c, c.Param("report_key"))
	if e != nil {
		return e
	}
	switch in.ReportKey {
	case "wells":
		s.uaRequestOrigin(c, "wells.export")
	case "alerts":
		s.uaRequestOrigin(c, "risks.export")
	case "equipmenthistory":
		s.uaRequestOrigin(c, "equipment_passport.export")
	}
	ctx := c.Request.Context()
	if s.Access.Enabled() {
		token, _ := c.Cookie(sessionCookie)
		ctx = service.WithTableExportSession(ctx, token)
	}
	file, e := s.TableExports.Export(ctx, in)
	if e != nil {
		return e
	}
	if file.Empty {
		c.Status(http.StatusNoContent)
		return nil
	}
	filename := strings.NewReplacer("\r", "", "\n", "", "/", "_", "\\", "_", "\"", "").Replace(file.Filename)
	c.Header("Content-Disposition", `attachment; filename="table-export.`+string(in.Format)+`"; filename*=UTF-8''`+url.PathEscape(filename))
	uaRecordPrepared(c)
	c.Data(http.StatusOK, file.MIME, file.Body)
	return nil
}

// Keep one safe envelope and HTTP status for bounded export failures.
func tableExportHTTPStatus(err error) int {
	var limit *domain.ExportLimitError
	if errors.As(err, &limit) {
		return http.StatusRequestEntityTooLarge
	}
	return 0
}

package httpapi

import (
	"bytes"
	"encoding/json"

	"github.com/gin-gonic/gin"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

func (s *Server) integrationFields(c *gin.Context) error {
	if len(c.Request.URL.Query()) != 0 {
		return domain.NewError(domain.Invalid, "invalid_source_fields")
	}
	out, e := s.Integrations.Fields(c.Request.Context(), c.Param("source_id"))
	return respond(c, 200, out, e)
}

type sourceFieldEditDTO struct {
	Key           *string `json:"key"`
	Name          *string `json:"name"`
	Type          *string `json:"type"`
	Purpose       *string `json:"purpose"`
	ColumnEnabled *bool   `json:"column_enabled"`
	FilterEnabled *bool   `json:"filter_enabled"`
	SortEnabled   *bool   `json:"sort_enabled"`
}

func (s *Server) integrationFieldsUpdate(c *gin.Context) error {
	if len(c.Request.URL.Query()) != 0 {
		return domain.NewError(domain.Invalid, "invalid_source_fields")
	}
	var raw json.RawMessage
	if e := readJSON(c, &raw); e != nil {
		return e
	}
	var body struct {
		ExpectedRevision *int                 `json:"expected_revision"`
		Fields           []sourceFieldEditDTO `json:"fields"`
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if e := decoder.Decode(&body); e != nil || body.ExpectedRevision == nil || len(body.Fields) < 1 || len(body.Fields) > 100 {
		return domain.NewError(domain.Invalid, "invalid_source_fields")
	}
	in := domain.SourceFieldsUpdate{ExpectedRevision: *body.ExpectedRevision, Fields: make([]domain.SourceFieldEdit, len(body.Fields))}
	for i, f := range body.Fields {
		if f.Key == nil || f.Name == nil || f.Type == nil || f.Purpose == nil || f.ColumnEnabled == nil || f.FilterEnabled == nil || f.SortEnabled == nil {
			return domain.NewError(domain.Invalid, "invalid_source_fields")
		}
		in.Fields[i] = domain.SourceFieldEdit{Key: *f.Key, SourceFieldOptions: domain.SourceFieldOptions{Name: *f.Name, Type: *f.Type, Purpose: *f.Purpose, ColumnEnabled: *f.ColumnEnabled, FilterEnabled: *f.FilterEnabled, SortEnabled: *f.SortEnabled}}
	}
	out, e := s.Integrations.SaveFields(c.Request.Context(), c.Param("source_id"), in)
	return respond(c, 200, out, e)
}

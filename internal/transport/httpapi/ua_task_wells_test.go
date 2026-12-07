package httpapi

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

func TestUATaskWellsStrictUnion(t *testing.T) {
	prefix := `"request_id":"6e201904-7599-4b1c-a9a1-000000000701","visibility":"personal","title":"T","description":"","due_date":"2026-11-20"`
	for _, c := range []struct {
		field string
		ok    bool
	}{
		{`"well_ids":[]`, true}, {`"well_ids":["9007199254740993","2"]`, true}, {`"well_id":null`, true},
		{`"well_ids":null`, false}, {`"well_ids":["2","2"]`, false}, {`"well_ids":[2]`, false}, {`"well_ids":["0"]`, false}, {`"well_ids":["9223372036854775808"]`, false}, {`"well_ids":[],"well_id":null`, false},
	} {
		var dto uaTaskMutationDTO
		err := json.Unmarshal([]byte(`{`+prefix+`,`+c.field+`}`), &dto)
		if err == nil {
			err = dto.validateUA()
		}
		if (err == nil) != c.ok {
			t.Errorf("%s: %v", c.field, err)
		}
	}
}

func TestUATaskWellsInvalidHTTPStatusCompatibility(t *testing.T) {
	for _, tc := range []struct {
		body   string
		status int
	}{
		{`{"request_id":"r","visibility":"personal","title":"T","description":"","due_date":"2026-11-20","well_ids":[2]}`, 400},
		{`{"request_id":"r","visibility":"personal","title":"T","description":"","due_date":"2026-11-20","well_id":2}`, 422},
		{`{"request_id":"r","visibility":"personal","title":"T","description":"","due_date":"2026-11-20"}`, 400},
		{`{"request_id":"r","visibility":"personal","title":2,"description":"","due_date":"2026-11-20","well_ids":[]}`, 422},
		{`{"request_id":"r","visibility":"personal","description":"","due_date":"2026-11-20","well_ids":[]}`, 422},
	} {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest("POST", "/ua/tasks", strings.NewReader(tc.body))
		var dto uaTaskMutationDTO
		e := decodeUAJSON(c, &dto, 16384)
		if e == nil || uaHTTPStatus(e) != tc.status {
			t.Errorf("status %d want%d: %v", uaHTTPStatus(e), tc.status, e)
		}
	}
}

func TestModelTaskCompletionHTTPFields(t *testing.T) {
	for _, tc := range []struct {
		body string
		ok   bool
	}{
		{`{"request_id":"r","expected_revision":"1","action":"complete","completion_note":"Готово","completion_conclusion":"confirmed"}`, true},
		{`{"request_id":"r","expected_revision":"1","action":"start","completion_conclusion":"confirmed"}`, false},
		{`{"request_id":"r","expected_revision":"1","action":"complete","completion_note":"Готово","priority":"high"}`, false},
		{`{"request_id":"r","visibility":"personal","title":"T","description":"","due_date":"2026-11-20","well_ids":[],"source_kind":"model_alert"}`, false},
	} {
		var dto uaTaskMutationDTO
		e := json.Unmarshal([]byte(tc.body), &dto)
		if e == nil {
			e = dto.validateUA()
		}
		if (e == nil) != tc.ok {
			t.Errorf("%s: %v", tc.body, e)
		}
	}
}

func TestModelAlertTaskPublicErrorOpenAPI(t *testing.T) {
	raw, e := os.ReadFile("../../../api/openapi.json")
	if e != nil {
		t.Fatal(e)
	}
	var doc struct {
		Components struct {
			Schemas map[string]json.RawMessage `json:"schemas"`
		} `json:"components"`
	}
	if e = json.Unmarshal(raw, &doc); e != nil {
		t.Fatal(e)
	}
	var schema struct {
		Properties map[string]struct {
			Enum []string `json:"enum"`
		} `json:"properties"`
	}
	if e = json.Unmarshal(doc.Components.Schemas["UAError"], &schema); e != nil {
		t.Fatal(e)
	}
	details := schema.Properties["detail"].Enum
	for _, tc := range []struct {
		kind   domain.Kind
		detail string
		status int
	}{{domain.Duplicate, "review_conflict", 409}, {domain.Duplicate, "active_model_task_exists", 409}, {domain.Invalid, "immutable_model_task_source", 422}} {
		if got := uaHTTPStatus(domain.UAErrorf(tc.kind, tc.detail)); got != tc.status {
			t.Errorf("%s status=%d want%d", tc.detail, got, tc.status)
		}
	}

	for _, detail := range []string{"review_conflict", "active_model_task_exists", "immutable_model_task_source"} {
		if !slices.Contains(details, detail) {
			t.Errorf("public runtime error absent from OpenAPI: %s", detail)
		}
	}
}

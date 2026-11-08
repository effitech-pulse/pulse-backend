package httpapi

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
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

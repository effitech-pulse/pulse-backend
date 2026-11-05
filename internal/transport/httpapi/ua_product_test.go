package httpapi

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestUAFeedbackStrictExplicitEnvelope(t *testing.T) {
	valid := `{"request_id":"00000000-0000-4000-8000-000000000001","category":"missing","feature":"wells","description":"Предложение","allow_contact":false,"contact_text":null}`
	for _, body := range []string{strings.Replace(valid, `"allow_contact":false,`, "", 1), strings.Replace(valid, `"allow_contact":false`, `"allow_contact":null`, 1), strings.Replace(valid, `"contact_text":null`, `"contact_text":null,"task_id":"1"`, 1), strings.Replace(valid, `"request_id":`, `"request_id":"duplicate","request_id":`, 1), `{}`, valid + ` {}`} {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest("POST", "/ua/feedback", strings.NewReader(body))
		var v uaFeedbackDTO
		if e := decodeUAJSON(c, &v, 16384); e == nil {
			t.Fatal("accepted invalid feedback envelope", body)
		}
	}
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest("POST", "/ua/feedback", strings.NewReader(valid))
	var v uaFeedbackDTO
	if e := decodeUAJSON(c, &v, 16384); e != nil {
		t.Fatal(e)
	}
}
func TestUAProductClosedQueryFamily(t *testing.T) {
	for _, query := range []string{"org=1", "employee_id=1", "from=2026-01-01", "as_of=2026-11-04", "action=wells.export", "filter=x", "export=true", "cohort=x", "window_days=28&window_days=7", "window_days=", "window_days=08", "window_days=8"} {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest("GET", "/ua/product?"+query, nil)
		if _, e := uaProductWindow(c); e == nil {
			t.Fatal("accepted product slice", query)
		}
	}
	for _, query := range []string{"", "window_days=7", "window_days=28", "window_days=90"} {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest("GET", "/ua/product?"+query, nil)
		if _, e := uaProductWindow(c); e != nil {
			t.Fatal(query, e)
		}
	}
}

func TestUAProductFeedbackOpenAPIContract(t *testing.T) {
	var spec struct {
		Paths      map[string]map[string]json.RawMessage
		Components struct{ Schemas map[string]json.RawMessage }
	}
	if e := json.Unmarshal(openAPI, &spec); e != nil {
		t.Fatal(e)
	}
	for path, method := range map[string]string{"/api/v1/ua/product": "get", "/api/v1/ua/feedback": "post", "/api/v1/ua/product/feedback": "get", "/api/v1/ua/product/feedback/{feedback_id}/close": "post"} {
		if len(spec.Paths[path][method]) == 0 {
			t.Fatal("missing operation", path, method)
		}
	}
	for _, name := range []string{"UAProductReport", "UAProductMetric", "UAFeedbackInput", "UAFeedbackPage", "UAFeedbackCloseReceipt"} {
		if len(spec.Components.Schemas[name]) == 0 {
			t.Fatal("missing schema", name)
		}
	}
}

package httpapi

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestTableExportClosedRequest(t *testing.T) {
	valid := `{"format":"csv","schema_version":1,"view":"default","table_query":{"version":1,"filters":[],"sort":[]},"context":{},"columns":["name"]}`
	for _, raw := range []string{
		strings.Replace(valid, `"columns":["name"]`, `"rows":[["secret"]],"columns":["name"]`, 1),
		strings.Replace(valid, `"context":{}`, `"context":{"scope":"all"}`, 1),
		strings.Replace(valid, `"context":{}`, `"context":{"well_id":"1"}`, 1),
		strings.Replace(valid, `"columns":["name"]`, `"columns":["name","name"]`, 1),
		strings.Replace(valid, `"columns":["name"]`, `"columns":["password_hash"]`, 1),
		strings.Replace(valid, `"view":"default"`, `"view":"sql"`, 1),
		strings.Replace(valid, `"schema_version":1`, `"schema_version":2`, 1),
		valid + ` {}`, strings.Replace(valid, `"format":"csv"`, `"format":"html"`, 1),
		strings.Replace(valid, `"context":{}`, `"page_size":50000,"context":{}`, 1),
	} {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest("POST", "/", strings.NewReader(raw))
		if _, e := readTableExportRequest(c, "people"); e == nil {
			t.Errorf("accepted %s", raw)
		}
	}
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest("POST", "/", strings.NewReader(valid))
	if _, e := readTableExportRequest(c, "people"); e != nil {
		t.Fatal(e)
	}
}

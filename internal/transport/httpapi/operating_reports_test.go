package httpapi

import (
	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/gin-gonic/gin"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestOperatingStrictBody(t *testing.T) {
	for _, body := range []string{`{"mode":"current","mode":"period"}`, `{"mode":"current","selection":{"well_ids":["01"]}}`, `{"mode":"current","unknown":true}`, `{"mode":"current"} {}`, `null`, `{"mode":"current","query":{"version":1,"filters":[],"sort":[],"bad":1}}`} {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest("POST", "/", strings.NewReader(body))
		c.Request.Header.Set("Content-Type", "application/json")
		var req domain.OperatingReportRequest
		if e := decodeOperatingBody(c, &req, []string{"mode"}); e == nil {
			t.Fatalf("accepted %s", body)
		}
	}
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest("POST", "/", strings.NewReader(`{"mode":"current"}`))
	c.Request.Header.Set("Content-Type", "application/json")
	var req domain.OperatingReportRequest
	if e := decodeOperatingBody(c, &req, []string{"mode"}); e != nil || req.Mode != "current" {
		t.Fatal(e)
	}
}
func TestOperatingExplicitPageAndCommandFields(t *testing.T) {
	for _, body := range []string{`{"mode":"current","page_size":0}`, `{"mode":"current","query":{"version":0,"filters":[],"sort":[]}}`} {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest("POST", "/", strings.NewReader(body))
		c.Request.Header.Set("Content-Type", "application/json")
		var req domain.OperatingReportRequest
		if e := decodeOperatingBody(c, &req, []string{"mode"}); e == nil {
			t.Fatalf("accepted %s", body)
		}
	}
}
func TestOperatingExplicitNullBounds(t *testing.T) {
	for _, body := range []string{`{"mode":"current","from":null}`, `{"mode":"period","as_of":null}`, `{"mode":"period","from":null,"to":null}`} {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest("POST", "/", strings.NewReader(body))
		c.Request.Header.Set("Content-Type", "application/json")
		var req domain.OperatingReportRequest
		if e := decodeOperatingBody(c, &req, []string{"mode"}); e == nil {
			t.Fatalf("accepted %s", body)
		}
	}
}
func TestOperatingCaseVariantKeysRejected(t *testing.T) {
	for _, body := range []string{`{"mode":"current","MODE":"period"}`, `{"mode":"current","selection":{"Search":"hidden"}}`} {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest("POST", "/", strings.NewReader(body))
		c.Request.Header.Set("Content-Type", "application/json")
		var req domain.OperatingReportRequest
		if e := decodeOperatingBody(c, &req, []string{"mode"}); e == nil {
			t.Fatalf("accepted alternate key %s", body)
		}
	}
}

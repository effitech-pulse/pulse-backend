package httpapi

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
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
func TestOperatingUnavailableObjectsShareNotFound(t *testing.T) {
	var previous string
	for _, e := range []error{domain.NewError(domain.Missing, "missing"), domain.NewPassportError(domain.Missing, "well_unavailable", "hidden", nil)} {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		writeOperatingError(c, e)
		if w.Code != 404 || !strings.Contains(w.Body.String(), `"code":"not_found"`) {
			t.Fatalf("object availability leaked: %s", w.Body.String())
		}
		if previous != "" && previous != w.Body.String() {
			t.Fatal("different errors expose existence")
		}
		previous = w.Body.String()
	}
}

func TestOperatingPageNumberWirePresenceAndType(t *testing.T) {
	for _, extra := range []string{`"page_number":null`, `"page_number":0`, `"page_number":-1`, `"page_number":1.5`, `"page_number":1.0`, `"page_number":"1"`, `"page_number":true`, `"page_number":1,"cursor":""`, `"page_number":1,"cursor":null`, `"page_number":1,"cursor":"opaque"`, `"page_number":9223372036854775808`} {
		t.Run(extra, func(t *testing.T) {
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest("POST", "/", strings.NewReader(`{"mode":"current",`+extra+`}`))
			c.Request.Header.Set("Content-Type", "application/json")
			var req domain.OperatingReportRequest
			e := decodeOperatingBody(c, &req, []string{"mode"})
			if e == nil {
				t.Fatal("invalid page metadata accepted")
			}
			writeOperatingError(c, e)
			if w.Code != 422 || !strings.Contains(w.Body.String(), `"code":"validation_error"`) {
				t.Fatalf("wrong wire error %d %s", w.Code, w.Body.String())
			}
		})
	}
	for _, body := range []string{`{"mode":"current","page_number":1}`, `{"mode":"current","cursor":""}`} {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest("POST", "/", strings.NewReader(body))
		c.Request.Header.Set("Content-Type", "application/json")
		var req domain.OperatingReportRequest
		if e := decodeOperatingBody(c, &req, []string{"mode"}); e != nil {
			t.Fatalf("valid body %s: %v", body, e)
		}
	}
}

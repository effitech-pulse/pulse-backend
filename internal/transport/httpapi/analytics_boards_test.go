package httpapi

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

type analyticsPGCancellation struct{}

func (analyticsPGCancellation) Error() string    { return "raw postgres URL SQL secret" }
func (analyticsPGCancellation) SQLState() string { return "57014" }
func TestAnalyticsErrorsUseClosedSafeCodes(t *testing.T) {
	for _, tc := range []struct {
		err    error
		status int
		code   string
	}{
		{domain.NewError(domain.Invalid, "Некорректный запрос аналитики: input_budget_exceeded"), 422, "limit_exceeded"},
		{domain.NewError(domain.Forbidden, "scope_changed"), 403, "scope_changed"},
		{analyticsPGCancellation{}, 504, "query_timeout"},
		{domain.NewError(domain.Missing, "private SQL secret"), 404, "not_found"},
		{domain.NewError("capacity", "capacity"), 429, "capacity"},
	} {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		if err := analyticsError(c, tc.err); err != nil {
			t.Fatal(err)
		}
		var body struct {
			Code string `json:"code"`
		}
		_ = json.Unmarshal(w.Body.Bytes(), &body)
		if w.Code != tc.status || body.Code != tc.code {
			t.Fatalf("want %d/%s got %d %s", tc.status, tc.code, w.Code, w.Body.String())
		}
		if strings.Contains(w.Body.String(), "SQL") || strings.Contains(w.Body.String(), "secret") {
			t.Fatal("unsafe detail")
		}
		if tc.status == 429 && w.Header().Get("Retry-After") != "1" {
			t.Fatal("missing Retry-After")
		}
	}
}
func TestAnalyticsResponseBudgetIncludesFinalEnvelope(t *testing.T) {
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	if err := analyticsRespond(c, 200, strings.Repeat("x", 2<<20), nil); err != nil {
		t.Fatal(err)
	}
	if w.Code != 422 || !strings.Contains(w.Body.String(), `"code":"limit_exceeded"`) {
		t.Fatal(w.Code, w.Body.String())
	}
}

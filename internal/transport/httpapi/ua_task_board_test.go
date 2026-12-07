package httpapi

import (
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestUATaskBoardQueryCompatibility(t *testing.T) {
	for _, tc := range []struct {
		query  string
		status int
	}{
		{"view=self&ngdu_id=-900", 0}, {"view=self&ngdu_id=0", 0}, {"view=self&ngdu_id=9223372036854775807", 0}, {"view=self&ngdu_id=-9223372036854775808", 0},
		{"view=self&ngdu_id=-0", 400}, {"view=self&ngdu_id=%2B1", 400}, {"view=self&ngdu_id=01", 400}, {"view=self&ngdu_id=9223372036854775808", 400}, {"view=self&ngdu_id=0&ngdu_id=1", 400}, {"view=self&well_search=", 400}, {"view=self&ngdu_id=%ZZ", 400}, {"view=%ZZ&ngdu_id=0", 422},
		{"view=self&ngdu_id=0&limit=101", 422}, {"view=self&ngdu_id=0&unexpected=1", 422},
	} {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest("GET", "/ua/tasks?"+tc.query, nil)
		q, _, _, e := uaTaskBoardQuery(c)
		if e == nil {
			_, e = uaPageLimit(q)
		}
		if e == nil && tc.status != 0 || e != nil && uaHTTPStatus(e) != tc.status {
			t.Errorf("%s: %v", tc.query, e)
		}
	}
}

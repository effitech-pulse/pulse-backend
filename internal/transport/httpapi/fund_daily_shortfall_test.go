package httpapi

import (
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestFundDailyStrictQuery(t *testing.T) {
	for _, query := range []string{"", "date=2026-10-24&date=2026-10-23", "date=2026-10-24&d%61te=2026-10-24", "date=2026-10-24&department_id=+1", "date=2026-10-24&department_id=-0", "date=2026-10-24&department_id=01", "date=2026-10-24&department_id=9223372036854775808", "date=2026-10-24&sort=", "date=2026-10-24&sort=up", "date=2026-10-24&extra=x", "date=2100-12-31", "date=2026-10-24&x=%zz"} {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest("GET", "/?"+query, nil)
		if _, e := fundDailyQuery(c); e == nil {
			t.Fatal(query)
		}
	}
	for _, id := range []string{"-9111", "0", "-9223372036854775808", "9223372036854775807"} {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest("GET", "/?date=2026-10-24&department_id="+id, nil)
		if _, e := fundDailyQuery(c); e != nil {
			t.Fatal(id, e)
		}
	}
}

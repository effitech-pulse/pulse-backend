package httpapi

import (
	"github.com/gin-gonic/gin"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestUAResultOpenStrictBody(t *testing.T) {
	for _, body := range []string{`{}`, `{"open_token":null}`, `{"open_token":"a","open_token":"b"}`, `{"open_token":"a","href":"https://example.com"}`, `{"open_token":17}`, `{"open_token":"a"} {}`} {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest("POST", "/ua/results/open", strings.NewReader(body))
		var v uaResultOpenDTO
		if e := decodeUAJSON(c, &v, 16384); e == nil {
			t.Fatal(body)
		}
	}
}

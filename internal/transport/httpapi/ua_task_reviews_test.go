package httpapi

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestTaskReviewBody(t *testing.T) {
	const fields = `"request_id":"bb357113-ba04-4967-a415-fd030fa838c3","submission_id":"4","expected_revision":"7",`
	for _, tc := range []struct {
		body string
		ok   bool
	}{
		{fields + `"verdict":"accepted"`, true},
		{fields + `"verdict":"returned","reason":"Исправить расчёт"`, true},
		{fields + `"verdict":"accepted","reason":"ошибка"`, false},
		{fields + `"verdict":"returned","reason":"  "`, false},
		{fields + `"verdict":"pending"`, false},
		{fields + `"verdict":"accepted","submission_id":"9"`, false},
		{`"request_id":"x","submission_id":4,"expected_revision":"7","verdict":"accepted"`, false},
	} {
		ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
		ctx.Request = httptest.NewRequest("POST", "/", strings.NewReader("{"+tc.body+"}"))
		var dto uaTaskReviewDTO
		if err := decodeUAJSON(ctx, &dto, 16384); (err == nil) != tc.ok {
			t.Errorf("body %v: %v", tc.body, err)
		}
	}
}

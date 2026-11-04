package httpapi

import (
	"bytes"
	"encoding/json"
	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestUAStrictJSON(t *testing.T) {
	for _, body := range []string{`{"request_id":"a","request_id":"b","policy_version":"v1"}`, `{"request_id":"a","policy_version":"v1","actor_id":9007199254740993}`, `{"request_id":"a","policy_version":"v1"} {}`, `{"request_id":"a","policy_version":null}`} {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest("PUT", "/", strings.NewReader(body))
		var v uaNoticeDTO
		if e := decodeUAJSON(c, &v, 16384); e == nil {
			t.Fatal(body)
		}
	}
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest("PUT", "/", strings.NewReader(strings.Repeat(" ", 16385)))
	var v uaNoticeDTO
	e := decodeUAJSON(c, &v, 16384)
	if e == nil || uaHTTPStatus(e) != 413 {
		t.Fatal(e)
	}
}
func TestUADecimalID(t *testing.T) {
	for _, raw := range []string{`9007199254740993`, `"01"`, `"0"`, `"9223372036854775808"`, `null`} {
		var id uaID
		if e := id.UnmarshalJSON([]byte(raw)); e == nil {
			t.Fatal(raw)
		}
	}
	var id uaID
	if e := id.UnmarshalJSON([]byte(`"9223372036854775807"`)); e != nil {
		t.Fatal(e)
	}
}

func TestUAOpenAPIExampleMatchesCapabilitiesDTO(t *testing.T) {
	var doc struct {
		Paths map[string]struct {
			Get struct {
				Responses map[string]struct {
					Content map[string]struct{ Example json.RawMessage }
				}
			}
		}
	}
	if e := json.Unmarshal(openAPI, &doc); e != nil {
		t.Fatal(e)
	}
	example := doc.Paths["/api/v1/ua/capabilities"].Get.Responses["200"].Content["application/json"].Example
	var v domain.UACapabilities
	d := json.NewDecoder(bytes.NewReader(example))
	d.DisallowUnknownFields()
	if e := d.Decode(&v); e != nil {
		t.Fatal(e)
	}
	if v.SchemaVersion != "ua-v1" || v.Generation != "1" || v.Tasks.Enabled || v.Collection.Token != nil || v.Retention != domain.DefaultUARetention() {
		t.Fatal(v)
	}
	raw, e := json.Marshal(v)
	if e != nil {
		t.Fatal(e)
	}
	var original, roundtrip map[string]json.RawMessage
	if e = json.Unmarshal(example, &original); e != nil {
		t.Fatal(e)
	}
	if e = json.Unmarshal(raw, &roundtrip); e != nil {
		t.Fatal(e)
	}
	if len(original) != len(roundtrip) {
		t.Fatal("DTO/example fields diverge")
	}
}

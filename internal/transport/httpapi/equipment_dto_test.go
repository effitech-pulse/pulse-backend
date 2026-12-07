package httpapi

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

func TestEquipmentFrozenHTTPFixturesForFourReaders(t *testing.T) {
	for _, surface := range []string{"upload", "manual", "file", "cohort"} {
		for _, verdict := range []string{"norm", "insufficient"} {
			t.Run(surface+"/"+verdict, func(t *testing.T) {
				b, e := os.ReadFile(filepath.Join("testdata", "equipment", surface+"-"+verdict+".json"))
				if e != nil {
					t.Fatal(e)
				}
				var value any
				var result domain.UploadResult
				switch surface {
				case "upload":
					if e = json.Unmarshal(b, &result); e != nil {
						t.Fatal(e)
					}
					value = result
				case "manual":
					var v domain.ManualCheck
					if e = json.Unmarshal(b, &v); e != nil {
						t.Fatal(e)
					}
					result = v.Result
					value = v
				case "file":
					var v fileJobResultDTO
					if e = json.Unmarshal(b, &v); e != nil {
						t.Fatal(e)
					}
					result = v.Check.Result
					value = v
				case "cohort":
					var v domain.CohortSnapshot
					if e = json.Unmarshal(b, &v); e != nil {
						t.Fatal(e)
					}
					result = *v.Outcomes[0].Result
					value = v
				}
				if domain.EquipmentDiagnosticsState(&result) != "attention" || result.Verdict != verdict {
					t.Fatal("reader fixture lost independent rule finding")
				}
				recorder := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(recorder)
				c.Request = httptest.NewRequest("GET", "/", nil)
				if e = writeJSON(c, 200, value); e != nil || recorder.Code != 200 {
					t.Fatal(e)
				}
				var httpBody any
				if e = json.Unmarshal(recorder.Body.Bytes(), &httpBody); e != nil {
					t.Fatal(e)
				}
				// Assert typed presence through the real HTTP serializer, without assuming ML sufficiency.
				m := httpBody.(map[string]any)
				if surface == "manual" {
					m = m["result"].(map[string]any)
				}
				if surface == "file" {
					m = m["check"].(map[string]any)["result"].(map[string]any)
				}
				if surface == "cohort" {
					m = m["outcomes"].([]any)[0].(map[string]any)["result"].(map[string]any)
				}
				if m["equipment_diagnostics"] == nil || m["verdict"] != verdict {
					t.Fatal("HTTP optional envelope disappeared")
				}
			})
		}
	}
}

func TestEquipmentFrozenExportRequestUsesCanonicalServerPredicate(t *testing.T) {
	b, e := os.ReadFile("testdata/equipment/query-export.json")
	if e != nil {
		t.Fatal(e)
	}
	var fixture struct {
		Method, Path string
		Body         json.RawMessage
	}
	if e = json.Unmarshal(b, &fixture); e != nil {
		t.Fatal(e)
	}
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(fixture.Method, fixture.Path, bytes.NewReader(fixture.Body))
	request, e := readTableExportRequest(c, "alerts")
	if e != nil {
		t.Fatal("published receipt rejected by actual HTTP decoder", e)
	}
	if request.Context.RunID == nil || *request.Context.RunID != 7 || len(request.Query.Filters) != 1 || request.Query.Filters[0].Field != "diagnostics" || request.Query.Filters[0].Op != "in" || string(request.Query.Filters[0].Values[0]) != `"attention"` {
		t.Fatal("server predicate receipt changed", request)
	}
}

package httpapi

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/service"
)

type uaHeaderTestStore struct{ service.UAUsageStore }

func TestUAIngestStrictEnvelopeAndBound(t *testing.T) {
	for _, body := range []string{`{"catalog_version":"ua-catalog-v1","collection_token":"a","events":[],"url":"private"}`, `{"catalog_version":"ua-catalog-v1","collection_token":"a","events":[{"event_id":"x","intent_id":"y","action_id":"wells.apply_query","stage":"use","outcome":"committed"}]}`, `{"catalog_version":"ua-catalog-v1","collection_token":"a","events":[{"event_id":"x","event_id":"z","intent_id":"y","action_id":"wells.apply_query","stage":"use"}]}`, `{"catalog_version":"ua-catalog-v1","collection_token":"a","events":null}`} {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest("POST", "/ua/intents", strings.NewReader(body))
		var v uaIntentDTO
		if e := decodeUAJSON(c, &v, 16384); e == nil {
			t.Fatal(body)
		}
	}
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest("POST", "/ua/intents", strings.NewReader(strings.Repeat(" ", 16385)))
	var v uaIntentDTO
	if e := decodeUAJSON(c, &v, 16384); e == nil || uaHTTPStatus(e) != 413 {
		t.Fatal(e)
	}
}
func TestUAIngestOptionalHeadersDoNotBlockPrimary(t *testing.T) {
	usage, e := service.NewUAUsage(&uaHeaderTestStore{}, service.UAOptions{AuthMode: "local"})
	if e != nil {
		t.Fatal(e)
	}
	s := &Server{UAUsage: usage}
	for _, headers := range []map[string]string{{}, {"X-Pulse-UA-Intent": "wrong"}, {"X-Pulse-UA-Intent": "00000000-0000-4000-8000-000000000001", "X-Pulse-UA-Token": "raw-private-token", "X-Pulse-UA-Action": "arbitrary.event"}} {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest("GET", "/wells", nil)
		for k, v := range headers {
			c.Request.Header.Set(k, v)
		}
		called := false
		fn := s.uaOrigin(func(c *gin.Context) error {
			called = true
			if _, ok := domain.CurrentUARequestOrigin(c.Request.Context()); ok {
				t.Fatal("invalid header attributed")
			}
			return nil
		}, "wells.apply_query")
		if e := fn(c); e != nil || !called {
			t.Fatal(e, called)
		}
	}
	raw := usage.HealthSnapshot()
	if raw.HeaderDropped != 2 {
		t.Fatal(raw)
	}
}

func TestUACatalogOpenAPIParity(t *testing.T) {
	raw, e := os.ReadFile("../../../api/openapi.json")
	if e != nil {
		t.Fatal(e)
	}
	var spec struct {
		Catalog struct {
			Version  string              `json:"version"`
			Features []domain.UAFeature  `json:"features"`
			Uses     []domain.UAActionID `json:"use_actions"`
			Views    []domain.UAActionID `json:"view_actions"`
		} `json:"x-ua-catalog"`
	}
	if e = json.Unmarshal(raw, &spec); e != nil {
		t.Fatal(e)
	}
	if spec.Catalog.Version != domain.UACatalogVersion || !reflect.DeepEqual(spec.Catalog.Features, domain.UAFeatures()) || !reflect.DeepEqual(spec.Catalog.Uses, domain.UAUseActions()) {
		t.Fatal("OpenAPI catalogue differs")
	}
	if len(spec.Catalog.Views) != 8 {
		t.Fatal("view catalogue")
	}
	for _, v := range spec.Catalog.Views {
		if domain.ValidateUAAction(v, domain.UAView) != nil {
			t.Fatal(v)
		}
	}
}

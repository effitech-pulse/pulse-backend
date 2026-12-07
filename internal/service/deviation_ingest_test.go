package service

import (
	"context"
	"testing"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

func TestMapTelemetryPreservesSeparateNumericSetpoint(t *testing.T) {
	now := time.Now()
	s := domain.TelemetrySource{WellField: "well", TimeField: "ts", Mappings: []domain.Mapping{{Field: "fact", Parameter: "Ped_load", Scale: 1}, {Field: "set", Parameter: "set_Underload_setting", IsSet: true, Scale: 1}}}
	got, n := MapTelemetryAt([]map[string]any{{"well": "1", "ts": now, "fact": 0., "set": 65.}}, s, now)
	if n != 0 || len(got) != 1 || got[0].Setpoints["set_Underload_setting"] == nil || *got[0].Setpoints["set_Underload_setting"] != 65 || got[0].Values["Ped_load"] == nil || *got[0].Values["Ped_load"] != 0 {
		t.Fatalf("%+v %d", got, n)
	}
	if _, ok := got[0].Values["set_Underload_setting"]; ok {
		t.Fatal("setpoint leaked into measurements")
	}
}

type ambiguousDeviationSource struct{ TelemetryStore }

func (ambiguousDeviationSource) Wells(context.Context, bool) ([]domain.Well, error) {
	id := int64(906)
	return []domain.Well{{ID: 1, UnitekID: &id}, {ID: 2, UnitekID: &id}}, nil
}
func TestDeviationSourceRejectsAmbiguousExternalIdentity(t *testing.T) {
	s := NewIntegrations(ambiguousDeviationSource{}, nil, nil)
	_, err := s.resolveSourcePoints(internalFixtureContext(), domain.TelemetrySource{WellIdentity: "unitek"}, []domain.Measurement{{WellID: "906"}})
	if err == nil {
		t.Fatal("ambiguous binding accepted")
	}
}

func TestDeviationSparseSetpointDoesNotCreateMissingFact(t *testing.T) {
	now := time.Now()
	source := domain.TelemetrySource{WellField: "w", TimeField: "t", Mappings: []domain.Mapping{{Field: "fact", Parameter: "Ped_load", Scale: 1}, {Field: "set", Parameter: "set_Underload_setting", IsSet: true, Scale: 1}}}
	points, n := MapTelemetryAt([]map[string]any{{"w": "1", "t": now, "set": 65.}}, source, now)
	if n != 0 || len(points) != 1 || len(points[0].Setpoints) != 1 {
		t.Fatalf("%+v %d", points, n)
	}
	if _, exists := points[0].Values["Ped_load"]; exists {
		t.Fatal("absent sparse fact became explicit null")
	}
}

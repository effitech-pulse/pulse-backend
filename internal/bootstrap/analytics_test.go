package bootstrap

import (
	"context"
	"testing"

	"github.com/effitech-pulse/pulse-backend/internal/adapter/parameterfile"
	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/service"
)

func TestAnalyticsInstalledSchemaEnablesLocalStored(t *testing.T) {
	schema, e := parameterfile.ParseTelemetrySchema([]byte(`{"tags":[{"alias":"4x010D F_out","displayname":"Частота","eu":"Гц","server_parameter":{"is_set":false,"coef_k":1,"coef_b":0}},{"alias":"4x0101 R_izol","server_parameter":{"is_set":false,"coef_k":1,"coef_b":0}},{"alias":"4x0102 Motor_winding_temperature","server_parameter":{"is_set":false,"coef_k":1,"coef_b":0}},{"alias":"3x0629 set_Annular_pressure","server_parameter":{"is_set":true,"coef_k":1,"coef_b":0}}]}`))
	if e != nil {
		t.Fatal(e)
	}
	c, e := (service.AnalyticsCatalog{Schema: &schema, ReadProfiles: []domain.AnalyticsReadProfile{{ID: "local_stored", InputResolution: "sample"}}}).Build(context.Background(), domain.AnalyticsAccess{Enabled: true})
	if e != nil {
		t.Fatal(e)
	}
	for _, ds := range c.Datasets {
		if ds.ID == "telemetry" {
			if ds.Availability != "available" || len(ds.Fields) != 14 || len(ds.ReadProfiles) != 1 {
				t.Fatal(ds)
			}
			return
		}
	}
	t.Fatal("missing telemetry")
}

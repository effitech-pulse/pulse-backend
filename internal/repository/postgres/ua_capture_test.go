package postgres

import (
	"encoding/hex"
	"encoding/json"
	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"testing"
	"time"
)

func TestUAOutcomeOriginRejectsMalformedOrDifferentActor(t *testing.T) {
	actor := int64(7)
	valid := domain.UAOutcomeOrigin{IntentID: "6e201904-7599-4b1c-a9a1-000000000001", SubjectID: actor, Action: "checks.submit_file", AcceptedAt: time.Now(), CohortID: "pilot", AppScope: "cohort", CohortVersion: "v1", PolicyVersion: "p1"}
	for _, mutate := range []func(*domain.UAOutcomeOrigin){func(v *domain.UAOutcomeOrigin) { v.SubjectID = 8 }, func(v *domain.UAOutcomeOrigin) { v.Action = "wells.apply_query" }, func(v *domain.UAOutcomeOrigin) { v.IntentID = "bad" }, func(v *domain.UAOutcomeOrigin) { v.PolicyVersion = "" }, func(v *domain.UAOutcomeOrigin) { v.AppScope = "research" }} {
		v := valid
		mutate(&v)
		raw, _ := json.Marshal(v)
		if uaReadOrigin(raw, &actor, "checks.submit_file") != nil {
			t.Fatal("malformed origin became personal")
		}
	}
	raw, _ := json.Marshal(valid)
	if uaReadJobOrigin(`\x`+hex.EncodeToString(raw), &actor) == nil {
		t.Fatal("PostgreSQL hexadecimal bytea lost original actor")
	}
	if uaReadJobOrigin("base64", &actor) != nil || uaReadJobOrigin(`\xzz`, &actor) != nil {
		t.Fatal("malformed bytea accepted")
	}
}

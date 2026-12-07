package bootstrap

import (
	"testing"
	"time"
)

func TestStandExternalEvidenceTTLAndIdentity(t *testing.T) {
	now := time.Date(2026, 11, 8, 18, 0, 0, 0, time.UTC)
	p := standBootstrapPlan(t)
	proof := StandSeedExternalEvidence{SchemaVersion: 1, TargetID: "265a3ee6-f68d-41b8-92f7-beac12dba324", ObservedAt: now, OperatorExecutableSHA256: stringHashForTest, RuntimeSHA256: stringHashForTest, SourceSHA256: stringHashForTest, CapabilitiesSHA256: stringHashForTest, ModelSHA256: stringHashForTest, CohortVersion: "dev100-v1", RetainedActorIDs: []int64{1, 3}}
	if e := validateStandExternal(proof, p, proof.TargetID, stringHashForTest, now); e != nil {
		t.Fatal(e)
	}
	for _, edit := range []func(*StandSeedExternalEvidence){func(v *StandSeedExternalEvidence) { v.ObservedAt = now.Add(-121 * time.Second) }, func(v *StandSeedExternalEvidence) { v.ObservedAt = now.Add(6 * time.Second) }, func(v *StandSeedExternalEvidence) { v.OperatorExecutableSHA256 = "bad" }, func(v *StandSeedExternalEvidence) { v.CohortVersion = "other" }, func(v *StandSeedExternalEvidence) { v.RetainedActorIDs = []int64{3, 1} }} {
		bad := proof
		edit(&bad)
		if e := validateStandExternal(bad, p, proof.TargetID, stringHashForTest, now); e == nil {
			t.Fatal("invalid external evidence accepted")
		}
	}
}

package postgres

import (
	"context"
	"testing"
)

func TestStandSeedDatabaseIdentityRejectsMissingOrSamePool(t *testing.T) {
	expected := StandSeedDatabaseIdentity{Database: "test", Schema: "dev_stand", LeftRole: "app", RightRole: "owner"}
	for _, pair := range [][2]*Repository{{nil, nil}, {New(nil), New(nil)}} {
		if e := ValidateStandSeedDatabaseIdentity(context.Background(), pair[0], pair[1], expected); e == nil {
			t.Fatal("missing SQL connections accepted")
		}
	}
}

func TestStandSeedApplicationGrantLayout(t *testing.T) {
	p := StandSeedApplicationProfile{TargetID: "00000000-0000-4000-8000-000000000001", PlanSHA256: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", RecipeSHA256: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"}
	grants := standApplicationGrants(p)
	for _, g := range grants {
		if g.Table == "measurement_ack" && (len(g.Update) != 0 || g.Delete) {
			t.Fatal("ACK mutation exposed")
		}
		if g.Table == "member" && (len(g.Update) != 0 || len(g.Insert) != 0 || g.Delete) {
			t.Fatal("membership mutation exposed")
		}
		if g.Table == "stand_seed_model_checkpoint" && len(g.Update) > 0 {
			t.Fatal("checkpoint mutation exposed")
		}
		if g.Table == "stand_seed_operation" && g.InsertPredicate == "" {
			t.Fatal("owner receipt keys exposed")
		}
	}
}

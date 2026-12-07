package config

import "testing"

func TestStandSeedRetentionConfiguration(t *testing.T) {
	base := Config{StandSeedTargetID: "00000000-0000-4000-8000-000000000001", DailyFlowMode: "stand_synthetic", AuthMode: "local", RBACMode: "enforce", AppScope: "cohort", CohortVersion: "stand-fleet-v1"}
	if e := ValidateStandSeedRetention(base); e != nil {
		t.Fatal(e)
	}
	for _, change := range []func(*Config){func(c *Config) { c.StandSeedTargetID = "invalid" }, func(c *Config) { c.DailyFlowMode = "off" }, func(c *Config) { c.RBACMode = "compat" }, func(c *Config) { c.CohortVersion = "dev100-v1" }} {
		c := base
		change(&c)
		if ValidateStandSeedRetention(c) == nil {
			t.Fatal("unsafe retention config accepted")
		}
	}
}

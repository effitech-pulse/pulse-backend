package config

import "testing"

func TestDailyFlowConfig(t *testing.T) {
	for _, c := range []Config{{DailyFlowMode: "dev_synthetic", AuthMode: "local", AppScope: "cohort", CohortVersion: "presentation-v1"}, {DailyFlowMode: "synthetic", AuthMode: "local", AppScope: "cohort", CohortVersion: "dev100-v1"}, {DailyFlowMode: "real"}, {DailyFlowMode: "synthetic", AuthMode: "legacy", AppScope: "cohort", CohortVersion: "presentation-v1"}, {DailyFlowMode: "synthetic", AuthMode: "local", AppScope: "research", CohortVersion: "presentation-v1"}, {DailyFlowMode: "synthetic", AuthMode: "local", AppScope: "cohort", CohortVersion: "other"}} {
		if e := ValidateDailyFlow(c); e == nil {
			t.Fatal(c)
		}
	}
	for _, c := range []Config{{DailyFlowMode: "dev_synthetic", AuthMode: "local", AppScope: "cohort", CohortVersion: "dev100-v1"}, {DailyFlowMode: "off"}, {DailyFlowMode: "synthetic", AuthMode: "local", AppScope: "cohort", CohortVersion: "presentation-v1"}} {
		if e := ValidateDailyFlow(c); e != nil {
			t.Fatal(e)
		}
	}
}

func TestStandDailyFlowConfig(t *testing.T) {
	c := Config{DailyFlowMode: "stand_synthetic", AuthMode: "local", AppScope: "cohort", CohortVersion: "stand-fleet-v1", StandSeedTargetID: "09bfe3aa-4bc9-49dc-beb3-c919d5df05b8", StandSeedRecipeSHA256: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}
	if e := ValidateDailyFlow(c); e != nil {
		t.Fatal(e)
	}
	for _, change := range []func(*Config){func(c *Config) { c.AuthMode = "legacy" }, func(c *Config) { c.AppScope = "research" }, func(c *Config) { c.CohortVersion = "dev100-v1" }, func(c *Config) { c.StandSeedTargetID = "" }, func(c *Config) { c.StandSeedRecipeSHA256 = "" }} {
		invalid := c
		change(&invalid)
		if e := ValidateDailyFlow(invalid); e == nil {
			t.Fatal("invalid stand daily accepted", invalid)
		}
	}
}

func TestStandTelemetryDailyFlowConfig(t *testing.T) {
	stand := Config{DailyFlowMode: "stand_telemetry", AuthMode: "local", AppScope: "research", RBACMode: "enforce"}
	if err := ValidateDailyFlow(stand); err != nil {
		t.Fatal(err)
	}
	for _, change := range []func(*Config){
		func(c *Config) { c.AuthMode = "legacy" },
		func(c *Config) { c.AppScope = "cohort" },
		func(c *Config) { c.RBACMode = "compat" },
	} {
		c := stand
		change(&c)
		if err := ValidateDailyFlow(c); err == nil {
			t.Fatalf("unexpected stand telemetry profile accepted: %+v", c)
		}
	}
}

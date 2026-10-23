package config

import (
	"encoding/base64"
	"strings"
	"testing"
)

func TestAnalyticsBuilderRequiresDedicatedSigningSecret(t *testing.T) {
	t.Setenv("APP_SCOPE", "research")
	t.Setenv("AUTH_MODE", "legacy")
	t.Setenv("ANALYTICS_BUILDER_ENABLED", "false")
	t.Setenv("ANALYTICS_CONTEXT_SECRET", "")
	cfg, err := Load()
	if err != nil || cfg.AnalyticsBuilderEnabled {
		t.Fatal(cfg.AnalyticsBuilderEnabled, err)
	}
	t.Setenv("ANALYTICS_BUILDER_ENABLED", "true")
	for _, secret := range []string{"", "invalid", base64.StdEncoding.EncodeToString([]byte(strings.Repeat("a", 31)))} {
		t.Setenv("ANALYTICS_CONTEXT_SECRET", secret)
		if _, err = Load(); err == nil {
			t.Fatal("accepted invalid secret")
		}
	}
	t.Setenv("ANALYTICS_CONTEXT_SECRET", base64.StdEncoding.EncodeToString([]byte(strings.Repeat("a", 32))))
	cfg, err = Load()
	if err != nil || !cfg.AnalyticsBuilderEnabled {
		t.Fatal(err)
	}
}

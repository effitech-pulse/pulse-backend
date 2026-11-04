package domain

import (
	"reflect"
	"testing"
)

func TestUACatalogExactFeaturesAndActions(t *testing.T) {
	want := []UAFeature{"wells", "well_card", "telemetry", "risks", "checks", "reviews", "equipment_passport", "ua_tasks"}
	if !reflect.DeepEqual(UAFeatures(), want) {
		t.Fatal(UAFeatures())
	}
	uses := []UAActionID{"wells.apply_query", "wells.open_card", "wells.export", "well_card.open_tab", "well_card.save_metadata", "well_card.archive", "well_card.restore", "telemetry.apply", "telemetry.compare", "risks.select_run", "risks.apply_query", "risks.open_explanation", "risks.export", "checks.submit_period", "checks.submit_file", "checks.open_saved", "reviews.save_check", "reviews.save_alert", "reviews.save_file", "equipment_passport.open_history", "equipment_passport.preview_manual", "equipment_passport.preview_xlsx", "equipment_passport.commit", "equipment_passport.export", "ua_tasks.create", "ua_tasks.start", "ua_tasks.complete", "ua_tasks.cancel", "ua_tasks.reopen", "ua_tasks.reassign", "ua_tasks.edit", "ua_tasks.link", "ua_tasks.unlink"}
	if !reflect.DeepEqual(UAUseActions(), uses) || len(uses) != 33 {
		t.Fatal(UAUseActions())
	}
	for _, action := range uses {
		if ValidateUAAction(action, UAUse) != nil || ValidateUAAction(action, UAView) == nil {
			t.Fatal(action)
		}
	}
	for _, feature := range want {
		if ValidateUAAction(UAActionID(string(feature)+".view"), UAView) != nil {
			t.Fatal(feature)
		}
	}
	for _, action := range []UAActionID{"work_records.create", "checks.committed", "telemetry.raw_url", "arbitrary.event", "wells.view"} {
		if ValidateUAAction(action, UAUse) == nil {
			t.Fatal(action)
		}
	}
	copy := UAFeatures()
	copy[0] = "arbitrary"
	if UAFeatures()[0] != "wells" {
		t.Fatal("mutable catalogue")
	}
}

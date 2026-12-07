package domain

import (
	"reflect"
	"slices"
	"sync"
	"testing"
)

func uaEligibilityAllAvailable() UAEligibilityInput {
	return UAEligibilityInput{
		Authorization: AuthorizationSnapshot{Active: true, Permissions: []Permission{"wells.read", "telemetry.read", "risks.read", "checks.read", "checks.review", "equipment_passports.read", UATasksSelf}},
		Personal:      true, Enrolled: true, PolicyApproved: true, Collection: true, VisibleWell: true,
		Sources: UASourceCapabilities{Wells: true, Telemetry: true, Risks: true, PeriodChecks: true, EquipmentPassport: true, Tasks: true},
	}
}

func TestUAEligibilityAllFeaturesInCatalogOrder(t *testing.T) {
	in := uaEligibilityAllAvailable()
	got := EvaluateUAEligibility(in)
	want := []UAFeatureEligibility{
		{Feature: "wells", Available: true, Reason: "available"},
		{Feature: "well_card", Available: true, Reason: "available"},
		{Feature: "telemetry", Available: true, Reason: "available"},
		{Feature: "risks", Available: true, Reason: "available"},
		{Feature: "checks", Available: true, Reason: "available"},
		{Feature: "reviews", Available: true, Reason: "available"},
		{Feature: "equipment_passport", Available: true, Reason: "available"},
		{Feature: "ua_tasks", Available: true, Reason: "available"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("eligibility = %+v, want %+v", got, want)
	}
	for i, feature := range UAFeatures() {
		if got[i].Feature != feature {
			t.Fatalf("catalog order at %d: %s != %s", i, got[i].Feature, feature)
		}
	}
}

func TestUAEligibilityCommonFailuresOrdered(t *testing.T) {
	cases := []struct {
		name   string
		input  UAEligibilityInput
		reason string
	}{
		{"personal before every other failure", UAEligibilityInput{}, "personal_required"},
		{"inactive before enrollment", UAEligibilityInput{Personal: true}, "inactive"},
		{"enrollment before policy", UAEligibilityInput{Personal: true, Authorization: AuthorizationSnapshot{Active: true}}, "not_enrolled"},
		{"policy before collection", UAEligibilityInput{Personal: true, Enrolled: true, Authorization: AuthorizationSnapshot{Active: true}}, "policy_required"},
		{"collection before source", UAEligibilityInput{Personal: true, Enrolled: true, PolicyApproved: true, Authorization: AuthorizationSnapshot{Active: true}}, "collection_off"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) { assertUAEligibilityAllUnavailable(t, EvaluateUAEligibility(tc.input), tc.reason) })
	}
}

func assertUAEligibilityAllUnavailable(t *testing.T, got []UAFeatureEligibility, reason string) {
	t.Helper()
	if len(got) != 8 {
		t.Fatalf("missing feature rows: %+v", got)
	}
	for i, feature := range UAFeatures() {
		if got[i] != (UAFeatureEligibility{Feature: feature, Available: false, Reason: reason}) {
			t.Fatalf("feature %s: %+v, want unavailable %s", feature, got[i], reason)
		}
	}
}

func TestUAEligibilityInvalidAuthorizationFailsClosed(t *testing.T) {
	for _, tc := range []struct {
		name string
		auth AuthorizationSnapshot
	}{
		{"unknown permission", AuthorizationSnapshot{Active: true, Permissions: []Permission{"wells.read", "unknown.permission"}}},
		{"malformed organization", AuthorizationSnapshot{Active: true, Permissions: []Permission{"wells.read"}, Organization: &OrganizationScope{Kind: "department"}}},
		{"inactive despite permissions", AuthorizationSnapshot{Permissions: []Permission{"wells.read"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := uaEligibilityAllAvailable()
			in.Authorization = tc.auth
			assertUAEligibilityAllUnavailable(t, EvaluateUAEligibility(in), "inactive")
		})
	}
}

func assertUAEligibilityFeature(t *testing.T, got []UAFeatureEligibility, feature UAFeature, available bool, reason string) {
	t.Helper()
	for _, row := range got {
		if row.Feature == feature {
			if row.Available != available || row.Reason != reason {
				t.Fatalf("%s = %+v, want available=%v reason=%s", feature, row, available, reason)
			}
			return
		}
	}
	t.Fatalf("feature %s missing: %+v", feature, got)
}

func TestUAEligibilitySourceScopePermissionPrecedence(t *testing.T) {
	in := uaEligibilityAllAvailable()
	in.Sources = UASourceCapabilities{}
	in.VisibleWell = false
	in.Authorization.Permissions = nil
	assertUAEligibilityAllUnavailable(t, EvaluateUAEligibility(in), "source_off")
	in.Sources = uaEligibilityAllAvailable().Sources
	got := EvaluateUAEligibility(in)
	for _, feature := range []UAFeature{"wells", "well_card", "telemetry", "risks", "checks", "reviews", "equipment_passport"} {
		assertUAEligibilityFeature(t, got, feature, false, "scope_empty")
	}
	assertUAEligibilityFeature(t, got, "ua_tasks", false, "permission_required")
	in.VisibleWell = true
	assertUAEligibilityAllUnavailable(t, EvaluateUAEligibility(in), "permission_required")
}

func TestUAEligibilityFeatureVariants(t *testing.T) {
	cases := []struct {
		name        string
		feature     UAFeature
		sources     UASourceCapabilities
		permissions []Permission
		manage      bool
		available   bool
	}{
		{name: "wells read", feature: "wells", sources: UASourceCapabilities{Wells: true}, permissions: []Permission{"wells.read"}, available: true},
		{name: "card shares wells source", feature: "well_card", sources: UASourceCapabilities{Wells: true}, permissions: []Permission{"wells.read"}, available: true},
		{name: "telemetry read", feature: "telemetry", sources: UASourceCapabilities{Telemetry: true}, permissions: []Permission{"wells.read", "telemetry.read"}, available: true},
		{name: "telemetry prerequisite required", feature: "telemetry", sources: UASourceCapabilities{Telemetry: true}, permissions: []Permission{"telemetry.read"}},
		{name: "risks read", feature: "risks", sources: UASourceCapabilities{Risks: true}, permissions: []Permission{"wells.read", "risks.read"}, available: true},
		{name: "risks prerequisite required", feature: "risks", sources: UASourceCapabilities{Risks: true}, permissions: []Permission{"risks.read"}},
		{name: "Q1 off period works", feature: "checks", sources: UASourceCapabilities{PeriodChecks: true}, permissions: []Permission{"wells.read", "checks.read"}, available: true},
		{name: "Q1 alone works", feature: "checks", sources: UASourceCapabilities{FileChecks: true}, permissions: []Permission{"wells.read", "filechecks.read"}, available: true},
		{name: "period prerequisite required", feature: "checks", sources: UASourceCapabilities{PeriodChecks: true}, permissions: []Permission{"checks.read"}},
		{name: "Q1 prerequisite required", feature: "checks", sources: UASourceCapabilities{FileChecks: true}, permissions: []Permission{"filechecks.read"}},
		{name: "period permission cannot open disabled period", feature: "checks", sources: UASourceCapabilities{FileChecks: true}, permissions: []Permission{"wells.read", "checks.read"}},
		{name: "file permission cannot open disabled Q1", feature: "checks", sources: UASourceCapabilities{PeriodChecks: true}, permissions: []Permission{"wells.read", "filechecks.read"}},
		{name: "period review", feature: "reviews", sources: UASourceCapabilities{PeriodChecks: true}, permissions: []Permission{"wells.read", "checks.read", "checks.review"}, available: true},
		{name: "alert review", feature: "reviews", sources: UASourceCapabilities{Risks: true}, permissions: []Permission{"wells.read", "risks.read", "alerts.read", "alerts.review"}, available: true},
		{name: "Q1 review", feature: "reviews", sources: UASourceCapabilities{FileChecks: true}, permissions: []Permission{"wells.read", "filechecks.read", "filechecks.review"}, available: true},
		{name: "review period prerequisite required", feature: "reviews", sources: UASourceCapabilities{PeriodChecks: true}, permissions: []Permission{"wells.read", "checks.review"}},
		{name: "review alert prerequisite required", feature: "reviews", sources: UASourceCapabilities{Risks: true}, permissions: []Permission{"wells.read", "alerts.read", "alerts.review"}},
		{name: "review file prerequisite required", feature: "reviews", sources: UASourceCapabilities{FileChecks: true}, permissions: []Permission{"wells.read", "filechecks.review"}},
		{name: "review permission bound to source", feature: "reviews", sources: UASourceCapabilities{Risks: true}, permissions: []Permission{"wells.read", "checks.read", "checks.review", "filechecks.read", "filechecks.review"}},
		{name: "read-only passport eligible", feature: "equipment_passport", sources: UASourceCapabilities{EquipmentPassport: true}, permissions: []Permission{"wells.read", "equipment_passports.read"}, available: true},
		{name: "passport prerequisite required", feature: "equipment_passport", sources: UASourceCapabilities{EquipmentPassport: true}, permissions: []Permission{"equipment_passports.read"}},
		{name: "task self without manager grant", feature: "ua_tasks", sources: UASourceCapabilities{Tasks: true}, permissions: []Permission{UATasksSelf}, available: true},
		{name: "task manager explicit grant", feature: "ua_tasks", sources: UASourceCapabilities{Tasks: true}, permissions: []Permission{UAWorkEmployeeRead, UATasksEmployeeManage}, manage: true, available: true},
		{name: "manager flag cannot grant permission", feature: "ua_tasks", sources: UASourceCapabilities{Tasks: true}, manage: true},
		{name: "manager permission requires employee scope grant", feature: "ua_tasks", sources: UASourceCapabilities{Tasks: true}, permissions: []Permission{UAWorkEmployeeRead, UATasksEmployeeManage}},
		{name: "manager permission prerequisite required", feature: "ua_tasks", sources: UASourceCapabilities{Tasks: true}, permissions: []Permission{UATasksEmployeeManage}, manage: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := uaEligibilityAllAvailable()
			in.Sources = tc.sources
			in.Authorization.Permissions = tc.permissions
			in.CanManageTasks = tc.manage
			reason := "permission_required"
			if tc.available {
				reason = "available"
			}
			assertUAEligibilityFeature(t, EvaluateUAEligibility(in), tc.feature, tc.available, reason)
		})
	}
}

func TestUAEligibilityTasksDoNotRequireVisibleWell(t *testing.T) {
	in := uaEligibilityAllAvailable()
	in.VisibleWell = false
	for _, permissions := range [][]Permission{{UATasksSelf}, {UAWorkEmployeeRead, UATasksEmployeeManage}} {
		in.Authorization.Permissions = permissions
		in.CanManageTasks = true
		got := EvaluateUAEligibility(in)
		assertUAEligibilityFeature(t, got, "ua_tasks", true, "available")
		assertUAEligibilityFeature(t, got, "wells", false, "scope_empty")
	}
}

func TestUAEligibilityRoleNamesNeverGrantPermissions(t *testing.T) {
	in := uaEligibilityAllAvailable()
	in.CanManageTasks = true
	in.Authorization.Permissions = nil
	in.Authorization.Assignments = AccessAssignments{Roles: []AccessRoleSummary{{Name: "admin"}, {Name: "manager"}, {Name: "reader"}}}
	in.Authorization.Sources = map[Permission][]PermissionSource{
		"wells.read":          {{RoleName: "admin"}},
		UATasksEmployeeManage: {{RoleName: "manager"}},
	}
	assertUAEligibilityAllUnavailable(t, EvaluateUAEligibility(in), "permission_required")
}

func TestUAEligibilityIndependentDeterministicResults(t *testing.T) {
	in := uaEligibilityAllAvailable()
	permissions := slices.Clone(in.Authorization.Permissions)
	want := EvaluateUAEligibility(in)
	first := EvaluateUAEligibility(in)
	first[0].Feature = "changed"
	first[0].Available = false
	first[0].Reason = "changed"
	if got := EvaluateUAEligibility(in); !reflect.DeepEqual(got, want) {
		t.Fatalf("result reused mutable storage: %+v", got)
	}
	if !slices.Equal(in.Authorization.Permissions, permissions) {
		t.Fatal("input permissions changed")
	}
	if got := UAFeatures(); got[0] != "wells" {
		t.Fatalf("catalog mutated: %+v", got)
	}
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got := EvaluateUAEligibility(in)
			if !reflect.DeepEqual(got, want) {
				t.Errorf("nondeterministic result: %+v", got)
			}
			got[0].Reason = "local mutation"
		}()
	}
	wg.Wait()
	if !slices.Equal(in.Authorization.Permissions, permissions) {
		t.Fatal("concurrent calls changed permissions")
	}
}

func TestUAEligibilityUnavailableFieldsDoNotInferWellScope(t *testing.T) {
	in := uaEligibilityAllAvailable()
	// Caller-provided VisibleWell is authoritative even with global organization.
	in.Authorization.Organization = &OrganizationScope{Kind: "organization"}
	in.VisibleWell = false
	got := EvaluateUAEligibility(in)
	for _, feature := range []UAFeature{"wells", "well_card", "telemetry", "risks", "checks", "reviews", "equipment_passport"} {
		assertUAEligibilityFeature(t, got, feature, false, "scope_empty")
	}
	assertUAEligibilityFeature(t, got, "ua_tasks", true, "available")
}

func TestUAEligibilityEnabledVariantCanUseIndependentFallback(t *testing.T) {
	cases := []struct {
		name        string
		feature     UAFeature
		sources     UASourceCapabilities
		permissions []Permission
	}{
		{"checks fallback to file", "checks", UASourceCapabilities{PeriodChecks: true, FileChecks: true}, []Permission{"wells.read", "filechecks.read"}},
		{"reviews fallback to alert", "reviews", UASourceCapabilities{PeriodChecks: true, Risks: true, FileChecks: true}, []Permission{"wells.read", "risks.read", "alerts.read", "alerts.review"}},
		{"reviews fallback to file", "reviews", UASourceCapabilities{PeriodChecks: true, Risks: true, FileChecks: true}, []Permission{"wells.read", "filechecks.read", "filechecks.review"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := uaEligibilityAllAvailable()
			in.Sources = tc.sources
			in.Authorization.Permissions = tc.permissions
			assertUAEligibilityFeature(t, EvaluateUAEligibility(in), tc.feature, true, "available")
		})
	}
}

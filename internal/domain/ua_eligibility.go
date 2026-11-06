package domain

// UASourceCapabilities содержит доверенные серверные gates предметных источников.
type UASourceCapabilities struct {
	Wells             bool
	Telemetry         bool
	Risks             bool
	PeriodChecks      bool
	FileChecks        bool
	EquipmentPassport bool
	Tasks             bool
}

// UAEligibilityInput — текущие серверные факты доступности. VisibleWell и
// CanManageTasks уже проверены вызывающим кодом в его предметной области.
// Подтверждение notice намеренно не входит в denominator eligibility.
type UAEligibilityInput struct {
	Authorization  AuthorizationSnapshot
	Personal       bool
	Enrolled       bool
	PolicyApproved bool
	Collection     bool
	VisibleWell    bool
	CanManageTasks bool
	Sources        UASourceCapabilities
}

type UAFeatureEligibility struct {
	Feature   UAFeature
	Available bool
	Reason    string
}

// EvaluateUAEligibility возвращает независимый детерминированный результат для
// полного каталога. Он не выполняет lookup, не выводит grants из имени роли и
// не проверяет notice: ingest/capture применяют собственный notice gate.
func EvaluateUAEligibility(in UAEligibilityInput) []UAFeatureEligibility {
	reason := "available"
	switch {
	case !in.Personal:
		reason = "personal_required"
	case !in.Authorization.Active || in.Authorization.Require() != nil:
		reason = "inactive"
	case !in.Enrolled:
		reason = "not_enrolled"
	case !in.PolicyApproved:
		reason = "policy_required"
	case !in.Collection:
		reason = "collection_off"
	}
	features := UAFeatures()
	out := make([]UAFeatureEligibility, 0, len(features))
	for _, feature := range features {
		featureReason := reason
		if featureReason == "available" {
			source, permission := uaFeatureEligibilityRequirements(in, feature)
			switch {
			case !source:
				featureReason = "source_off"
			case feature != "ua_tasks" && !in.VisibleWell:
				featureReason = "scope_empty"
			case !permission:
				featureReason = "permission_required"
			}
		}
		out = append(out, UAFeatureEligibility{Feature: feature, Available: featureReason == "available", Reason: featureReason})
	}
	return out
}

func uaFeatureEligibilityRequirements(in UAEligibilityInput, feature UAFeature) (source, permission bool) {
	auth := in.Authorization
	sources := in.Sources
	switch feature {
	case "wells", "well_card":
		return sources.Wells, auth.Require("wells.read") == nil
	case "telemetry":
		return sources.Telemetry, auth.Require("telemetry.read") == nil
	case "risks":
		return sources.Risks, auth.Require("risks.read") == nil
	case "checks":
		return sources.PeriodChecks || sources.FileChecks,
			sources.PeriodChecks && auth.Require("checks.read") == nil || sources.FileChecks && auth.Require("filechecks.read") == nil
	case "reviews":
		return sources.PeriodChecks || sources.Risks || sources.FileChecks,
			sources.PeriodChecks && auth.Require("checks.review") == nil || sources.Risks && auth.Require("alerts.review") == nil || sources.FileChecks && auth.Require("filechecks.review") == nil
	case "equipment_passport":
		return sources.EquipmentPassport, auth.Require("equipment_passports.read") == nil
	case "ua_tasks":
		return sources.Tasks, auth.Require(UATasksSelf) == nil || in.CanManageTasks && auth.Require(UATasksEmployeeManage) == nil
	default:
		return false, false
	}
}

package grpcml

import (
	"github.com/effitech-pulse/pulse-backend/internal/domain"
	pb "github.com/effitech-pulse/pulse-contracts/gen/go/pulse/ml/v1"
)

func mapEquipmentDiagnosticInputIdentity(m *pb.EquipmentDiagnosticInputIdentity) *domain.EquipmentDiagnosticInputIdentity {
	if m == nil {
		return nil
	}
	out := &domain.EquipmentDiagnosticInputIdentity{
		InputSHA256:          m.InputSha256,
		InputKind:            m.InputKind,
		InputSnapshotID:      m.InputSnapshotId,
		SourceManifestSHA256: m.SourceManifestSha256,
		ComputedAt:           m.ComputedAt,
		AsOf:                 m.AsOf,
		WindowStart:          m.WindowStart,
		WindowEnd:            m.WindowEnd,
	}
	return out
}
func mapInsulationEvidence(m *pb.InsulationEvidence) *domain.InsulationEvidence {
	if m == nil {
		return nil
	}
	out := &domain.InsulationEvidence{
		TotalRows:             m.TotalRows,
		ValidRRows:            m.ValidRRows,
		ValidIRows:            m.ValidIRows,
		MinRKohm:              m.MinRKohm,
		MaxIDisbalancePercent: m.MaxIDisbalancePercent,
	}
	return out
}
func mapVfdEvidence(m *pb.VfdEvidence) *domain.VFDEvidence {
	if m == nil {
		return nil
	}
	out := &domain.VFDEvidence{
		TotalRows:         m.TotalRows,
		VoltageAvailable:  m.VoltageAvailable,
		PhaseAvailable:    m.PhaseAvailable,
		ValidURows:        m.ValidURows,
		ValidPhaseRows:    m.ValidPhaseRows,
		UAbove10Rows:      m.UAbove_10Rows,
		UAbove5Rows:       m.UAbove_5Rows,
		PhaseAbove010Rows: m.PhaseAbove_0_10Rows,
		MaxUPercent:       m.MaxUPercent,
		FracUAbove10:      m.FracUAbove_10,
		FracUAbove5:       m.FracUAbove_5,
		MaxPhaseRatio:     m.MaxPhaseRatio,
		FracPhaseAbove010: m.FracPhaseAbove_0_10,
	}
	return out
}
func mapEquipmentFinding(m *pb.EquipmentFinding) *domain.EquipmentFinding {
	if m == nil {
		return nil
	}
	out := &domain.EquipmentFinding{
		DetectorID:         m.DetectorId,
		Severity:           m.Severity,
		StableCode:         m.StableCode,
		AssessmentValidity: m.AssessmentValidity,
	}
	switch e := m.Evidence.(type) {
	case *pb.EquipmentFinding_Insulation:
		out.Insulation = mapInsulationEvidence(e.Insulation)
	case *pb.EquipmentFinding_Vfd:
		out.VFD = mapVfdEvidence(e.Vfd)
	}
	return out
}
func mapEquipmentQualityEvidence(m *pb.EquipmentQualityEvidence) *domain.EquipmentQualityEvidence {
	if m == nil {
		return nil
	}
	out := &domain.EquipmentQualityEvidence{
		Code:                    m.Code,
		Validity:                m.Validity,
		TotalRows:               m.TotalRows,
		RecordRows:              m.RecordRows,
		SilenceFraction:         m.SilenceFraction,
		MaxGapMinutes:           m.MaxGapMinutes,
		SilenceThresholdMinutes: m.SilenceThresholdMinutes,
		RunningSpanMinutes:      m.RunningSpanMinutes,
		SpanMinutes:             m.SpanMinutes,
	}
	return out
}
func mapWindowSamplingEvidence(m *pb.WindowSamplingEvidence) *domain.WindowSamplingEvidence {
	if m == nil {
		return nil
	}
	out := &domain.WindowSamplingEvidence{
		TotalRows:          m.TotalRows,
		Denominator:        m.Denominator,
		ObservedStart:      m.ObservedStart,
		ObservedEnd:        m.ObservedEnd,
		MinIntervalSeconds: m.MinIntervalSeconds,
		MaxIntervalSeconds: m.MaxIntervalSeconds,
	}
	return out
}
func mapEquipmentDiagnostics(m *pb.EquipmentDiagnostics) *domain.EquipmentDiagnostics {
	if m == nil {
		return nil
	}
	out := &domain.EquipmentDiagnostics{
		SchemaVersion:             m.SchemaVersion,
		PolicyID:                  m.PolicyId,
		PolicySHA256:              m.PolicySha256,
		PreprocessingRecipeSHA256: m.PreprocessingRecipeSha256,
		SourceKind:                m.SourceKind,
		Identity:                  mapEquipmentDiagnosticInputIdentity(m.Identity),
		AssessmentValidity:        m.AssessmentValidity,
		Sampling:                  mapWindowSamplingEvidence(m.Sampling),
	}
	for _, v := range m.Equipment {
		out.Equipment = append(out.Equipment, mapEquipmentFinding(v))
	}
	for _, v := range m.Quality {
		out.Quality = append(out.Quality, mapEquipmentQualityEvidence(v))
	}
	return out
}

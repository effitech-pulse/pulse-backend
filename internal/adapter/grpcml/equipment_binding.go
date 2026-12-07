package grpcml

import (
	"context"
	"strings"

	"google.golang.org/protobuf/types/known/emptypb"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

// admitEquipment проверяет capability actual peer и привязку к отправленному input.
// Ошибка Health отключает только diagnostics; RPC/binary result остаются прежними.
func (c *GRPCClient) admitEquipment(ctx context.Context, r *domain.UploadResult, inputSHA, kind, source string, snapshot *string, sourceSHA string) {
	if r.EquipmentDiagnostics == nil {
		return
	}
	d := r.EquipmentDiagnostics
	match := func(a, b string) bool { return strings.TrimPrefix(a, "sha256:") == strings.TrimPrefix(b, "sha256:") }
	sameSnapshot := snapshot == nil && d.Identity.InputSnapshotID == nil || snapshot != nil && d.Identity.InputSnapshotID != nil && *snapshot == *d.Identity.InputSnapshotID
	if !sameSnapshot || !match(d.Identity.InputSHA256, inputSHA) || d.Identity.InputKind != kind || r.Provenance.InputKind != source || sourceSHA != "" && !match(d.Identity.SourceManifestSHA256, sourceSHA) {
		r.EquipmentDiagnostics = nil
		return
	}
	health, err := c.stub.Health(ctx, &emptypb.Empty{})
	if err != nil || health.EquipmentPolicySha256 == nil || !match(*health.EquipmentPolicySha256, domain.EquipmentPolicySHA256) {
		r.EquipmentDiagnostics = nil
		return
	}
	for _, capability := range health.Capabilities {
		if capability == domain.EquipmentCapability {
			return
		}
	}
	r.EquipmentDiagnostics = nil
}

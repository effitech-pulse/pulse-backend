package grpcml

import (
	"context"
	"encoding/json"
	"github.com/effitech-pulse/pulse-backend/internal/domain"
	pb "github.com/effitech-pulse/pulse-contracts/gen/go/pulse/ml/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/types/known/emptypb"
	"os"
	"reflect"
	"testing"
)

func TestTypedEquipmentMappingPreservesZeroAndIndependentAlarm(t *testing.T) {
	b, e := os.ReadFile("../../domain/testdata/equipment_norm_alarm.json")
	if e != nil {
		t.Fatal(e)
	}
	var p pb.UploadResponse
	if e = protojson.Unmarshal(b, &p); e != nil {
		t.Fatal(e)
	}
	r := uploadFromProto(&p)
	if domain.EquipmentDiagnosticsState(&r) != "attention" || r.Verdict != "norm" {
		t.Fatal("typed envelope lost")
	}
	v := r.EquipmentDiagnostics.Equipment[1].VFD
	if v.FracUAbove10 == nil || *v.FracUAbove10 != 0 {
		t.Fatal("explicit zero lost")
	}
	p.EquipmentDiagnostics.Identity.InputSnapshotId = new(string)
	invalid := uploadFromProto(&p)
	if invalid.EquipmentDiagnostics != nil || invalid.Verdict != r.Verdict || invalid.LatestRisk != r.LatestRisk {
		t.Fatal("invalid diagnostics changed binary")
	}
	p.EquipmentDiagnostics = nil
	legacy := uploadFromProto(&p)
	binary := r
	binary.EquipmentDiagnostics = nil
	if !reflect.DeepEqual(binary, legacy) || !reflect.DeepEqual(binary, invalid) {
		t.Fatal("additive envelope changed legacy binary fields")
	}
	b, _ = json.Marshal(legacy)
	var body map[string]json.RawMessage
	_ = json.Unmarshal(b, &body)
	if _, ok := body["equipment_diagnostics"]; ok {
		t.Fatal("old response invented diagnostics")
	}
}

type equipmentHealthServer struct {
	pb.UnimplementedMLServiceServer
	capability bool
	policy     string
	failed     bool
}

func (s equipmentHealthServer) Health(context.Context, *emptypb.Empty) (*pb.HealthResponse, error) {
	if s.failed {
		return nil, status.Error(codes.Unavailable, "test")
	}
	caps := []string{}
	if s.capability {
		caps = append(caps, domain.EquipmentCapability)
	}
	return &pb.HealthResponse{Capabilities: caps, EquipmentPolicySha256: &s.policy}, nil
}
func TestEquipmentCapabilityAndActualInputLock(t *testing.T) {
	for _, test := range []struct {
		name                        string
		capable, failed, wrongInput bool
		policy                      string
		want                        bool
	}{
		{"supported", true, false, false, domain.EquipmentPolicySHA256, true},
		{"old peer", false, false, false, domain.EquipmentPolicySHA256, false},
		{"health error", true, true, false, domain.EquipmentPolicySHA256, false},
		{"wrong policy", true, false, false, "sha256:unknown", false},
		{"wrong actual input", true, false, true, domain.EquipmentPolicySHA256, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			client := grpcTestClient(t, equipmentHealthServer{capability: test.capable, failed: test.failed, policy: test.policy})
			b, _ := os.ReadFile("../../domain/testdata/equipment_norm_alarm.json")
			var r domain.UploadResult
			if e := json.Unmarshal(b, &r); e != nil {
				t.Fatal(e)
			}
			input := r.EquipmentDiagnostics.Identity.InputSHA256
			if test.wrongInput {
				input = "sha256:other"
			}
			ctx, finish := client.begin(context.Background(), "Upload")
			defer finish(nil)
			client.admitEquipment(ctx, &r, input, "raw_csv", "uploaded_file", nil, "")
			if (r.EquipmentDiagnostics != nil) != test.want || r.Verdict != "norm" {
				t.Fatal("capability/input lock or binary result changed")
			}
		})
	}
}

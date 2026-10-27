package postgres

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

// initializeDevLiveCheckpoint меняет только начальную metadata в общей транзакции
// подготовки. Принятые измерения всегда публикует обычный Connector.
func initializeDevLiveCheckpoint(ctx context.Context, tx pgx.Tx, target, recipe string, cutoff time.Time, b domain.DevLiveConnectorBinding) error {
	if b.SourceID == "" || b.ProfileVersion < 1 {
		return fmt.Errorf("exact Connector source/profile required")
	}
	var raw []byte
	var checkpoint *time.Time
	var busy, archived bool
	e := tx.QueryRow(ctx, `SELECT config,last_measured,lease_until>=clock_timestamp() OR EXISTS(SELECT 1 FROM collection_job_source_hold WHERE source_id=telemetry_source.id),archived_at IS NOT NULL FROM dev_stand.telemetry_source WHERE id=$1 FOR UPDATE`, b.SourceID).Scan(&raw, &checkpoint, &busy, &archived)
	if e != nil {
		return fmt.Errorf("exact Connector source unavailable: %w", e)
	}
	var source domain.TelemetrySource
	if e = json.Unmarshal(raw, &source); e != nil {
		return fmt.Errorf("invalid Connector profile")
	}
	if archived || source.ID != b.SourceID || source.ProfileVersion != b.ProfileVersion || !devLiveConnectorProfile(source) {
		return fmt.Errorf("exact live Connector profile required")
	}
	// A populated cursor belongs to operational ingestion and is never changed.
	if checkpoint != nil {
		return nil
	}
	if busy || source.Status != "paused" {
		return fmt.Errorf("paused idle Connector required for initial checkpoint")
	}
	var accepted bool
	if e = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM dev_stand.telemetry_collection_log WHERE source_id=$1 AND accepted>0) OR EXISTS(SELECT 1 FROM dev_stand.telemetry_measurement WHERE source_id=$1)`, b.SourceID).Scan(&accepted); e != nil {
		return e
	}
	if accepted {
		return fmt.Errorf("empty unconsumed Connector required for initial checkpoint")
	}
	request := uuid.NewSHA1(uuid.NameSpaceOID, []byte("dev-live-checkpoint:"+target+":"+recipe+":"+b.SourceID)).String()
	receipt, e := json.Marshal(struct {
		TargetID       string    `json:"target_id"`
		Recipe         string    `json:"recipe_hash"`
		SourceID       string    `json:"source_id"`
		ProfileVersion int       `json:"profile_version"`
		Checkpoint     time.Time `json:"checkpoint"`
	}{target, recipe, b.SourceID, b.ProfileVersion, cutoff})
	if e != nil {
		return e
	}
	// Plain INSERT makes a previously completed but manually cleared cursor fail closed.
	if _, e = tx.Exec(ctx, `INSERT INTO dev_stand.dev_seed_operation(dataset_version,operation_key,kind,request_id,receipt,state)VALUES('dev100-v1',$1,'live-checkpoint',$2,$3,'completed')`, "live-checkpoint/"+b.SourceID, request, receipt); e != nil {
		return e
	}
	if _, e = tx.Exec(ctx, `UPDATE dev_stand.telemetry_source SET last_measured=$2 WHERE id=$1`, b.SourceID, cutoff); e != nil {
		return e
	}
	_, e = tx.Exec(ctx, `INSERT INTO dev_stand.action_log(actor,method,path,status_code)VALUES('devseed','MAINT',$1,200)`, "devseed/live-checkpoint/"+request)
	return e
}

func devLiveConnectorProfile(s domain.TelemetrySource) bool {
	if s.Kind != "json_pull" || s.Endpoint != "http://data:8092/v1/stream" || s.WellIdentity != "unitek" || s.RecordsPath != "points" || s.WellField != "well_id" || s.TimeField != "timestamp" {
		return false
	}
	channels := map[string]bool{}
	for _, name := range []string{"F_out", "Ia", "Ib", "Ic", "Ped_load", "CosF", "R_izol", "Motor_winding_temperature", "Pump_intake_pressure_kgs", "Annulus_pressure", "Vibration_X", "Vibration_Y", "Vibration_Z"} {
		channels[name] = true
	}
	if len(s.Mappings) != len(channels) {
		return false
	}
	for _, m := range s.Mappings {
		missing := ""
		if m.Parameter == "R_izol" {
			missing = "9999"
		}
		if !channels[m.Parameter] || m.Field != "values."+m.Parameter || m.Scale != 1 || m.Offset != 0 || m.IsSet || m.Missing != missing {
			return false
		}
		delete(channels, m.Parameter)
	}
	return len(channels) == 0
}

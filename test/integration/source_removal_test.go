package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/effitech-pulse/pulse-backend/internal/adapter/telemetry"
	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/repository/postgres"
	"github.com/effitech-pulse/pulse-backend/internal/service"
	"testing"
)

func TestSourceRemovalPreservesHistoryAndRejectsStale(t *testing.T) {
	p := testDB(t)
	app := New(testConfig(), p, &fakeML{})
	app.http.Integrations = service.NewIntegrations(app.store, telemetry.Connector{}, telemetry.Secrets{})
	h := app.Handler()
	source := call(t, h, "POST", "/api/v1/integrations", `{"name":"controlled","kind":"json_push","interval_seconds":5,"well_field":"well_id","time_field":"timestamp","mappings":[{"field":"f","parameter":"F_out","scale":1}]}`, 200).(map[string]any)
	id := source["id"].(string)
	call(t, h, "PATCH", "/api/v1/integrations/"+id+"/status", `{"status":"running"}`, 200)
	call(t, h, "POST", "/api/v1/integrations/"+id+"/ingest", `{"records":[{"well_id":"42","timestamp":"2025-01-01T00:00:00Z","f":0}]}`, 200)
	call(t, h, "DELETE", "/api/v1/integrations/"+id, `{"expected_profile_version":1}`, 409)
	call(t, h, "DELETE", "/api/v1/integrations/"+id, `{"expected_profile_version":2}`, 204)
	call(t, h, "DELETE", "/api/v1/integrations/"+id, `{"expected_profile_version":2}`, 204)
	call(t, h, "PATCH", "/api/v1/integrations/"+id+"/status", `{"status":"running"}`, 404)
	raw, _ := json.Marshal(source)
	call(t, h, "POST", "/api/v1/integrations/check", string(raw), 404)
	sources := call(t, h, "GET", "/api/v1/integrations", "", 200).([]any)
	if len(sources) != 0 {
		t.Fatal(sources)
	}
	var count int
	for _, table := range []string{"telemetry_source_profile", "telemetry_collection_log", "telemetry_measurement"} {
		if e := p.QueryRow(context.Background(), fmt.Sprintf("SELECT count(*) FROM %s WHERE source_id=$1", table), id).Scan(&count); e != nil || count == 0 {
			t.Fatal(table, count, e)
		}
	}
}

func TestSourceRemovalBusyAndNotificationRetention(t *testing.T) {
	p := testDB(t)
	ctx := context.Background()
	r := postgres.New(p)
	s := notificationScope(t, p, r, `{"kind":"organization","ngdu_id":null,"department_id":null}`, "integrations.read", "integrations.update", "integrations.status")
	eventsExec(t, p, `UPDATE auth_user SET scope='{"funds":["operational","presentation"]}' WHERE id=$1`, *s.Principal.AccountID)
	a, e := r.Authorization(ctx, *s.Principal.AccountID)
	if e != nil {
		t.Fatal(e)
	}
	s.Principal.Authorization = &a
	actor := domain.WithRBACMode(domain.WithPrincipal(ctx, s.Principal), domain.RBACEnforce)
	eventsExec(t, p, `UPDATE notification_activation SET activation_id='aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa',activated_at=clock_timestamp();
 INSERT INTO telemetry_source(id,config)VALUES('remove','{"profile_version":1,"status":"running"}'),('keep','{"profile_version":1,"status":"running"}');
 INSERT INTO telemetry_collection_log(source_id,accepted,duplicates,rejected,message,outcome,attempt_profile_version,attempt_generation,attempt_token_sha256)SELECT id,0,0,0,'failed','failed',1,1,repeat('a',64)FROM telemetry_source;
 INSERT INTO notification_fact(activation_id,kind,collection_log_id,source_id,code)SELECT 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa','collection.failed.v1',id,source_id,'collection_failed'FROM telemetry_collection_log`)
	page, e := r.ReadNotificationPage(ctx, domain.NotificationQuery{Scope: s, State: domain.NotificationStateAll, Limit: 25})
	if e != nil || len(page.Items) != 2 {
		t.Fatal(page, e)
	}
	for _, item := range page.Items {
		if _, e = r.MarkNotificationRead(ctx, s, item.Key.ID); e != nil {
			t.Fatal(e)
		}
	}
	eventsExec(t, p, `UPDATE telemetry_source SET lease_until=clock_timestamp()+interval '1 hour' WHERE id='remove'`)
	if e = r.RemoveSource(actor, "remove", 1); e == nil {
		t.Fatal("active lease removed")
	}
	eventsExec(t, p, `UPDATE telemetry_source SET lease_until='-infinity' WHERE id='remove'`)
	if e = r.RemoveSource(actor, "remove", 1); e != nil {
		t.Fatal(e)
	}
	page, e = r.ReadNotificationPage(ctx, domain.NotificationQuery{Scope: s, State: domain.NotificationStateAll, Limit: 25})
	if e != nil || len(page.Items) != 1 {
		t.Fatal(page, e)
	}
	if _, e = r.ReadNotificationSource(ctx, s, "remove"); e == nil {
		t.Fatal("archived target disclosed")
	}
	var facts, reads int
	if e = p.QueryRow(ctx, "SELECT (SELECT count(*) FROM notification_fact),(SELECT count(*) FROM notification_read)").Scan(&facts, &reads); e != nil || facts != 2 || reads != 2 {
		t.Fatal(facts, reads, e)
	}
	// Stored authority, not the stale browser principal, decides the next removal.
	eventsExec(t, p, `UPDATE auth_user SET authz_epoch=authz_epoch+1 WHERE id=$1`, *s.Principal.AccountID)
	if e = r.RemoveSource(actor, "keep", 1); e == nil {
		t.Fatal("revoked actor removed source")
	}
}

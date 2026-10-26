package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"

	"github.com/effitech-pulse/pulse-backend/internal/adapter/spreadsheet"
	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/service"
)

// All passport actions bind the activation generation, while durable retries
// still resolve before generation checks and fresh documentary updates may pause.
func TestEquipmentPassportHTTPActivationGenerationAllActions(t *testing.T) {
	pool := testDB(t)
	ctx := context.Background()
	app := New(testConfig(), pool, &fakeML{})
	access, err := service.NewAccess(app.store, true)
	if err != nil {
		t.Fatal(err)
	}
	admin, err := access.Bootstrap(ctx, accountInput("generation-owner", "admin"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = pool.Exec(ctx, `INSERT INTO well(ngdu,department)VALUES(0,0);
 INSERT INTO auth_role(name)VALUES('generation-http');
 INSERT INTO auth_role_permission SELECT id,k FROM auth_role CROSS JOIN unnest(ARRAY['wells.read','equipment_passports.read','equipment_passports.update'])k WHERE name='generation-http'`)
	if err != nil {
		t.Fatal(err)
	}
	_, err = pool.Exec(ctx, `INSERT INTO auth_user_role SELECT $1,id FROM auth_role WHERE name='generation-http'`, admin.ID)
	if err != nil {
		t.Fatal(err)
	}
	access.WithRBACMode(domain.RBACEnforce)
	app.http.Access = access
	app.http.EquipmentPassports, err = service.NewEquipmentPassports(app.store, spreadsheet.PassportCodec{}, service.PassportOptions{AppScope: "research"})
	if err != nil {
		t.Fatal(err)
	}
	h := app.Handler()
	owner := loginCookie(t, h, "generation-owner")
	prepare := func(m domain.PassportMutation) domain.PassportPreview {
		t.Helper()
		raw, _ := json.Marshal(equipmentRows(m))
		out := authRequest(t, h, "POST", "/api/v1/equipment-passports/previews", string(raw), owner, 200)
		var p domain.PassportPreview
		if err := json.Unmarshal(out.Body.Bytes(), &p); err != nil {
			t.Fatal(err)
		}
		if p.ChangedCount != 1 {
			t.Fatalf("prepare: %s", out.Body.String())
		}
		return p
	}
	commit := func(p domain.PassportPreview, key string, want int) domain.PassportReceipt {
		t.Helper()
		raw, _ := json.Marshal(struct {
			Digest string `json:"digest"`
			Ack    bool   `json:"acknowledge_warnings"`
		}{p.Digest, true})
		req := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/v1/equipment-passports/previews/%d/commit", p.ID), bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", key)
		req.AddCookie(owner)
		out := httptest.NewRecorder()
		h.ServeHTTP(out, req)
		if out.Code != want {
			t.Fatalf("commit want %d got %d: %s", want, out.Code, out.Body.String())
		}
		if want == 409 {
			var problem struct {
				Code string `json:"code"`
			}
			if err := json.Unmarshal(out.Body.Bytes(), &problem); err != nil {
				t.Fatal(err)
			}
			if problem.Code != "activation_generation_changed" {
				t.Fatalf("wrong conflict: %s", out.Body.String())
			}
		}
		var receipt domain.PassportReceipt
		if want == 200 {
			if err := json.Unmarshal(out.Body.Bytes(), &receipt); err != nil {
				t.Fatal(err)
			}
		}
		return receipt
	}
	view := func(revision domain.PassportRevision, manufacturer *string, events int) domain.PassportView {
		t.Helper()
		out := authRequest(t, h, "GET", "/api/v1/wells/1/equipment-passport", "", owner, 200)
		var v domain.PassportView
		if err := json.Unmarshal(out.Body.Bytes(), &v); err != nil {
			t.Fatal(err)
		}
		if v.Revision != revision || len(v.Slots) != 1 {
			t.Fatalf("unexpected state: %s", out.Body.String())
		}
		got := v.Slots[0].Attributes.Manufacturer
		if (got == nil) != (manufacturer == nil) || got != nil && *got != *manufacturer {
			t.Fatalf("manufacturer changed: %s", out.Body.String())
		}
		if equipmentCount(t, pool, "equipment_passport_event") != events || equipmentCount(t, pool, "work_record") != 0 {
			t.Fatal("unexpected effects")
		}
		return v
	}
	setMode := func(mode string) {
		t.Helper()
		if _, err := app.store.SetWorkActivation(ctx, uuid.NewString(), mode); err != nil {
			t.Fatal(err)
		}
	}
	commit(prepare(equipmentRegister(1)), uuid.NewString(), 200)
	v := view(1, nil, 1)
	update := func(value string, revision domain.PassportRevision) domain.PassportMutation {
		m := domain.PassportMutation{RowKey: "update", WellID: 1, ExpectedWellRevision: 1, ExpectedPassportRevision: revision, Slot: "pump", Action: "update", ComponentID: v.Slots[0].ComponentID, InstallationID: v.Slots[0].ID, ChangeReason: "Уточнение"}
		m.Manufacturer = domain.Field[string]{Present: true, Value: value}
		return m
	}
	off := prepare(update("stale-off", 1))
	setMode("active")
	commit(off, uuid.NewString(), 409)
	authRequest(t, h, "DELETE", fmt.Sprintf("/api/v1/equipment-passports/previews/%d", off.ID), "", owner, 204)
	view(1, nil, 1)
	active := "active"
	commit(prepare(update(active, 1)), uuid.NewString(), 200)
	staleActive := prepare(update("stale-active", 2))
	setMode("writes_paused")
	commit(staleActive, uuid.NewString(), 409)
	authRequest(t, h, "DELETE", fmt.Sprintf("/api/v1/equipment-passports/previews/%d", staleActive.ID), "", owner, 204)
	view(2, &active, 2)
	paused := "paused"
	allowed := prepare(update(paused, 2))
	key := uuid.NewString()
	receipt := commit(allowed, key, 200)
	stalePaused := prepare(update("stale-paused", 3))
	setMode("active")
	commit(stalePaused, uuid.NewString(), 409)
	view(3, &paused, 3)
	if replay := commit(allowed, key, 200); replay.ID != receipt.ID {
		t.Fatal("durable retry changed receipt")
	}
	view(3, &paused, 3)
}

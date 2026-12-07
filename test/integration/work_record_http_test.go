package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/effitech-pulse/pulse-backend/internal/adapter/spreadsheet"
	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/service"
)

func TestWorkHTTPWorkbookRoundtrip(t *testing.T) {
	pool := testDB(t)
	ctx := context.Background()
	app := New(testConfig(), pool, &fakeML{})
	access, e := service.NewAccess(app.store, true)
	if e != nil {
		t.Fatal(e)
	}
	admin, e := access.Bootstrap(ctx, accountInput("work-owner", "admin"))
	if e != nil {
		t.Fatal(e)
	}
	other, e := access.Create(domain.WithPrincipal(ctx, domain.AccountPrincipal(admin)), accountInput("work-other", "admin"))
	if e != nil {
		t.Fatal(e)
	}
	_, e = pool.Exec(ctx, `INSERT INTO well(ngdu,department)VALUES(0,0);INSERT INTO auth_role(name)VALUES('work-http');INSERT INTO auth_role_permission SELECT id,k FROM auth_role CROSS JOIN unnest(ARRAY['wells.read','work_records.read','work_records.update','work_records.import','work_records.export','work_records.history.read','equipment_passports.read','equipment_passports.update'])k WHERE name='work-http'`)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = pool.Exec(ctx, `INSERT INTO auth_user_role SELECT u.id,r.id FROM auth_user u CROSS JOIN auth_role r WHERE u.id=ANY($1) AND r.name='work-http'`, []int64{admin.ID, other.ID}); e != nil {
		t.Fatal(e)
	}
	access.WithRBACMode(domain.RBACEnforce)
	app.http.Access = access
	app.http.WorkRecords, e = service.NewWorkRecords(app.store, spreadsheet.WorkCodec{}, service.WorkOptions{AppScope: "research"})
	if e != nil {
		t.Fatal(e)
	}
	if e = app.store.ValidateWorkRecords(ctx); e != nil {
		t.Fatal(e)
	}
	h := app.Handler()
	owner := loginCookie(t, h, "work-owner")
	stranger := loginCookie(t, h, "work-other")
	capabilities := authRequest(t, h, "GET", "/api/v1/work-records/capabilities", "", owner, 200)
	if !strings.Contains(capabilities.Body.String(), `"off"`) {
		t.Fatal(capabilities.Body.String())
	}
	row := workFact()
	raw, _ := json.Marshal(domain.WorkChangeSet{SchemaVersion: domain.WorkSchemaVersion, Rows: []domain.WorkMutation{row}})
	inactive := authRequest(t, h, "POST", "/api/v1/work-records/previews", string(raw), owner, 503)
	if _, e = app.store.SetWorkActivation(ctx, uuid.NewString(), "active"); e != nil {
		t.Fatal(e)
	}
	prepare := func(m domain.WorkMutation) domain.WorkPreview {
		t.Helper()
		raw, _ := json.Marshal(domain.WorkChangeSet{SchemaVersion: domain.WorkSchemaVersion, Rows: []domain.WorkMutation{m}})
		w := authRequest(t, h, "POST", "/api/v1/work-records/previews", string(raw), owner, 200)
		var v domain.WorkPreview
		if e = json.Unmarshal(w.Body.Bytes(), &v); e != nil {
			t.Fatal(e)
		}
		return v
	}
	commit := func(v domain.WorkPreview, key string, want int) domain.WorkReceipt {
		t.Helper()
		body, _ := json.Marshal(struct {
			Digest string `json:"digest"`
			Ack    bool   `json:"acknowledge_warnings"`
		}{v.Digest, true})
		req := httptest.NewRequest("POST", fmt.Sprintf("/api/v1/work-records/previews/%d/commit", v.ID), bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", key)
		req.AddCookie(owner)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != want {
			t.Fatalf("commit%d want%d %s", w.Code, want, w.Body.String())
		}
		var out domain.WorkReceipt
		if want == 200 {
			if e = json.Unmarshal(w.Body.Bytes(), &out); e != nil {
				t.Fatal(e)
			}
		}
		return out
	}
	imported := func(raw []byte, want int) *httptest.ResponseRecorder {
		t.Helper()
		var upload bytes.Buffer
		mw := multipart.NewWriter(&upload)
		part, _ := mw.CreateFormFile("file", "works.xlsx")
		_, _ = part.Write(raw)
		_ = mw.Close()
		req := httptest.NewRequest("POST", "/api/v1/work-records/import/previews", &upload)
		req.Header.Set("Content-Type", mw.FormDataContentType())
		req.AddCookie(owner)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != want {
			t.Fatalf("import%d want%d %s", w.Code, want, w.Body.String())
		}
		return w
	}
	row.Equipment = &domain.WorkEquipmentPatch{Slot: "pump", OldModel: domain.Field[string]{Present: true, Value: "Скрытая модель"}}
	v := prepare(row)
	authRequest(t, h, "GET", fmt.Sprintf("/api/v1/work-records/previews/%d", v.ID), "", stranger, 404)
	key := uuid.NewString()
	receipt := commit(v, key, 200)
	if commit(v, key, 200).ID != receipt.ID {
		t.Fatal("retry duplicated")
	}
	commit(v, uuid.NewString(), 409)
	retired := authRequest(t, h, "GET", fmt.Sprintf("/api/v1/work-records/previews/%d", v.ID), "", owner, 410)
	var retiredBody struct {
		Detail struct {
			ReceiptID domain.PassportID `json:"receipt_id"`
		} `json:"detail"`
	}
	if e = json.Unmarshal(retired.Body.Bytes(), &retiredBody); e != nil || retiredBody.Detail.ReceiptID != receipt.ID {
		t.Fatalf("retired owner preview lost discoverable receipt: %s %v", retired.Body.String(), e)
	}
	strangerRetired := authRequest(t, h, "GET", fmt.Sprintf("/api/v1/work-records/previews/%d", v.ID), "", stranger, 404)
	if strings.Contains(strangerRetired.Body.String(), "receipt_id") {
		t.Fatal("receipt leaked to stranger")
	}
	if _, e = pool.Exec(ctx, `DELETE FROM auth_role_permission WHERE role_id=(SELECT id FROM auth_role WHERE name='work-http') AND permission_key='work_records.update'`); e != nil {
		t.Fatal(e)
	}
	deniedRetired := authRequest(t, h, "GET", fmt.Sprintf("/api/v1/work-records/previews/%d", v.ID), "", owner, 403)
	if strings.Contains(deniedRetired.Body.String(), "receipt_id") {
		t.Fatal("receipt leaked after revocation")
	}
	if _, e = pool.Exec(ctx, `INSERT INTO auth_role_permission SELECT id,'work_records.update' FROM auth_role WHERE name='work-http'`); e != nil {
		t.Fatal(e)
	}
	export := authRequest(t, h, "POST", "/api/v1/work-records/export", `{"well_ids":["1"],"mode":"archive_facts"}`, owner, 200)
	template := authRequest(t, h, "POST", "/api/v1/work-records/template", `{"well_ids":["1"],"mode":"archive_facts"}`, owner, 200)
	if export.Header().Get("Content-Disposition") != `attachment; filename="work-history.xlsx"` {
		t.Fatal(export.Header())
	}
	noOp := imported(export.Body.Bytes(), 200)
	if e = json.Unmarshal(noOp.Body.Bytes(), &v); e != nil {
		t.Fatal(e)
	}
	if v.UnchangedCount != 1 || v.ChangedCount != 0 || len(v.Issues) > 0 && v.Issues[0].Severity == "error" {
		t.Fatalf("roundtrip %+v", v)
	}
	commit(v, uuid.NewString(), 200)
	// Server redaction and subsequent import preserve hidden equipment snapshots.
	if _, e = pool.Exec(ctx, `DELETE FROM auth_role_permission WHERE role_id=(SELECT id FROM auth_role WHERE name='work-http') AND permission_key LIKE 'equipment_passports.%'`); e != nil {
		t.Fatal(e)
	}
	detail := authRequest(t, h, "GET", fmt.Sprintf("/api/v1/work-records/%d", receipt.Rows[0].Work.ID), "", owner, 200)
	history := authRequest(t, h, "GET", fmt.Sprintf("/api/v1/work-records/%d/history", receipt.Rows[0].Work.ID), "", owner, 200)
	for _, out := range []*httptest.ResponseRecorder{detail, history} {
		if strings.Contains(out.Body.String(), "Скрытая модель") || strings.Contains(out.Body.String(), `"equipment":`) {
			t.Fatal("equipment leaked", out.Body.String())
		}
	}
	redactedExport := authRequest(t, h, "POST", "/api/v1/work-records/export", `{"well_ids":["1"],"mode":"archive_facts"}`, owner, 200)
	redactedPreview := imported(redactedExport.Body.Bytes(), 200)
	if e = json.Unmarshal(redactedPreview.Body.Bytes(), &v); e != nil {
		t.Fatal(e)
	}
	if v.UnchangedCount != 1 {
		t.Fatal(v)
	}
	commit(v, uuid.NewString(), 200)
	var equipment string
	if e = pool.QueryRow(ctx, `SELECT payload->'equipment'->>'old_model' FROM work_record`).Scan(&equipment); e != nil || equipment != "Скрытая модель" {
		t.Fatal("redacted export cleared hidden data", e)
	}
	historyExport := authRequest(t, h, "POST", "/api/v1/work-records/export", `{"well_ids":["1"],"mode":"history"}`, owner, 200)
	historyImport := imported(historyExport.Body.Bytes(), 422)
	if dir := os.Getenv("WORK_CONTRACT_DIR"); dir != "" {
		for name, out := range map[string]*httptest.ResponseRecorder{"http-inactive-error": inactive, "http-import-preview": noOp, "http-redacted-detail": detail, "http-history-import-error": historyImport, "http-consumed-preview": retired} {
			if e = os.WriteFile(filepath.Join(dir, name+".json"), out.Body.Bytes(), 0600); e != nil {
				t.Fatal(e)
			}
		}
		for name, out := range map[string]*httptest.ResponseRecorder{"template": template, "current-export": export, "redacted-export": redactedExport, "history-export": historyExport} {
			if e = os.WriteFile(filepath.Join(dir, name+".xlsx"), out.Body.Bytes(), 0600); e != nil {
				t.Fatal(e)
			}
		}
	}
	authRequest(t, h, "GET", fmt.Sprintf("/api/v1/work-records/receipts/%d", receipt.ID), "", stranger, 404)
	if _, e = pool.Exec(ctx, `UPDATE auth_user SET organization_scope='{"kind":"none","ngdu_id":null,"department_id":null}' WHERE id=$1`, admin.ID); e != nil {
		t.Fatal(e)
	}
	authRequest(t, h, "GET", fmt.Sprintf("/api/v1/work-records/receipts/%d", receipt.ID), "", owner, 404)
}

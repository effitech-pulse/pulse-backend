package integration

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/effitech-pulse/pulse-backend/internal/adapter/ualedger"
	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

func TestUALedgerRuntimeMissingDamagedAndBaseWriteFailSoft(t *testing.T) {
	p, r, ctx, usage, _ := uaProductFixture(t)
	r.WithUALedgerGuard(nil)
	if _, e := usage.Product(ctx, 28); e == nil {
		t.Fatal("missing ledger accepted")
	}
	path := filepath.Join(t.TempDir(), "ledger")
	if _, e := ualedger.Create(path); e != nil {
		t.Fatal(e)
	}
	readonly, e := ualedger.OpenReadOnly(path)
	if e != nil {
		t.Fatal(e)
	}
	r.WithUALedgerGuard(readonly)
	if _, e = usage.Product(ctx, 28); e != nil {
		t.Fatal("valid empty independent ledger", e)
	}
	if e = os.WriteFile(path, []byte("synthetic damaged record\n"), 0600); e != nil {
		t.Fatal(e)
	}
	if _, e = usage.Product(ctx, 28); e == nil {
		t.Fatal("damaged independent ledger accepted")
	}
	if _, e = r.PatchWell(ctx, 1, domain.WellPatch{Responsible: domain.Field[string]{Present: true, Value: "Base source survives ledger failure"}}); e != nil {
		t.Fatal("optional UA blocked business write", e)
	}
	var preserved bool
	if e = p.QueryRow(ctx, `SELECT count(*)=1 FROM well_event`).Scan(&preserved); e != nil || !preserved {
		t.Fatal("business source lost", e)
	}
	if _, e = p.Exec(ctx, `UPDATE ua_activation SET tasks=false,self_history=false,collection=false,manager_usage=false,product=false,feedback=false`); e != nil {
		t.Fatal(e)
	}
	if e = r.ValidateUAConfiguration(ctx, domain.UAPolicy{}); e != nil {
		t.Fatal("gates-off blocked base startup", e)
	}
	if _, e = usage.Product(ctx, 28); e == nil {
		t.Fatal("gates-off removed independent ledger guard")
	}
}

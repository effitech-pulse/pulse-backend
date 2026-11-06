package integration

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/adapter/ualedger"
	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/service"
)

func TestUARestoreIndependentPrefixFreshSchemaReplayAndExplicitOpen(t *testing.T) {
	p, r, ctx, _, today := uaProductFixture(t)
	now := today.Add(12 * time.Hour)
	uaProductSeedUses(t, p, today.AddDate(0, 0, -1), 5)
	var backup []byte
	if e := p.QueryRow(ctx, `SELECT jsonb_agg(to_jsonb(i))FROM ua_intent i`).Scan(&backup); e != nil {
		t.Fatal(e)
	}
	path := filepath.Join(t.TempDir(), "independent-ledger")
	ledger, e := ualedger.Create(path)
	if e != nil {
		t.Fatal(e)
	}
	opctx := uaMaintenanceContext(t, p, r, ctx, 2)
	operator, e := service.NewUAOperator(r, ledger, func() time.Time { return now })
	if e != nil {
		t.Fatal(e)
	}
	erased, e := operator.EraseSubject(opctx, domain.UAEraseSubjectInput{UAOperatorExpected: domain.UAOperatorExpected{RequestID: uaReq(72001), ExpectedPolicy: "p1", ExpectedGeneration: 1}, SubjectID: 1})
	if e != nil {
		t.Fatal(e)
	}
	// Restore actual saved pre-erasure projection bytes into another independently migrated schema.
	restored, rr, rctx, usage, rtoday := uaProductFixture(t)
	if _, e = restored.Exec(rctx, `INSERT INTO ua_intent SELECT * FROM jsonb_populate_recordset(NULL::ua_intent,$1::jsonb)`, backup); e != nil {
		t.Fatal(e)
	}
	readonly, e := ualedger.OpenReadOnly(path)
	if e != nil {
		t.Fatal(e)
	}
	rr.WithUALedgerGuard(readonly)
	if _, e = usage.Product(rctx, 28); e == nil {
		t.Fatal("backup ready=true bypassed independent ledger")
	}
	ropctx := uaMaintenanceContext(t, restored, rr, rctx, 2)
	reopened, e := ualedger.Open(path)
	if e != nil {
		t.Fatal(e)
	}
	roperator, e := service.NewUAOperator(rr, reopened, func() time.Time { return rtoday.Add(12 * time.Hour) })
	if e != nil {
		t.Fatal(e)
	}
	prepare := domain.UARestorePrepareInput{UAOperatorExpected: domain.UAOperatorExpected{RequestID: uaReq(72002), ExpectedPolicy: "p1", ExpectedGeneration: 1}}
	prepared, e := roperator.RestorePrepare(ropctx, prepare)
	if e != nil {
		t.Fatal(e)
	}
	again, e := roperator.RestorePrepare(ropctx, prepare)
	if e != nil || again != prepared {
		t.Fatal("prepare replay", e)
	}
	in := domain.UARestoreInput{UAOperatorExpected: domain.UAOperatorExpected{RequestID: uaReq(72003), ExpectedPolicy: "p1", ExpectedGeneration: prepared.Generation}, RestoreID: prepared.RestoreID, ExpectedLedger: erased.Watermark}
	stale := in
	stale.ExpectedLedger = domain.UALedgerWatermark{}
	if _, e = roperator.RestoreReconcile(ropctx, stale); e == nil {
		t.Fatal("old-backup watermark accepted")
	}
	for i := 0; i < 20; i++ {
		in.RequestID = uaReq(72100 + i)
		v, e := roperator.RestoreReconcile(ropctx, in)
		if e != nil {
			t.Fatal(e)
		}
		if v.Remaining == 0 {
			break
		}
	}
	in.RequestID = uaReq(72006)
	proof, e := roperator.Verify(ropctx, in)
	if e != nil {
		t.Fatal(e)
	}
	if proof.Remaining != 0 || proof.Applied != erased.Watermark {
		t.Fatal(proof)
	}
	open := domain.UARestoreOpenInput{UARestoreInput: in, VerifyDigest: proof.Digest}
	open.RequestID = uaReq(72004)
	opened, e := roperator.RestoreOpen(ropctx, open)
	if e != nil || !opened.Ready {
		t.Fatal("explicit open", e)
	}
	var gates bool
	var subjectRows int
	if e = restored.QueryRow(rctx, `SELECT tasks OR self_history OR collection OR manager_usage OR product OR feedback FROM ua_activation WHERE id`).Scan(&gates); e != nil || gates {
		t.Fatal("restore enabled collection", e)
	}
	if e = restored.QueryRow(rctx, `SELECT count(*)FROM ua_intent WHERE subject_id=1`).Scan(&subjectRows); e != nil || subjectRows != 0 {
		t.Fatal("restored erased subject", subjectRows, e)
	}
	replay, e := roperator.RestoreOpen(ropctx, open)
	if e != nil || replay != opened {
		t.Fatal("open replay", e)
	}
	// Growth in the independent ledger invalidates previous freshness/proof, including old open request.
	if _, e = ledger.Append(ctx, domain.UADeletionEntry{SubjectID: 3, RequestID: uaReq(72005), RequestedAt: now}); e != nil {
		t.Fatal(e)
	}
	if _, e = roperator.RestoreOpen(ropctx, open); e == nil {
		t.Fatal("stale ledger open replay")
	}
	if _, e = usage.Product(rctx, 28); e == nil {
		t.Fatal("UA freshness ignored ledger growth")
	}
}

func TestUARestoreProcessRehearsalSyntheticFixture(t *testing.T) {
	if os.Getenv("TEST_DATABASE_URL") == "" {
		t.Skip("TEST_DATABASE_URL not configured")
	}
	p, r, ctx, _, today := uaProductFixture(t)
	now := today.Add(12 * time.Hour)
	uaProductSeedUses(t, p, today.AddDate(0, 0, -1), 5)
	var backup []byte
	if e := p.QueryRow(ctx, `SELECT jsonb_agg(to_jsonb(i))FROM ua_intent i`).Scan(&backup); e != nil {
		t.Fatal(e)
	}
	root := t.TempDir()
	backupPath := filepath.Join(root, "application-backup.json")
	if e := os.WriteFile(backupPath, backup, 0600); e != nil {
		t.Fatal(e)
	}
	independent := t.TempDir()
	ledgerPath := filepath.Join(independent, "independent-ledger")
	ledger, e := ualedger.Create(ledgerPath)
	if e != nil {
		t.Fatal(e)
	}
	opctx := uaMaintenanceContext(t, p, r, ctx, 2)
	operator, e := service.NewUAOperator(r, ledger, func() time.Time { return now })
	if e != nil {
		t.Fatal(e)
	}
	if _, e = operator.EraseSubject(opctx, domain.UAEraseSubjectInput{UAOperatorExpected: domain.UAOperatorExpected{RequestID: uaReq(73001), ExpectedPolicy: "p1", ExpectedGeneration: 1}, SubjectID: 1}); e != nil {
		t.Fatal(e)
	}
	bounded, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	command := exec.CommandContext(bounded, os.Args[0], "-test.run=^TestUARestoreProcessHelper$", "-test.v")
	command.Env = append(os.Environ(), "UA_SYNTHETIC_RESTORE_CHILD=1", "UA_SYNTHETIC_RESTORE_BACKUP="+backupPath, "UA_SYNTHETIC_RESTORE_LEDGER="+ledgerPath)
	output, e := command.CombinedOutput()
	if e != nil {
		t.Fatalf("synthetic restore child failed: %v\n%s", e, output)
	}
	if !strings.Contains(string(output), "synthetic fixture restore verified") {
		t.Fatal("restore helper did not verify process boundary")
	}
}
func TestUARestoreProcessHelper(t *testing.T) {
	if os.Getenv("UA_SYNTHETIC_RESTORE_CHILD") != "1" {
		t.Skip("explicit synthetic subprocess helper only")
	}
	backup, e := os.ReadFile(os.Getenv("UA_SYNTHETIC_RESTORE_BACKUP"))
	if e != nil {
		t.Fatal(e)
	}
	ledger, e := ualedger.Open(os.Getenv("UA_SYNTHETIC_RESTORE_LEDGER"))
	if e != nil {
		t.Fatal(e)
	}
	watermark, e := ledger.Current(context.Background())
	if e != nil {
		t.Fatal(e)
	}
	p, r, ctx, _, today := uaProductFixture(t)
	now := today.Add(12 * time.Hour)
	if _, e = p.Exec(ctx, `INSERT INTO ua_intent SELECT * FROM jsonb_populate_recordset(NULL::ua_intent,$1::jsonb)`, backup); e != nil {
		t.Fatal(e)
	}
	opctx := uaMaintenanceContext(t, p, r, ctx, 2) // Explicit test-owned trust, not production root profile provisioning.
	operator, e := service.NewUAOperator(r, ledger, func() time.Time { return now })
	if e != nil {
		t.Fatal(e)
	}
	prepared, e := operator.RestorePrepare(opctx, domain.UARestorePrepareInput{UAOperatorExpected: domain.UAOperatorExpected{RequestID: uaReq(73002), ExpectedPolicy: "p1", ExpectedGeneration: 1}})
	if e != nil {
		t.Fatal(e)
	}
	in := domain.UARestoreInput{UAOperatorExpected: domain.UAOperatorExpected{RequestID: uaReq(73003), ExpectedPolicy: "p1", ExpectedGeneration: prepared.Generation}, RestoreID: prepared.RestoreID, ExpectedLedger: watermark}
	for i := 0; i < 20; i++ {
		in.RequestID = uaReq(73100 + i)
		v, e := operator.RestoreReconcile(opctx, in)
		if e != nil {
			t.Fatal(e)
		}
		if v.Remaining == 0 {
			break
		}
	}
	in.RequestID = uaReq(73004)
	proof, e := operator.Verify(opctx, in)
	if e != nil {
		t.Fatal(e)
	}
	open := domain.UARestoreOpenInput{UARestoreInput: in, VerifyDigest: proof.Digest}
	open.RequestID = uaReq(73005)
	if _, e = operator.RestoreOpen(opctx, open); e != nil {
		t.Fatal(e)
	}
	var valid bool
	if e = p.QueryRow(ctx, `SELECT restore_ready AND NOT(tasks OR self_history OR collection OR manager_usage OR product OR feedback)AND NOT EXISTS(SELECT 1 FROM ua_intent WHERE subject_id=1)FROM ua_activation WHERE id`).Scan(&valid); e != nil || !valid {
		t.Fatal("restored process state", e)
	}
	t.Log("synthetic fixture restore verified; production root profile not provisioned")
}

func TestUARestoreCompletedReconcileDoesNotGrowAliases(t *testing.T) {
	p, r, ctx, _, today := uaProductFixture(t)
	now := today.Add(12 * time.Hour)
	opctx := uaMaintenanceContext(t, p, r, ctx, 2)
	ledger, e := ualedger.Create(filepath.Join(t.TempDir(), "ledger"))
	if e != nil {
		t.Fatal(e)
	}
	operator, e := service.NewUAOperator(r, ledger, func() time.Time { return now })
	if e != nil {
		t.Fatal(e)
	}
	prepared, e := operator.RestorePrepare(opctx, domain.UARestorePrepareInput{UAOperatorExpected: domain.UAOperatorExpected{RequestID: uaReq(74001), ExpectedPolicy: "p1", ExpectedGeneration: 1}})
	if e != nil {
		t.Fatal(e)
	}
	in := domain.UARestoreInput{UAOperatorExpected: domain.UAOperatorExpected{RequestID: uaReq(74002), ExpectedPolicy: "p1", ExpectedGeneration: prepared.Generation}, RestoreID: prepared.RestoreID}
	first, e := operator.RestoreReconcile(opctx, in)
	if e != nil || first.Remaining != 0 {
		t.Fatal(first, e)
	}
	exact, e := operator.RestoreReconcile(opctx, in)
	if e != nil || exact.RequestID != first.RequestID || exact.Remaining != 0 {
		t.Fatal("reconcile replay", e)
	}
	changed := in
	changed.RestoreID = uaReq(74003)
	if _, e = operator.RestoreReconcile(opctx, changed); e == nil {
		t.Fatal("changed reconcile payload")
	}
	for i := 0; i < 10; i++ {
		in.RequestID = uaReq(74100 + i)
		v, e := operator.RestoreReconcile(opctx, in)
		if e != nil || v.RequestID != first.RequestID {
			t.Fatal("completed no-op receipt", e)
		}
	}
	var count int
	if e = p.QueryRow(ctx, `SELECT count(*)FROM ua_operator_command WHERE action='restore_reconcile'`).Scan(&count); e != nil || count != 1 {
		t.Fatal("completed reconcile aliases grew", count, e)
	}
	// Current mapped operator rights are checked even before an exact persisted replay.
	if _, e = p.Exec(ctx, `DELETE FROM auth_role_permission WHERE permission_key='access.manage_global'`); e != nil {
		t.Fatal(e)
	}
	if _, e = operator.RestoreReconcile(opctx, domain.UARestoreInput{UAOperatorExpected: domain.UAOperatorExpected{RequestID: uaReq(74002), ExpectedPolicy: "p1", ExpectedGeneration: prepared.Generation}, RestoreID: prepared.RestoreID}); e == nil {
		t.Fatal("revoked operator replay")
	}
}

func TestUARestoreRefusesKnownLedgerRewind(t *testing.T) {
	p, r, ctx, _, today := uaProductFixture(t)
	now := today.Add(12 * time.Hour)
	opctx := uaMaintenanceContext(t, p, r, ctx, 2)
	ledger, e := ualedger.Create(filepath.Join(t.TempDir(), "ledger"))
	if e != nil {
		t.Fatal(e)
	}
	// A restored DB can be older than an independent prefix, but cannot erase evidence of a known newer tip.
	if _, e = p.Exec(ctx, `UPDATE ua_activation SET ledger_watermark=1,ledger_digest=repeat('a',64)`); e != nil {
		t.Fatal(e)
	}
	operator, e := service.NewUAOperator(r, ledger, func() time.Time { return now })
	if e != nil {
		t.Fatal(e)
	}
	prepared, e := operator.RestorePrepare(opctx, domain.UARestorePrepareInput{UAOperatorExpected: domain.UAOperatorExpected{RequestID: uaReq(75001), ExpectedPolicy: "p1", ExpectedGeneration: 1}})
	if e != nil {
		t.Fatal(e)
	}
	in := domain.UARestoreInput{UAOperatorExpected: domain.UAOperatorExpected{RequestID: uaReq(75002), ExpectedPolicy: "p1", ExpectedGeneration: prepared.Generation}, RestoreID: prepared.RestoreID}
	if _, e = operator.RestoreReconcile(opctx, in); e == nil {
		t.Fatal("known applied ledger prefix was rewound")
	}
	if _, e = operator.EraseSubject(opctx, domain.UAEraseSubjectInput{UAOperatorExpected: domain.UAOperatorExpected{RequestID: uaReq(75003), ExpectedPolicy: "p1", ExpectedGeneration: prepared.Generation}, SubjectID: 1}); e == nil {
		t.Fatal("erasure accepted incompatible known ledger prefix")
	}
	for i := 0; i < 2; i++ {
		if _, e = ledger.Append(ctx, domain.UADeletionEntry{SubjectID: int64(900 + i), RequestID: uaReq(75010 + i), RequestedAt: now}); e != nil {
			t.Fatal(e)
		}
	}
	in.ExpectedLedger, e = ledger.Current(ctx)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = operator.RestoreReconcile(opctx, in); e == nil {
		t.Fatal("longer journal with incompatible known prefix accepted")
	}
	var known int64
	if e = p.QueryRow(ctx, `SELECT ledger_watermark FROM ua_activation WHERE id`).Scan(&known); e != nil || known != 1 {
		t.Fatal("known independent evidence lost", known, e)
	}
}

// Both requests pass the service preflight before either enters its atomic batch.
type uaRestoreBatchBarrier struct {
	service.UAOperatorStore
	arrived chan struct{}
	release <-chan struct{}
}

func (s *uaRestoreBatchBarrier) ValidateUARestore(ctx context.Context, in domain.UARestoreInput) (domain.UARestoreProgress, error) {
	out, e := s.UAOperatorStore.ValidateUARestore(ctx, in)
	if e != nil || out.Replay {
		return out, e
	}
	s.arrived <- struct{}{}
	select {
	case <-s.release:
		return out, nil
	case <-ctx.Done():
		return out, ctx.Err()
	}
}
func TestUARestoreReconcileBatchReceiptAtomicAndConcurrent(t *testing.T) {
	p, r, ctx, _, today := uaProductFixture(t)
	now := today.Add(12 * time.Hour)
	opctx := uaMaintenanceContext(t, p, r, ctx, 2)
	ledger, e := ualedger.Create(filepath.Join(t.TempDir(), "ledger"))
	if e != nil {
		t.Fatal(e)
	}
	operator, e := service.NewUAOperator(r, ledger, func() time.Time { return now })
	if e != nil {
		t.Fatal(e)
	}
	prepared, e := operator.RestorePrepare(opctx, domain.UARestorePrepareInput{UAOperatorExpected: domain.UAOperatorExpected{RequestID: uaReq(76001), ExpectedPolicy: "p1", ExpectedGeneration: 1}})
	if e != nil {
		t.Fatal(e)
	}
	in := domain.UARestoreInput{UAOperatorExpected: domain.UAOperatorExpected{RequestID: uaReq(76002), ExpectedPolicy: "p1", ExpectedGeneration: prepared.Generation}, RestoreID: prepared.RestoreID}
	if _, e = p.Exec(ctx, `INSERT INTO ua_outcome(source_identity,action,feature,kind,recorded_at,recorded_day)SELECT 'atomic-'||i,'wells.export','wells','unknown',$1,$1::timestamptz::date FROM generate_series(1,2501)i`, today.AddDate(0, 0, -91)); e != nil {
		t.Fatal(e)
	}
	if _, e = p.Exec(ctx, `CREATE FUNCTION ua_test_receipt_fail()RETURNS trigger LANGUAGE plpgsql AS $$BEGIN RAISE EXCEPTION 'synthetic receipt failure';END$$;CREATE TRIGGER ua_test_receipt_fail BEFORE INSERT ON ua_operator_command FOR EACH ROW WHEN(NEW.action='restore_reconcile')EXECUTE FUNCTION ua_test_receipt_fail()`); e != nil {
		t.Fatal(e)
	}
	if _, e = operator.RestoreReconcile(opctx, in); e == nil {
		t.Fatal("receipt failure acknowledged")
	}
	count := func() int64 {
		t.Helper()
		var n int64
		if e := p.QueryRow(ctx, `SELECT count(*)FROM ua_outcome WHERE source_identity LIKE 'atomic-%'`).Scan(&n); e != nil {
			t.Fatal(e)
		}
		return n
	}
	if n := count(); n != 2501 {
		t.Fatalf("failed receipt committed cleanup: remaining%d want2501", n)
	}
	if _, e = p.Exec(ctx, `DROP TRIGGER ua_test_receipt_fail ON ua_operator_command;DROP FUNCTION ua_test_receipt_fail()`); e != nil {
		t.Fatal(e)
	}
	release := make(chan struct{})
	barrier := &uaRestoreBatchBarrier{UAOperatorStore: r, arrived: make(chan struct{}, 2), release: release}
	concurrent, e := service.NewUAOperator(barrier, ledger, func() time.Time { return now })
	if e != nil {
		t.Fatal(e)
	}
	type result struct {
		out domain.UARestoreProgress
		err error
	}
	results := make(chan result, 2)
	for i := 0; i < 2; i++ {
		go func() { out, err := concurrent.RestoreReconcile(opctx, in); results <- result{out, err} }()
	}
	for i := 0; i < 2; i++ {
		select {
		case <-barrier.arrived:
		case <-time.After(5 * time.Second):
			close(release)
			t.Fatal("concurrent callers did not both reach validated barrier")
		}
	}
	close(release)
	first, second := <-results, <-results
	if first.err != nil || second.err != nil {
		t.Fatal("concurrent same UUID", first.err, second.err)
	}
	first.out.Replay = false
	second.out.Replay = false
	if first.out != second.out || first.out.Remaining != 1501 || count() != 1501 {
		t.Fatal("same UUID consumed another batch or changed receipt", first.out, second.out)
	}
	var receipts int
	if e = p.QueryRow(ctx, `SELECT count(*)FROM ua_operator_command WHERE request_id=$1::uuid`, in.RequestID).Scan(&receipts); e != nil || receipts != 1 {
		t.Fatal("atomic receipt count", receipts, e)
	}
	replay, e := operator.RestoreReconcile(opctx, in)
	if e != nil || replay.Remaining != 1501 || count() != 1501 {
		t.Fatal("retry consumed another batch", replay, e)
	}
}

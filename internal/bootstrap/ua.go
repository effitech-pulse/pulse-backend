package bootstrap

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"os"

	"github.com/effitech-pulse/pulse-backend/internal/adapter/ualedger"
	"github.com/effitech-pulse/pulse-backend/internal/config"
	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/repository/postgres"
	"github.com/effitech-pulse/pulse-backend/internal/service"
)

func buildUAAccess(ctx context.Context, c config.Config, store *postgres.Repository, scope service.FundScope) (*service.UAAccess, *service.UATasks, *service.UAResults, *service.UAUsage, error) {
	var policy domain.UAPolicy
	if c.UAPolicyPath != "" {
		f, e := os.Open(c.UAPolicyPath)
		if e != nil {
			return nil, nil, nil, nil, fmt.Errorf("open UA policy: %w", e)
		}
		defer f.Close()
		raw, e := io.ReadAll(io.LimitReader(f, 32769))
		if e != nil || len(raw) > 32768 {
			return nil, nil, nil, nil, fmt.Errorf("UA policy exceeds configuration budget")
		}
		d := json.NewDecoder(bytes.NewReader(raw))
		d.DisallowUnknownFields()
		if e = d.Decode(&policy); e != nil {
			return nil, nil, nil, nil, fmt.Errorf("invalid UA policy configuration")
		}
		if e = d.Decode(new(any)); e != io.EOF {
			return nil, nil, nil, nil, fmt.Errorf("invalid UA policy document")
		}
	}
	if e := policy.Validate(); e != nil {
		return nil, nil, nil, nil, e
	}
	configureUALedgerGuard(store, c.UALedgerPath)
	if e := store.ValidateUAConfiguration(ctx, policy); e != nil {
		return nil, nil, nil, nil, e
	}
	store.WithUAProducer(c.AppScope, c.CohortVersion, "api").WithUASources(c.AuthMode == "local" && domain.RBACEnforced(ctx), domain.UASourceCapabilities{Wells: true, Telemetry: true, Risks: true, PeriodChecks: true, FileChecks: c.FileCheckMode == "synthetic", EquipmentPassport: true, Tasks: true})
	key := make([]byte, 32)
	if _, e := rand.Read(key); e != nil {
		return nil, nil, nil, nil, e
	}
	opts := service.UAOptions{ContextResolver: store, AuthMode: c.AuthMode, Scope: scope, Policy: policy, CursorKey: key, IngestLimits: domain.UAIngestLimits{AccountEventsPerDay: c.UAAccountEventsPerDay, AppEventsPerDay: c.UAAppEventsPerDay, AccountPostsPerMinute: c.UAAccountPostsPerMinute, AppPostsPerMinute: c.UAAppPostsPerMinute}}
	access, e := service.NewUAAccess(store, opts)
	if e != nil {
		return nil, nil, nil, nil, e
	}
	tasks, e := service.NewUATasks(store, opts)
	if e != nil {
		return nil, nil, nil, nil, e
	}
	results, e := service.NewUAResults(store, opts)
	if e != nil {
		return nil, nil, nil, nil, e
	}
	usage, e := service.NewUAUsage(store, opts)
	return access, tasks, results, usage, e
}

func configureUALedgerGuard(store *postgres.Repository, path string) {
	ledger, e := ualedger.OpenReadOnly(path)
	if e != nil {
		store.WithUALedgerGuard(nil)
		return
	}
	store.WithUALedgerGuard(ledger)
}

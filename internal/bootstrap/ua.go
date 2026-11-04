package bootstrap

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"

	"github.com/effitech-pulse/pulse-backend/internal/config"
	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/repository/postgres"
	"github.com/effitech-pulse/pulse-backend/internal/service"
)

func buildUAAccess(ctx context.Context, c config.Config, store *postgres.Repository, scope service.FundScope) (*service.UAAccess, *service.UATasks, error) {
	var policy domain.UAPolicy
	if c.UAPolicyPath != "" {
		f, e := os.Open(c.UAPolicyPath)
		if e != nil {
			return nil, nil, fmt.Errorf("open UA policy: %w", e)
		}
		defer f.Close()
		raw, e := io.ReadAll(io.LimitReader(f, 32769))
		if e != nil || len(raw) > 32768 {
			return nil, nil, fmt.Errorf("UA policy exceeds configuration budget")
		}
		d := json.NewDecoder(bytes.NewReader(raw))
		d.DisallowUnknownFields()
		if e = d.Decode(&policy); e != nil {
			return nil, nil, fmt.Errorf("invalid UA policy configuration")
		}
		if e = d.Decode(new(any)); e != io.EOF {
			return nil, nil, fmt.Errorf("invalid UA policy document")
		}
	}
	if e := policy.Validate(); e != nil {
		return nil, nil, e
	}
	if e := store.ValidateUAConfiguration(ctx, policy); e != nil {
		return nil, nil, e
	}
	opts := service.UAOptions{AuthMode: c.AuthMode, Scope: scope, Policy: policy}
	access, e := service.NewUAAccess(store, opts)
	if e != nil {
		return nil, nil, e
	}
	tasks, e := service.NewUATasks(store, opts)
	return access, tasks, e
}

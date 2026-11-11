package bootstrap

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"syscall"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/effitech-pulse/pulse-backend/internal/adapter/ualedger"
	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/repository/postgres"
	"github.com/effitech-pulse/pulse-backend/internal/service"
)

type uaOperatorProfile struct {
	DatabaseURL   string `json:"database_url"`
	Database      string `json:"database"`
	Schema        string `json:"schema"`
	Role          string `json:"role"`
	AppRole       string `json:"app_role"`
	AccountID     int64  `json:"operator_account_id,string"`
	LedgerPath    string `json:"ledger_path"`
	AppScope      string `json:"app_scope"`
	CohortVersion string `json:"cohort_version"`
	PolicyVersion string `json:"policy_version"`
}
type uaProfileTrust struct {
	uid        uint32
	root       string
	inspectACL bool
}

func uaProtectedPath(ctx context.Context, path string, trust uaProfileTrust, file bool) error {
	path = filepath.Clean(path)
	if !filepath.IsAbs(path) {
		return errors.New("operator profile requires absolute protected paths")
	}
	root := filepath.Clean(trust.root)
	relative, e := filepath.Rel(root, path)
	if e != nil || relative == ".." || len(relative) > 3 && relative[:3] == "../" {
		return errors.New("operator path outside trusted root")
	}
	for current := path; ; current = filepath.Dir(current) {
		info, e := os.Lstat(current)
		if e != nil {
			return errors.New("operator protected path unavailable")
		}
		stat, ok := info.Sys().(*syscall.Stat_t)
		if !ok || stat.Uid != trust.uid || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm()&0022 != 0 {
			return errors.New("operator path is not protected")
		}
		if current == path && file && (!info.Mode().IsRegular() || info.Mode().Perm() != 0600) {
			return errors.New("operator profile requires private regular0600file")
		}
		if (current != path || !file) && !info.IsDir() {
			return errors.New("operator parent is not a directory")
		}
		if trust.inspectACL {
			if e := uaProfileACL(ctx, current); e != nil {
				return e
			}
		}
		if current == root {
			break
		}
		if filepath.Dir(current) == current {
			return errors.New("operator trust root mismatch")
		}
	}
	return nil
}
func readUAOperatorProfile(ctx context.Context, path string, trust uaProfileTrust) (uaOperatorProfile, error) {
	var out uaOperatorProfile
	if e := uaProtectedPath(ctx, path, trust, true); e != nil {
		return out, e
	}
	fd, e := syscall.Open(path, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if e != nil {
		return out, errors.New("operator profile unavailable")
	}
	f := os.NewFile(uintptr(fd), path)
	defer f.Close()
	info, e := f.Stat()
	if e != nil {
		return out, e
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Uid != trust.uid || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 {
		return out, errors.New("operator profile changed")
	}
	raw, e := io.ReadAll(io.LimitReader(f, 16385))
	if e != nil || len(raw) > 16384 {
		return out, errors.New("operator profile size rejected")
	}
	if e = uaOperatorUniqueJSON(raw); e != nil {
		return out, e
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(&out) != nil || dec.Decode(new(any)) != io.EOF {
		return uaOperatorProfile{}, errors.New("invalid operator profile")
	}
	if out.DatabaseURL == "" || out.Database == "" || out.Schema == "" || out.Role == "" || out.AppRole == "" || out.Role == out.AppRole || out.AccountID <= 0 || out.LedgerPath == "" || out.PolicyVersion == "" || out.AppScope != "research" && out.AppScope != "cohort" || out.AppScope == "research" && out.CohortVersion != "" || out.AppScope == "cohort" && out.CohortVersion == "" {
		return uaOperatorProfile{}, errors.New("invalid operator profile")
	}
	if e = uaProtectedPath(ctx, filepath.Dir(out.LedgerPath), trust, false); e != nil {
		return uaOperatorProfile{}, e
	}
	return out, nil
}

type UAOperatorHandle struct {
	Operator   *service.UAOperator
	Repository *postgres.Repository
	Context    context.Context
	Scope      domain.UAScope
	pool       *pgxpool.Pool
}

func (h *UAOperatorHandle) Close() { h.pool.Close() }

// OpenUAOperator has no generic DATABASE_URL fallback and no caller-selected actor or trusted UID.
func OpenUAOperator(ctx context.Context, path string, createLedger bool) (*UAOperatorHandle, error) {
	p, e := readUAOperatorProfile(ctx, path, uaProfileTrust{uid: 0, root: "/", inspectACL: true})
	if e != nil {
		return nil, e
	}
	cfg, e := pgxpool.ParseConfig(p.DatabaseURL)
	if e != nil {
		return nil, errors.New("operator database profile invalid")
	}
	cfg.MaxConns = 2
	cfg.ConnConfig.RuntimeParams["search_path"] = p.Schema
	pool, e := pgxpool.NewWithConfig(ctx, cfg)
	if e != nil {
		return nil, errors.New("operator database unavailable")
	}
	r := postgres.New(pool)
	db := domain.UAOperatorDBProfile{Database: p.Database, Schema: p.Schema, Role: p.Role, AppRole: p.AppRole, AccountID: p.AccountID}
	if e = r.ValidateUAOperatorProfile(ctx, db); e != nil {
		pool.Close()
		return nil, e
	}
	var ledger *ualedger.Ledger
	if createLedger {
		ledger, e = ualedger.Create(p.LedgerPath)
	} else {
		ledger, e = ualedger.Open(p.LedgerPath)
	}
	if e != nil {
		pool.Close()
		return nil, errors.New("operator ledger unavailable")
	}
	r.WithUALedgerGuard(ledger)
	operator, e := service.NewUAOperator(r, ledger, nil)
	if e != nil {
		pool.Close()
		return nil, e
	}
	return &UAOperatorHandle{Operator: operator, Repository: r, Context: domain.WithUAOperator(ctx, p.AccountID), Scope: domain.UAScope{AppScope: p.AppScope, CohortVersion: p.CohortVersion, PolicyVersion: p.PolicyVersion}, pool: pool}, nil
}

func uaOperatorUniqueJSON(raw []byte) error {
	bad := errors.New("invalid operator profile JSON")
	d := json.NewDecoder(bytes.NewReader(raw))
	token, e := d.Token()
	if e != nil || token != json.Delim('{') {
		return bad
	}
	seen := map[string]bool{}
	for d.More() {
		key, e := d.Token()
		if e != nil {
			return bad
		}
		name, ok := key.(string)
		if !ok || seen[name] {
			return bad
		}
		seen[name] = true
		var value json.RawMessage
		if d.Decode(&value) != nil {
			return bad
		}
	}
	if _, e = d.Token(); e != nil {
		return bad
	}
	if _, e = d.Token(); e != io.EOF {
		return bad
	}
	return nil
}

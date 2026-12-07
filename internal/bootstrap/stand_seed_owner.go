package bootstrap

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/repository/postgres"
)

type StandSeedOwnerOptions struct{ ProfileFile string }

// StandSeedOwnerProfile хранится только в protected0600 profile, не в runtime environment/API.
type StandSeedOwnerProfile struct {
	DatabaseURL          string `json:"database_url"`
	Database             string `json:"database"`
	Schema               string `json:"schema"`
	OwnerRole            string `json:"owner_role"`
	AppRole              string `json:"app_role"`
	MaintenanceRole      string `json:"maintenance_role"`
	UAProfileFile        string `json:"ua_profile_file"`
	PolicyVersion        string `json:"policy_version"`
	ActivationGeneration int64  `json:"activation_generation"`
	TargetID             string `json:"target_id"`
	PlanSHA256           string `json:"plan_sha256"`
	RecipeSHA256         string `json:"recipe_sha256"`
}

// StandSeedOwner не раскрывает owner repository как ordinary service store.
type StandSeedOwner struct {
	app, owner *postgres.Repository
	pool       *pgxpool.Pool
	profile    postgres.StandSeedApplicationProfile
	installer  func(context.Context, *postgres.Repository) error
}

func readStandSeedOwnerProfile(ctx context.Context, path string, acl bool) (p StandSeedOwnerProfile, err error) {
	trust := uaProfileTrust{uid: uint32(os.Getuid()), root: "/", inspectACL: acl}
	if e := uaProtectedPath(ctx, path, trust, true); e != nil {
		return p, e
	}
	f, e := os.OpenRoot("/")
	if e != nil {
		return p, e
	}
	defer f.Close()
	raw, e := standUpstreamRead(f, path[1:])
	if e != nil {
		return p, e
	}
	if len(raw) > 16384 || uaOperatorUniqueJSON(raw) != nil {
		return p, fmt.Errorf("invalid bounded stand owner profile")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(&p) != nil || dec.Decode(new(any)) != io.EOF {
		return p, fmt.Errorf("invalid stand owner profile")
	}
	if p.DatabaseURL == "" || p.Database == "" || p.Schema != "dev_stand" || p.OwnerRole == "" || p.AppRole == "" || p.MaintenanceRole == "" || p.OwnerRole == p.AppRole || p.OwnerRole == p.MaintenanceRole || p.AppRole == p.MaintenanceRole || p.UAProfileFile == "" || p.PolicyVersion == "" || p.ActivationGeneration < 1 || !domain.ValidFileSHA256("sha256:"+p.PlanSHA256) || !domain.ValidFileSHA256("sha256:"+p.RecipeSHA256) {
		return p, fmt.Errorf("explicit stand owner identity required")
	}
	return p, nil
}

func OpenStandSeedOwner(ctx context.Context, app *postgres.Repository, opt StandSeedOwnerOptions) (*StandSeedOwner, error) {
	if app == nil {
		return nil, fmt.Errorf("actual application repository required")
	}
	if e := requireStandUpstreamActor(ctx); e != nil {
		return nil, e
	}
	p, e := readStandSeedOwnerProfile(ctx, opt.ProfileFile, true)
	if e != nil {
		return nil, e
	}
	ua, e := readUAOperatorProfile(ctx, p.UAProfileFile, uaProfileTrust{uid: 0, root: "/", inspectACL: true})
	if e != nil {
		return nil, e
	}
	if ua.Database != p.Database || ua.Schema != p.Schema || ua.AppRole != p.AppRole || ua.Role != p.MaintenanceRole || ua.PolicyVersion != p.PolicyVersion {
		return nil, fmt.Errorf("stand owner and protected UA identity differ")
	}
	cfg, e := pgxpool.ParseConfig(p.DatabaseURL)
	if e != nil {
		return nil, fmt.Errorf("stand owner database profile invalid")
	}
	if cfg.ConnConfig.User != p.OwnerRole || cfg.ConnConfig.Database != p.Database {
		return nil, fmt.Errorf("stand owner connection identity mismatch")
	}
	cfg.MaxConns = 2
	cfg.ConnConfig.RuntimeParams["search_path"] = p.Schema
	pool, e := pgxpool.NewWithConfig(ctx, cfg)
	if e != nil {
		return nil, fmt.Errorf("stand owner unavailable")
	}
	h := &StandSeedOwner{app: app, owner: postgres.New(pool), pool: pool, profile: postgres.StandSeedApplicationProfile{Database: p.Database, Schema: p.Schema, OwnerRole: p.OwnerRole, AppRole: p.AppRole, MaintenanceRole: p.MaintenanceRole, PolicyVersion: p.PolicyVersion, ActivationGeneration: p.ActivationGeneration, TargetID: p.TargetID, PlanSHA256: p.PlanSHA256, RecipeSHA256: p.RecipeSHA256}}
	if e = h.validate(ctx); e != nil {
		pool.Close()
		return nil, e
	}
	return h, nil
}
func (h *StandSeedOwner) validate(ctx context.Context) error {
	if h == nil || h.pool == nil || h.owner == nil || h.app == nil {
		return fmt.Errorf("open stand owner handle required")
	}
	if e := requireStandUpstreamActor(ctx); e != nil {
		return e
	}
	return h.owner.ValidateStandSeedApplicationBoundary(ctx, h.app, h.profile)
}
func (h *StandSeedOwner) Close() {
	if h != nil && h.pool != nil {
		h.pool.Close()
	}
}
func (h *StandSeedOwner) ProvisionStandSeedApplication(ctx context.Context, target, planSHA string) error {
	if h == nil || target != h.profile.TargetID || planSHA != h.profile.PlanSHA256 {
		return fmt.Errorf("approved stand target/plan required")
	}
	if e := h.validate(ctx); e != nil {
		return e
	}
	return h.owner.ProvisionStandSeedApplication(ctx, h.app, h.profile)
}
func (h *StandSeedOwner) PublishStandSeedUpstreamCredentials(ctx context.Context, b domain.StandSeedBinding, reader, writer postgres.StandSeedCredential) error {
	if h == nil || b.TargetID != h.profile.TargetID || b.PlanSHA256 != h.profile.PlanSHA256 || b.RecipeSHA256 != h.profile.RecipeSHA256 {
		return fmt.Errorf("approved upstream binding required")
	}
	if e := h.validate(ctx); e != nil {
		return e
	}
	if e := h.owner.PublishStandSeedApplicationCredentials(ctx, h.profile, b, reader, writer); e != nil {
		return e
	}
	// Actual app connection must see the exact committed binding and ordinary path.
	return h.app.VerifyStandSeedUpstreamPublication(ctx, b)
}

// WithCaptureGuardInstaller принимает только trusted compiled bootstrap callback Task6.
func (h *StandSeedOwner) WithCaptureGuardInstaller(installer func(context.Context, *postgres.Repository) error) *StandSeedOwner {
	h.installer = installer
	return h
}
func (h *StandSeedOwner) InstallCaptureGuard(ctx context.Context) error {
	if e := h.validate(ctx); e != nil {
		return e
	}
	if h.installer == nil {
		return fmt.Errorf("explicit capture guard installer required")
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if e := h.installer(ctx, h.owner); e != nil {
		return e
	}
	return h.validate(ctx)
}

func (h *StandSeedOwner) standSeedPublisherFor(app *postgres.Repository, target, plan, recipe string) bool {
	return h != nil && h.app == app && h.pool != nil && h.profile.TargetID == target && h.profile.PlanSHA256 == plan && h.profile.RecipeSHA256 == recipe
}

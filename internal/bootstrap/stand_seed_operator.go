package bootstrap

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/adapter/spreadsheet"
	"github.com/effitech-pulse/pulse-backend/internal/config"
	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/repository/postgres"
	"github.com/effitech-pulse/pulse-backend/internal/service"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// StandSeedExternalEvidence is fresh operator-captured Docker/Health evidence,
// independent of the approved lock. It cannot supply database-derived dimensions.
type StandSeedExternalEvidence struct {
	SchemaVersion            int       `json:"schema_version"`
	TargetID                 string    `json:"target_id"`
	ObservedAt               time.Time `json:"observed_at"`
	OperatorExecutableSHA256 string    `json:"operator_executable_sha256"`
	RuntimeSHA256            string    `json:"runtime_sha256"`
	SourceSHA256             string    `json:"source_sha256"`
	CapabilitiesSHA256       string    `json:"capabilities_sha256"`
	ModelSHA256              string    `json:"model_sha256"`
	CohortVersion            string    `json:"cohort_version"`
	RetainedActorIDs         []int64   `json:"retained_actor_ids"`
}

func validateStandExternal(v StandSeedExternalEvidence, p domain.StandSeedPlan, target, executableSHA string, now time.Time) error {
	_, offset := v.ObservedAt.Zone()
	id, e := uuid.Parse(v.TargetID)
	if offset != 0 || e != nil || id == uuid.Nil || id.String() != v.TargetID || v.TargetID != target || v.SchemaVersion != 1 || now.Sub(v.ObservedAt) > 120*time.Second || v.ObservedAt.After(now.Add(5*time.Second)) || v.OperatorExecutableSHA256 != executableSHA || (v.CohortVersion != "dev100-v1" && v.CohortVersion != "stand-fleet-v1") || p.Fingerprint == "" {
		return fmt.Errorf("fresh independent runtime evidence identity/TTL mismatch")
	}
	for _, hash := range []string{v.OperatorExecutableSHA256, v.RuntimeSHA256, v.SourceSHA256, v.CapabilitiesSHA256, v.ModelSHA256} {
		if !standDigest(hash) {
			return fmt.Errorf("runtime evidence digest missing")
		}
	}
	if len(v.RetainedActorIDs) == 0 || len(v.RetainedActorIDs) > 100 {
		return fmt.Errorf("explicit retained actor allowlist required")
	}
	for i, id := range v.RetainedActorIDs {
		if id <= 0 || i > 0 && id <= v.RetainedActorIDs[i-1] {
			return fmt.Errorf("retained actor allowlist must be distinct sorted IDs")
		}
	}
	return nil
}

type StandSeedOperatorOptions struct {
	Model                   StandSeedModelOptions
	OwnerProfileFile        string
	Upstream                StandSeedUpstreamOptions
	CollectionCycles        int
	CollectionDeadline      time.Duration
	RetentionStage          string
	RetentionBatch          int
	DatabaseURL             string
	TargetID                string
	RuntimeEvidencePath     string
	OperatorCredentialsPath string
	CredentialsOut          string
	RecipeDirectory         string
	RecipeManifestSHA256    string
	UAOperatorProfile       string
	Application             config.Config
}
type StandSeedOperator struct {
	options    StandSeedOperatorOptions
	plan       domain.StandSeedPlan
	pool       *pgxpool.Pool
	repository *postgres.Repository
	access     *service.Access
	credential domain.DevCredential
	token      string
	evidence   StandSeedExternalEvidence
	observed   *domain.StandSeedLock
}

// OpenStandSeedOperator connects only the explicit operator DSN. It performs no
// migrations, activation changes, grants, credential generation or seed writes.
func OpenStandSeedOperator(ctx context.Context, p domain.StandSeedPlan, o StandSeedOperatorOptions) (*StandSeedOperator, error) {
	if o.DatabaseURL == "" {
		return nil, fmt.Errorf("STAND_SEED_DATABASE_URL required")
	}
	cfg, e := pgxpool.ParseConfig(o.DatabaseURL)
	if e != nil {
		return nil, fmt.Errorf("invalid isolated stand DSN")
	}
	cfg.MaxConns = 2
	if o.Model.Stage != "" {
		cfg.MaxConns = 3
	}
	cfg.ConnConfig.ConnectTimeout = 5 * time.Second
	cfg.ConnConfig.RuntimeParams["search_path"] = "dev_stand"
	pool, e := pgxpool.NewWithConfig(ctx, cfg)
	if e != nil {
		return nil, fmt.Errorf("stand database unavailable")
	}
	if e = pool.Ping(ctx); e != nil {
		pool.Close()
		return nil, fmt.Errorf("stand database unavailable")
	}
	r := postgres.New(pool).WithExecutionProfile("local", "cohort").WithAuditRetentionDays(400)
	access, e := service.NewAccess(r, true)
	if e != nil {
		pool.Close()
		return nil, e
	}
	return &StandSeedOperator{options: o, plan: p, pool: pool, repository: r, access: access.WithRBACMode(domain.RBACEnforce)}, nil
}
func (s *StandSeedOperator) Close() {
	if s.token != "" {
		_ = s.access.Logout(context.Background(), s.token)
	}
	s.pool.Close()
}
func (s *StandSeedOperator) ObserveStandSeed(ctx context.Context) (domain.StandSeedLock, error) {
	var out domain.StandSeedLock
	raw, e := readStandPrivate(s.options.RuntimeEvidencePath, 32768)
	if e != nil {
		return out, e
	}
	var proof StandSeedExternalEvidence
	if e = decodeStandJSON(raw, &proof); e != nil {
		return out, e
	}
	path, e := os.Executable()
	if e != nil {
		return out, e
	}
	binary, e := os.Open(path)
	if e != nil {
		return out, e
	}
	h := sha256.New()
	_, e = io.Copy(h, binary)
	_ = binary.Close()
	if e != nil {
		return out, e
	}
	if e = validateStandExternal(proof, s.plan, s.options.TargetID, hex.EncodeToString(h.Sum(nil)), time.Now().UTC()); e != nil {
		return out, e
	}
	db, e := s.repository.ObserveStandSeedDatabase(ctx, proof.CohortVersion)
	if e != nil {
		return out, e
	}
	if db.Schema != "dev_stand" || db.SchemaVersion < 29 {
		return out, fmt.Errorf("isolated dev_stand schema29+ required")
	}
	configRaw, _ := json.Marshal(s.plan.Config)
	out = domain.StandSeedLock{SchemaVersion: 1, TargetID: proof.TargetID, DatabaseIdentity: db.DatabaseIdentity, Schema: db.Schema, SchemaVersionDB: db.SchemaVersion, RuntimeSHA256: proof.RuntimeSHA256, SourceSHA256: proof.SourceSHA256, ConfigSHA256: standBytesSHA(configRaw), CapabilitiesSHA256: proof.CapabilitiesSHA256, ModelSHA256: proof.ModelSHA256, CohortSHA256: db.CohortSHA256, SourceProfilesSHA256: db.SourceProfilesSHA256}
	s.repository.WithUAProducer("cohort", proof.CohortVersion, "api").WithUASources(true, domain.UASourceCapabilities{Wells: true, Telemetry: true, Risks: true, PeriodChecks: true, FileChecks: s.options.Application.FileCheckMode == "synthetic", EquipmentPassport: true, Tasks: true})
	configureUALedgerGuard(s.repository, s.options.Application.UALedgerPath)
	s.evidence = proof
	s.observed = &out
	return out, nil
}
func (s *StandSeedOperator) actor(ctx context.Context) (context.Context, error) {
	if s.token == "" {
		raw, e := readStandPrivate(s.options.OperatorCredentialsPath, 4096)
		if e != nil {
			return ctx, e
		}
		if e = decodeStandJSON(raw, &s.credential); e != nil {
			return ctx, e
		}
		if s.credential.Login == "" || s.credential.Password == "" {
			return ctx, fmt.Errorf("actual operator credential required")
		}
		_, s.token, e = s.access.Login(ctx, s.credential.Login, s.credential.Password, "standseed-operator")
		if e != nil {
			return ctx, e
		}
	}
	principal, e := s.access.Identify(ctx, s.token)
	if e != nil {
		return ctx, e
	}
	ctx = domain.WithRBACMode(domain.WithPrincipal(ctx, principal), domain.RBACEnforce)
	ctx = domain.WithUASessionDigest(ctx, standBytesSHA([]byte(s.token)))
	if e = s.repository.StandSeedFreshOperatorContext(ctx); e != nil {
		return ctx, e
	}
	return ctx, nil
}
func (s *StandSeedOperator) verifyPeople(ctx context.Context) error {
	actor, _ := domain.CurrentPrincipal(ctx)
	for _, p := range s.plan.Personas {
		owned, e := s.repository.StandSeedOwnedObject(ctx, s.options.TargetID, "account", p.Login)
		if e != nil {
			return e
		}
		view, e := s.repository.AccountAccessView(ctx, *actor.AccountID, owned.ObjectID)
		if e != nil {
			return e
		}
		if !view.Account.Active || view.Profile == nil || view.Profile.JobTitle == nil || *view.Profile.JobTitle != p.JobTitle {
			return fmt.Errorf("current owned profile changed: %s", p.Login)
		}
		for _, permission := range standSeedRolePermissions(p.Role) {
			if e = view.Authorization.Require(permission); e != nil {
				return fmt.Errorf("current owned permissions changed: %s", p.Login)
			}
		}
		if p.ManagerLogin != "" {
			manager, e := s.repository.StandSeedOwnedObject(ctx, s.options.TargetID, "account", p.ManagerLogin)
			if e != nil {
				return e
			}
			if view.Profile.ManagerID == nil || *view.Profile.ManagerID != manager.ObjectID {
				return fmt.Errorf("current manager changed: %s", p.Login)
			}
		}
		if p.NGDUKey != "" {
			ngdu, e := s.repository.StandSeedOwnedObject(ctx, s.options.TargetID, "ngdu", p.NGDUKey)
			if e != nil {
				return e
			}
			if view.Authorization.Organization == nil || view.Authorization.Organization.NGDUID == nil || *view.Authorization.Organization.NGDUID != ngdu.ObjectID || view.Profile.Workplace.Reference == nil || view.Profile.Workplace.Reference.NGDUID != ngdu.ObjectID {
				return fmt.Errorf("current owned scope changed: %s", p.Login)
			}
			if p.DepartmentKey != "" {
				dep, e := s.repository.StandSeedOwnedObject(ctx, s.options.TargetID, "department", p.DepartmentKey)
				if e != nil {
					return e
				}
				if view.Authorization.Organization.DepartmentID == nil || *view.Authorization.Organization.DepartmentID != dep.ObjectID || view.Profile.Workplace.Reference.DepartmentID == nil || *view.Profile.Workplace.Reference.DepartmentID != dep.ObjectID {
					return fmt.Errorf("current department scope changed: %s", p.Login)
				}
			}
		} else if !view.Authorization.FullApplicationScope() {
			return fmt.Errorf("current seed admin scope changed")
		}
	}
	return nil
}
func (s *StandSeedOperator) verify(ctx context.Context, phase string) error {
	ctx, e := s.actor(ctx)
	if e != nil {
		return e
	}
	if e = s.repository.VerifyStandSeedPhase(ctx, s.options.TargetID, s.plan, phase); e != nil {
		return e
	}
	if phase != "catalog" {
		return s.verifyPeople(ctx)
	}
	return nil
}
func (s *StandSeedOperator) ExecuteStandSeedPhase(ctx context.Context, mode, phase string, p domain.StandSeedPlan) (domain.StandSeedReport, error) {
	out := domain.StandSeedReport{Fingerprint: p.Fingerprint, Mode: mode, Phase: phase, Status: "pending"}
	if mode == "model" || mode == "collect" || mode == "retention" {
		mode = "apply"
	}
	if p.Fingerprint != s.plan.Fingerprint || (phase != "catalog" && phase != "people" && phase != "domain" && phase != "tasks" && phase != "model" && phase != "upstream" && phase != "collect" && phase != "retention") || (mode != "apply" && mode != "resume" && mode != "verify") {
		return out, fmt.Errorf("unconnected full-stand/model/storage port; explicit owned domain phase required")
	}
	if s.observed == nil {
		return out, fmt.Errorf("fresh admitted runtime observation required")
	}
	admitted := *s.observed
	e := s.repository.WithDevSeedLock(ctx, func() error {
		current, e := s.ObserveStandSeed(ctx)
		if e != nil {
			return e
		}
		if current != admitted {
			return fmt.Errorf("runtime changed before phase lock")
		}
		if current.SchemaVersionDB < 30 {
			return fmt.Errorf("explicit additive schema30 migration required before writes")
		}
		actor, e := s.actor(ctx)
		if e != nil {
			return e
		}
		if phase == "model" {
			if mode == "verify" {
				if e := s.verifyModelPublication(actor); e != nil {
					return e
				}
				out.Status = "phase_verified"
				out.Completed = true
				return nil
			}
			status, e := s.executeModelStage(actor)
			if e != nil {
				return e
			}
			out.Status = status
			out.Completed = s.options.Model.Stage == "publish"
			return nil
		}
		if phase == "upstream" || phase == "collect" || phase == "retention" {
			status, complete, e := s.executeStorageStage(actor, mode, phase)
			if e != nil {
				return e
			}
			out.Status = status
			out.Completed = complete
			return nil
		}
		if mode == "verify" {
			if e = s.verify(actor, phase); e != nil {
				return e
			}
			out.Status = "phase_verified"
			out.Completed = true
			return nil
		}
		if phase == "catalog" && !slices.Contains(s.evidence.RetainedActorIDs, *mustOperatorAccount(actor)) {
			return fmt.Errorf("retained source allowlist must include actual existing operator")
		}
		if phase == "catalog" {
			if e = s.admitStandSeedCatalog(actor, p, func(ctx context.Context) error {
				owner, e := s.openOwner(ctx)
				if e != nil {
					return e
				}
				defer owner.Close()
				return owner.ProvisionStandSeedApplication(ctx, s.options.TargetID, p.Fingerprint)
			}); e != nil {
				return e
			}
		} else if e = s.repository.RegisterStandSeedManifest(actor, s.options.TargetID, p); e != nil {
			return e
		}

		credentials, e := StandSeedCredentials(s.options.CredentialsOut, p)
		if e != nil {
			return e
		}
		opts := StandSeedDomainOptions{Operator: s.credential, Credentials: credentials, Access: s.access, Verify: func(ctx context.Context, _ domain.StandSeedPlan) error { return s.verify(ctx, "tasks") }}
		if phase == "catalog" {
			oldScope, e := service.NewFundScope(actor, s.repository, s.evidence.CohortVersion)
			if e != nil {
				return e
			}
			c := s.options.Application
			c.AuthMode = "local"
			c.AppScope = "cohort"
			c.CohortVersion = s.evidence.CohortVersion
			if _, _, _, _, e = buildUAAccess(actor, c, s.repository, oldScope); e != nil {
				return e
			}
		} else {
			if s.evidence.CohortVersion != "stand-fleet-v1" {
				return fmt.Errorf("fresh aggregate1100 runtime admission required after catalog capture")
			}
			scope, e := service.NewFundScope(actor, s.repository, "stand-fleet-v1")
			if e != nil {
				return e
			}
			c := s.options.Application
			c.AuthMode = "local"
			c.AppScope = "cohort"
			c.CohortVersion = "stand-fleet-v1"
			opts.UA, opts.Tasks, opts.Results, _, e = buildUAAccess(actor, c, s.repository, scope)
			if e != nil {
				return e
			}
			opts.Passports, e = service.NewEquipmentPassports(s.repository, spreadsheet.PassportCodec{}, service.PassportOptions{Scope: scope, AppScope: "cohort", CohortVersion: "stand-fleet-v1", Location: time.FixedZone("Europe/Moscow", 10800)})
			if e != nil {
				return e
			}
			opts.Works, e = service.NewWorkRecords(s.repository, spreadsheet.WorkCodec{}, service.WorkOptions{Scope: scope, AppScope: "cohort", CohortVersion: "stand-fleet-v1"})
			if e != nil {
				return e
			}
			opts.Operating, e = service.NewOperatingReports(s.repository, spreadsheet.OperatingReportEncoder{}, service.OperatingOptions{Scope: scope, AppScope: "cohort", CohortVersion: "stand-fleet-v1"})
			if e != nil {
				return e
			}
			if phase == "people" {
				maintenance, e := OpenUAOperator(actor, s.options.UAOperatorProfile, false)
				if e != nil {
					return e
				}
				defer maintenance.Close()
				if maintenance.Scope.AppScope != "cohort" || maintenance.Scope.CohortVersion != "stand-fleet-v1" {
					return fmt.Errorf("aggregate UA maintenance profile required")
				}
				opts.UAOperator = maintenance.Operator
				opts.GrantScope = func(context.Context) (context.Context, domain.UAScope, error) {
					return maintenance.Context, maintenance.Scope, nil
				}
			}
			if phase == "domain" {
				source, e := OpenStandRecipeExport(s.options.RecipeDirectory, s.options.RecipeManifestSHA256, p)
				if e != nil {
					return e
				}
				source.target = s.options.TargetID
				opts.Recipe = source
			}
		}
		client, e := NewStandSeedDomainClient(s.repository, p, s.options.TargetID, opts)
		if e != nil {
			return e
		}
		defer client.Close(context.Background())
		report, e := service.PopulateStandSeedDomainPhase(actor, p, client, phase)
		if e != nil {
			return e
		}
		if phase == "catalog" {
			if !slices.Contains(s.evidence.RetainedActorIDs, *mustOperatorAccount(actor)) {
				return fmt.Errorf("retained source allowlist must include actual existing operator")
			}
			if e = s.repository.CaptureStandSeedFunds(actor, s.options.TargetID, p, s.evidence.RetainedActorIDs); e != nil {
				return e
			}
		}
		if e = s.verify(actor, phase); e != nil {
			return e
		}
		report.Mode = mode
		report.Status = "phase_completed"
		out = report
		return nil
	})
	return out, e
}
func mustOperatorAccount(ctx context.Context) *int64 {
	p, _ := domain.CurrentPrincipal(ctx)
	return p.AccountID
}

// admitStandSeedCatalog is called only after fresh observation/schema/actor
// admission inside the target lock. Provision is the protected owner adapter.
func (s *StandSeedOperator) admitStandSeedCatalog(ctx context.Context, p domain.StandSeedPlan, provision func(context.Context) error) error {
	// First-run app roles intentionally have no schema30 journal privileges.
	// The explicit owner adapter must provision them before retained ownership reads.
	if e := provision(ctx); e != nil {
		return e
	}
	if e := s.repository.ValidateStandRetainedActors(ctx, s.evidence.RetainedActorIDs); e != nil {
		return e
	}
	return s.repository.RegisterStandSeedManifest(ctx, s.options.TargetID, p)
}

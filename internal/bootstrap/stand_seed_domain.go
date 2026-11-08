package bootstrap

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"syscall"
	"time"

	"github.com/google/uuid"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/observability"
	"github.com/effitech-pulse/pulse-backend/internal/repository/postgres"
	"github.com/effitech-pulse/pulse-backend/internal/service"
)

// StandSeedCredentials publishes secrets once in an existing private directory.
// No reset/rewrite is performed on resume, including after a user's password edit.
func StandSeedCredentials(path string, p domain.StandSeedPlan) ([]domain.DevCredential, error) {
	if !filepath.IsAbs(path) {
		return nil, fmt.Errorf("absolute credentials path required")
	}
	parent, e := os.Lstat(filepath.Dir(path))
	if e != nil || !parent.IsDir() || parent.Mode().Perm() != 0700 {
		return nil, fmt.Errorf("private0700 credentials directory required")
	}
	if _, e = os.Lstat(path); e == nil {
		fd, e := syscall.Open(path, syscall.O_RDONLY|syscall.O_NOFOLLOW, 0)
		if e != nil {
			return nil, fmt.Errorf("unsafe credential file")
		}
		f := os.NewFile(uintptr(fd), path)
		defer f.Close()
		st, e := f.Stat()
		if e != nil || !st.Mode().IsRegular() || st.Mode().Perm() != 0600 {
			return nil, fmt.Errorf("regular0600 credential file required")
		}
		var out []domain.DevCredential
		dec := json.NewDecoder(io.LimitReader(f, 32769))
		dec.DisallowUnknownFields()
		if e = dec.Decode(&out); e != nil {
			return nil, fmt.Errorf("invalid credentials")
		}
		var extra any
		if dec.Decode(&extra) != io.EOF {
			return nil, fmt.Errorf("extra credential data")
		}
		if e = validateStandCredentials(p, out); e != nil {
			return nil, e
		}
		return out, nil
	} else if !os.IsNotExist(e) {
		return nil, e
	}
	out := make([]domain.DevCredential, len(p.Personas))
	for i, v := range p.Personas {
		var b [24]byte
		if _, e = rand.Read(b[:]); e != nil {
			return nil, e
		}
		out[i] = domain.DevCredential{Login: v.Login, Password: base64.RawURLEncoding.EncodeToString(b[:])}
	}
	raw, e := json.Marshal(out)
	if e != nil {
		return nil, e
	}
	f, e := os.CreateTemp(filepath.Dir(path), ".stand-credentials-*")
	if e != nil {
		return nil, e
	}
	defer os.Remove(f.Name())
	if e = f.Chmod(0600); e == nil {
		_, e = f.Write(raw)
	}
	if e == nil {
		e = f.Sync()
	}
	ce := f.Close()
	if e != nil {
		return nil, e
	}
	if ce != nil {
		return nil, ce
	}
	if e = os.Link(f.Name(), path); e != nil {
		return nil, fmt.Errorf("credential output already exists or cannot be published")
	}
	dir, e := os.Open(filepath.Dir(path))
	if e != nil {
		return nil, e
	}
	defer dir.Close()
	if e = dir.Sync(); e != nil {
		return nil, e
	}
	return out, nil
}
func validateStandCredentials(p domain.StandSeedPlan, c []domain.DevCredential) error {
	if len(p.Personas) != 81 || len(c) != 81 {
		return fmt.Errorf("exact81 credentials required")
	}
	seen := map[string]bool{}
	for i, v := range c {
		if v.Login != p.Personas[i].Login || len(v.Password) < 24 || len(v.Password) > 72 || seen[v.Password] {
			return fmt.Errorf("credential binding mismatch")
		}
		seen[v.Password] = true
	}
	return nil
}

// StandSeedRecipeSource is supplied by the bounded exact Data export adapter.
// It is never called by application report reads. No second physical formula.
type StandSeedRecipeSource interface {
	Daily(context.Context, domain.StandSeedPlan, domain.StandSeedMember, int64) (service.StandSeedDailyCapture, error)
	Operating(context.Context, domain.StandSeedPlan, domain.StandSeedMember, int64) ([]StandSeedOperatingInterval, error)
}
type StandSeedOperatingInterval struct {
	State domain.OperatingState `json:"state"`
	From  time.Time             `json:"from"`
	To    *time.Time            `json:"to"`
}

// StandSeedDomainOptions requires real services with their normal active policy.
// GrantScope is provided only by the already-validated maintenance entrypoint;
// this adapter never manufactures the UA operator marker or enables UA gates.
type StandSeedDomainOptions struct {
	Operator    domain.DevCredential
	Credentials []domain.DevCredential
	Access      *service.Access
	Passports   *service.EquipmentPassports
	Works       *service.WorkRecords
	Operating   *service.OperatingReports
	UA          *service.UAAccess
	Tasks       *service.UATasks
	Results     *service.UAResults
	UAOperator  *service.UAOperator
	GrantScope  func(context.Context) (context.Context, domain.UAScope, error)
	Recipe      StandSeedRecipeSource
	// Verify must check the current aggregate/ownership/security matrix, not a
	// historical success receipt. Missing verification prevents completion.
	Verify func(context.Context, domain.StandSeedPlan) error
}
type StandSeedDomainAdapter struct {
	r        *postgres.Repository
	p        domain.StandSeedPlan
	target   string
	opts     StandSeedDomainOptions
	tokens   map[string]string
	expected map[string]domain.StandSeedOperation
}

func NewStandSeedDomainClient(r *postgres.Repository, p domain.StandSeedPlan, target string, opts StandSeedDomainOptions) (*StandSeedDomainAdapter, error) {
	id, e := uuid.Parse(target)
	if e != nil || id == uuid.Nil || id.String() != target || r == nil || opts.Access == nil || opts.Operator.Login == "" || opts.Operator.Password == "" {
		return nil, fmt.Errorf("explicit stand target/store/operator required")
	}
	if e = validateStandCredentials(p, opts.Credentials); e != nil {
		return nil, e
	}
	ops, e := service.StandSeedDomainOperations(p)
	if e != nil {
		return nil, e
	}
	expected := map[string]domain.StandSeedOperation{}
	for _, op := range ops {
		expected[op.Key] = op
	}
	opts.Credentials = append([]domain.DevCredential(nil), opts.Credentials...)
	canonical, e := service.PlanStandSeed(p.Config)
	if e != nil {
		return nil, e
	}
	return &StandSeedDomainAdapter{r: r, p: canonical, target: target, opts: opts, tokens: map[string]string{}, expected: expected}, nil
}
func (c *StandSeedDomainAdapter) actor(ctx context.Context, login string) (context.Context, error) {
	token := c.tokens[login]
	if token == "" {
		credential := c.opts.Operator
		found := credential.Login == login
		if !found {
			for _, v := range c.opts.Credentials {
				if v.Login == login {
					credential = v
					found = true
					break
				}
			}
		}
		if !found {
			return ctx, fmt.Errorf("unknown seed actor")
		}
		_, t, e := c.opts.Access.Login(ctx, credential.Login, credential.Password, "standseed")
		if e != nil {
			return ctx, e
		}
		token = t
		c.tokens[login] = token
	}
	// Identify every operation; session revocation/epoch changes cannot be hidden
	// behind the adapter cache. The operator may explicitly recreate an adapter.
	principal, e := c.opts.Access.Identify(ctx, token)
	if e != nil {
		return ctx, e
	}
	sum := sha256.Sum256([]byte(token))
	ctx = domain.WithUASessionDigest(ctx, hex.EncodeToString(sum[:]))
	return domain.WithRBACMode(domain.WithPrincipal(ctx, principal), domain.RBACEnforce), nil
}
func (c *StandSeedDomainAdapter) Execute(ctx context.Context, provided domain.StandSeedOperation) (domain.StandSeedReceipt, error) {
	var zero domain.StandSeedReceipt
	expected, ok := c.expected[provided.Key]
	if !ok || provided.Commitment != expected.Commitment || !reflect.DeepEqual(provided.Request, expected.Request) || provided.TargetID != "" && provided.TargetID != c.target {
		return zero, fmt.Errorf("stand domain intent conflict")
	}
	ctx, e := c.actor(ctx, c.opts.Operator.Login)
	if e != nil {
		return zero, e
	}
	if e = c.r.CheckStandSeedCurrentAuthority(ctx, "users.read"); e != nil {
		return zero, e
	}
	var intent service.StandSeedDomainIntent
	if e = json.Unmarshal(expected.Request.Body, &intent); e != nil {
		return zero, e
	}
	permission := domain.Permission("users.read")
	switch intent.Kind {
	case "ngdu", "department":
		permission = "references.create"
	case "well":
		permission = "wells.create"
	case "account":
		permission = "users.create"
	case "role":
		permission = "roles.manage"
	case "authority":
		permission = "users.roles.assign"
	case "profile", "manager":
		permission = "users.update"
	case "employee-grant":
		permission = "access.manage_global"
	case "passports":
		permission = "equipment_passports.update"
	case "work", "replacement":
		permission = "work_records.update"
	case "operating":
		permission = "operating_states.update"
	case "daily":
		permission = "telemetry.read"
	case "task":
		permission = domain.UATasksEmployeeManage
	}
	if e = c.r.CheckStandSeedCurrentAuthority(ctx, permission); e != nil {
		return zero, e
	}
	op, e := c.r.BeginStandSeedOperation(ctx, c.target, provided.Key, provided.Request, provided.Commitment)
	if e != nil {
		return zero, e
	}
	var in service.StandSeedDomainIntent
	if e = json.Unmarshal(op.Request.Body, &in); e != nil {
		return zero, e
	}
	if in.Kind == "verify" {
		if c.opts.Verify == nil {
			return zero, fmt.Errorf("current stand domain verification required")
		}
		if e = c.opts.Verify(ctx, c.p); e != nil {
			return zero, e
		}
	}
	if op.State == "completed" {
		return *op.Receipt, nil
	}
	switch in.Kind {
	case "ngdu", "department", "well":
		return c.r.ApplyStandSeedCatalogObject(ctx, op)
	case "account":
		return c.r.ApplyStandSeedAccount(ctx, op, c.opts.Credentials[in.Ordinal].Password)
	}
	raw, objects, e := c.execute(ctx, op, in)
	if e != nil {
		return zero, e
	}
	out := domain.StandSeedReceipt{ReceiptID: op.Request.RequestID, Payload: raw, Objects: objects}
	if e = c.r.CompleteStandSeedOperation(ctx, op, out); e != nil {
		return zero, e
	}
	return out, nil
}
func (c *StandSeedDomainAdapter) prepared(ctx context.Context, key string, build func() (any, error)) (domain.StandSeedOperation, error) {
	key += "/prepared"
	if op, ok, e := c.r.ReadStandSeedOperation(ctx, c.target, key); e != nil || ok {
		return op, e
	}
	value, e := build()
	if e != nil {
		return domain.StandSeedOperation{}, e
	}
	raw, e := json.Marshal(value)
	if e != nil {
		return domain.StandSeedOperation{}, e
	}
	request := domain.StandSeedRequest{RequestID: service.DevOperationID(domain.DevSeedPlan{Fingerprint: c.p.Fingerprint}, key), Body: raw}
	hash, e := domain.StandSeedRequestCommitment(request)
	if e != nil {
		return domain.StandSeedOperation{}, e
	}
	return c.r.BeginStandSeedOperation(ctx, c.target, key, request, hash)
}
func standSeedJSON(v any, e error) (json.RawMessage, error) {
	if e != nil {
		return nil, e
	}
	return json.Marshal(v)
}
func (c *StandSeedDomainAdapter) execute(ctx context.Context, op domain.StandSeedOperation, in service.StandSeedDomainIntent) (json.RawMessage, []domain.StandSeedObject, error) {
	var raw json.RawMessage
	var objects []domain.StandSeedObject
	var e error
	switch in.Kind {
	case "role":
		raw, objects, e = c.role(ctx, op, in)
	case "authority", "profile", "manager":
		raw, e = c.person(ctx, op, in)
	case "employee-grant":
		raw, e = c.employeeGrants(ctx, op, in)
	case "passports":
		raw, e = c.passports(ctx, op, in)
		if e == nil {
			var receipt domain.PassportReceipt
			if e = json.Unmarshal(raw, &receipt); e == nil {
				objects = standSeedPassportObjects(in.Key, receipt)
			}
		}
	case "replacement", "work":
		raw, e = c.work(ctx, op, in)
		if e == nil {
			var receipt domain.WorkReceipt
			if e = json.Unmarshal(raw, &receipt); e == nil {
				for _, row := range receipt.Rows {
					b, _ := json.Marshal(row.Work)
					sum := sha256.Sum256(b)
					objects = append(objects, domain.StandSeedObject{Kind: "work", Key: op.Key, ObjectID: int64(row.Work.ID), OriginalRevision: int64(row.Work.Revision), OriginalSHA256: hex.EncodeToString(sum[:])})
				}
				if receipt.Passport != nil {
					objects = append(objects, standSeedPassportObjects(op.Key, *receipt.Passport)...)
				}
			}
		}
	case "operating":
		raw, e = c.operating(ctx, op, in)
	case "daily":
		raw, e = c.daily(ctx, op, in)
	case "task":
		raw, e = c.task(ctx, op, in)
		if e == nil {
			var outcome standSeedTaskOutcome
			if e = json.Unmarshal(raw, &outcome); e == nil {
				sum := sha256.Sum256(raw)
				objects = []domain.StandSeedObject{{Kind: "task", Key: in.Key, ObjectID: outcome.TaskID, OriginalRevision: outcome.Receipts[0].AppliedRevision, OriginalSHA256: hex.EncodeToString(sum[:])}}
			}
		}
	case "verify":
		raw = json.RawMessage(`{"current_verified":true}`)
	default:
		e = fmt.Errorf("unsupported stand domain operation")
	}
	return raw, objects, e
}
func (c *StandSeedDomainAdapter) owned(ctx context.Context, kind, key string) (int64, error) {
	v, e := c.r.StandSeedOwnedObject(ctx, c.target, kind, key)
	return v.ObjectID, e
}

// Access writes are journalled with the original graph/account revision and
// recover through the existing access audit event keyed by stable request_id.
func (c *StandSeedDomainAdapter) accessChange(ctx context.Context, key string, build func() (domain.AccessChange, error)) (json.RawMessage, error) {
	prepared, e := c.prepared(ctx, key, func() (any, error) {
		change, e := build()
		if e != nil {
			return nil, e
		}
		view, e := c.opts.Access.Preview(ctx, change, domain.AccessPageQuery{})
		if e != nil {
			return nil, e
		}
		return standSeedAccessApply{domain.AccessApply{Change: change, GraphRevision: view.GraphRevision, ActorEpoch: view.ActorEpoch, Fingerprint: view.Fingerprint}}, nil
	})
	if e != nil {
		return nil, e
	}
	if raw, found, e := c.r.StandSeedAccessEvent(ctx, prepared.Request.RequestID); e != nil || found {
		return raw, e
	}
	var apply domain.AccessApply
	if e = json.Unmarshal(prepared.Request.Body, &apply); e != nil {
		return nil, e
	}
	ctx = observability.WithRequestID(ctx, prepared.Request.RequestID)
	if _, e = c.opts.Access.Apply(ctx, apply, nil); e != nil {
		return nil, e
	}
	raw, found, e := c.r.StandSeedAccessEvent(ctx, prepared.Request.RequestID)
	if e == nil && !found {
		e = fmt.Errorf("stand access commit readback missing")
	}
	return raw, e
}
func standSeedRolePermissions(role string) []domain.Permission {
	if role == "admin" {
		out := []domain.Permission{}
		for _, p := range domain.PermissionCatalog() {
			out = append(out, p.Key)
		}
		return out
	}
	keys := []domain.Permission{"wells.read", "wells.export", "wells.history.read", "telemetry.read", "risks.read", "risks.explain", "checks.read", "alerts.read", "incidents.read", "references.read", "parameters.read", "analytics.read", "equipment_passports.read", "equipment_passports.history.read", "equipment_passports.export", "work_records.read", "work_records.history.read", "work_records.export", "operating_reports.read", "operating_reports.export", domain.UATasksSelf, domain.UAResultsSelfRead, domain.UAFeedbackSubmit}
	if role == "department_head" || role == "ngdu_director" || role == "chief_technologist" {
		keys = append(keys, domain.UAWorkEmployeeRead, domain.UATasksEmployeeManage)
	}
	if role == "equipment_engineer" || role == "technologist" {
		keys = append(keys, "equipment_passports.update", "equipment_passports.import", "work_records.update", "work_records.import", "operating_states.update")
	}
	slices.Sort(keys)
	return slices.Compact(keys)
}
func (c *StandSeedDomainAdapter) role(ctx context.Context, op domain.StandSeedOperation, in service.StandSeedDomainIntent) (json.RawMessage, []domain.StandSeedObject, error) {
	raw, e := c.accessChange(ctx, op.Key, func() (domain.AccessChange, error) {
		return domain.AccessChange{Role: &domain.RoleAccessChange{Name: "stand.seed.v1." + in.Key, Description: "Синтетическая роль стенда; отдельна от должности", PermissionKeys: standSeedRolePermissions(in.Key)}}, nil
	})
	if e != nil {
		return nil, nil, e
	}
	var event struct {
		Roles []domain.AccessRole `json:"roles"`
	}
	if e = json.Unmarshal(raw, &event); e != nil {
		return nil, nil, e
	}
	for _, r := range event.Roles {
		if r.Name == "stand.seed.v1."+in.Key {
			b, _ := json.Marshal(r)
			sum := sha256.Sum256(b)
			return raw, []domain.StandSeedObject{{Kind: "role", Key: in.Key, ObjectID: r.ID, OriginalRevision: r.Revision, OriginalSHA256: hex.EncodeToString(sum[:])}}, nil
		}
	}
	return nil, nil, fmt.Errorf("owned role readback missing")
}
func (c *StandSeedDomainAdapter) person(ctx context.Context, op domain.StandSeedOperation, in service.StandSeedDomainIntent) (json.RawMessage, error) {
	persona := c.p.Personas[in.Ordinal]
	return c.accessChange(ctx, op.Key, func() (domain.AccessChange, error) {
		id, e := c.owned(ctx, "account", persona.Login)
		if e != nil {
			return domain.AccessChange{}, e
		}
		actor, _ := domain.CurrentPrincipal(ctx)
		view, e := c.r.AccountAccessView(ctx, *actor.AccountID, id)
		if e != nil {
			return domain.AccessChange{}, e
		}
		a := view.Account
		change := domain.UserAccessChange{ID: &id, Login: a.Login, Name: a.Name, Active: a.Active, Revision: a.Revision, RoleIDs: append([]int64{}, view.Authorization.Assignments.DirectRoleIDs...), GroupIDs: []int64{}}
		for _, g := range view.Authorization.Assignments.Groups {
			change.GroupIDs = append(change.GroupIDs, g.ID)
		}
		if in.Kind == "authority" {
			role, e := c.owned(ctx, "role", persona.Role)
			if e != nil {
				return domain.AccessChange{}, e
			}
			change.RoleIDs = append(change.RoleIDs, role)
		} else {
			if view.Profile == nil {
				return domain.AccessChange{}, fmt.Errorf("profile unavailable")
			}
			profile := devProfileInput(*view.Profile)
			if in.Kind == "profile" {
				profile.JobTitle = domain.Field[string]{Present: true, Value: persona.JobTitle}
				if persona.NGDUKey != "" {
					n, e := c.owned(ctx, "ngdu", persona.NGDUKey)
					if e != nil {
						return domain.AccessChange{}, e
					}
					d := domain.Field[int64]{Present: true, Null: persona.DepartmentKey == ""}
					if !d.Null {
						d.Value, e = c.owned(ctx, "department", persona.DepartmentKey)
						if e != nil {
							return domain.AccessChange{}, e
						}
					}
					profile.Workplace.Value.Reference = domain.Field[domain.WorkplaceReferenceInput]{Present: true, Value: domain.WorkplaceReferenceInput{NGDUID: domain.Field[int64]{Present: true, Value: n}, DepartmentID: d}}
				}
			} else {
				m, e := c.owned(ctx, "account", persona.ManagerLogin)
				if e != nil {
					return domain.AccessChange{}, e
				}
				profile.ManagerID = domain.Field[int64]{Present: true, Value: m}
			}
			change.Profile = domain.Field[domain.ProfileInput]{Present: true, Value: profile}
		}
		return domain.AccessChange{User: &change}, nil
	})
}
func (c *StandSeedDomainAdapter) employeeGrants(ctx context.Context, op domain.StandSeedOperation, in service.StandSeedDomainIntent) (json.RawMessage, error) {
	if c.opts.UAOperator == nil || c.opts.GrantScope == nil {
		return nil, fmt.Errorf("validated UA maintenance grant port required")
	}
	persona := c.p.Personas[in.Ordinal]
	viewer, e := c.owned(ctx, "account", persona.ManagerLogin)
	if e != nil {
		return nil, e
	}
	subject, e := c.owned(ctx, "account", persona.Login)
	if e != nil {
		return nil, e
	}
	authority, e := c.r.Authorization(ctx, subject)
	if e != nil || authority.Organization == nil {
		return nil, fmt.Errorf("subject current scope unavailable")
	}
	receipts := []domain.UAGrantReceipt{}
	for _, permission := range []domain.Permission{domain.UATasksEmployeeManage, domain.UAWorkEmployeeRead} {
		key := op.Key + "/" + string(permission)
		prepared, e := c.prepared(ctx, key, func() (any, error) {
			grantCtx, scope, e := c.opts.GrantScope(ctx)
			if e != nil {
				return nil, e
			}
			request := service.DevOperationID(domain.DevSeedPlan{Fingerprint: c.p.Fingerprint}, key)
			input := domain.UAGrantChange{RequestID: request, ViewerID: viewer, SubjectID: subject, Permission: permission, AppScope: scope.AppScope, CohortVersion: scope.CohortVersion, Organization: *authority.Organization, ExpectedRevision: 0}
			preview, e := c.opts.UAOperator.PreviewGrant(grantCtx, scope, input)
			if e != nil {
				return nil, e
			}
			return struct {
				Input  domain.UAGrantChange
				Digest string
			}{input, preview.Digest}, nil
		})
		if e != nil {
			return nil, e
		}
		var saved struct {
			Input  domain.UAGrantChange
			Digest string
		}
		if e = json.Unmarshal(prepared.Request.Body, &saved); e != nil {
			return nil, e
		}
		grantCtx, scope, e := c.opts.GrantScope(ctx)
		if e != nil {
			return nil, e
		}
		receipt, e := c.opts.UAOperator.ApplyGrant(grantCtx, scope, saved.Input, saved.Digest)
		if e != nil {
			return nil, e
		}
		receipts = append(receipts, receipt)
	}
	return json.Marshal(receipts)
}
func (c *StandSeedDomainAdapter) passportReceipt(ctx context.Context, request string) (json.RawMessage, bool, error) {
	raw, e := c.r.DevPassportReceipt(ctx, request)
	if e != nil || raw == nil {
		return nil, false, e
	}
	var receipt domain.PassportReceipt
	if e = json.Unmarshal(raw, &receipt); e != nil {
		return nil, false, e
	}
	v, e := c.opts.Passports.Receipt(ctx, receipt.ID)
	b, e := standSeedJSON(v, e)
	return b, true, e
}
func (c *StandSeedDomainAdapter) workReceipt(ctx context.Context, request string) (json.RawMessage, bool, error) {
	raw, e := c.r.DevWorkReceipt(ctx, request)
	if e != nil || raw == nil {
		return nil, false, e
	}
	var receipt domain.WorkReceipt
	if e = json.Unmarshal(raw, &receipt); e != nil {
		return nil, false, e
	}
	v, e := c.opts.Works.Receipt(ctx, receipt.ID)
	b, e := standSeedJSON(v, e)
	return b, true, e
}
func (c *StandSeedDomainAdapter) passports(ctx context.Context, op domain.StandSeedOperation, in service.StandSeedDomainIntent) (json.RawMessage, error) {
	if c.opts.Passports == nil {
		return nil, fmt.Errorf("passport service required")
	}
	if raw, found, e := c.passportReceipt(ctx, op.Request.RequestID); e != nil || found {
		return raw, e
	}
	prepared, e := c.prepared(ctx, op.Key, func() (any, error) {
		member := c.p.Members[in.Ordinal]
		id, e := c.owned(ctx, "well", member.Number)
		if e != nil {
			return nil, e
		}
		well, e := c.r.Well(ctx, id)
		if e != nil {
			return nil, e
		}
		rows := []domain.PassportMutation{}
		for _, slot := range []domain.PassportSlot{"pump", "motor", "control_station"} {
			rows = append(rows, domain.PassportMutation{RowKey: op.Key + "/" + string(slot), WellID: domain.PassportID(id), ExpectedWellRevision: domain.PassportRevision(well.Revision), ExpectedPassportRevision: 0, Slot: slot, Action: "register", PassportAttributesPatch: domain.PassportAttributesPatch{Model: domain.Field[string]{Present: true, Value: "STAND synthetic " + string(slot)}, SerialNumber: domain.Field[string]{Present: true, Value: member.Number + "-" + string(slot)}}, InstalledOn: domain.Field[domain.PassportDate]{Present: true, Value: domain.PassportDate(c.p.Epoch.AddDate(0, 0, -1).Format(time.DateOnly))}})
		}
		return domain.PassportChangeSet{SchemaVersion: domain.PassportSchemaVersion, Rows: rows}, nil
	})
	if e != nil {
		return nil, e
	}
	var change domain.PassportChangeSet
	if e = json.Unmarshal(prepared.Request.Body, &change); e != nil {
		return nil, e
	}
	preview, e := c.opts.Passports.Prepare(ctx, change, domain.PassportProvenance{Source: "manual"})
	if e != nil {
		return nil, e
	}
	receipt, e := c.opts.Passports.Commit(ctx, domain.PassportCommitInput{PreviewID: preview.ID, Digest: preview.Digest, AcknowledgeWarnings: true, IdempotencyKey: op.Request.RequestID})
	return standSeedJSON(receipt, e)
}
func (c *StandSeedDomainAdapter) departmentPersona(department, role string) (domain.StandSeedPersona, error) {
	for _, p := range c.p.Personas {
		if p.DepartmentKey == department && p.Role == role {
			return p, nil
		}
	}
	return domain.StandSeedPersona{}, fmt.Errorf("department seed actor unavailable")
}
func (c *StandSeedDomainAdapter) work(ctx context.Context, op domain.StandSeedOperation, in service.StandSeedDomainIntent) (json.RawMessage, error) {
	if c.opts.Works == nil || c.opts.Passports == nil {
		return nil, fmt.Errorf("work/passport services required")
	}
	member := c.p.Members[in.Ordinal]
	engineer, e := c.departmentPersona(member.DepartmentKey, "equipment_engineer")
	if e != nil {
		return nil, e
	}
	ctx, e = c.actor(ctx, engineer.Login)
	if e != nil {
		return nil, e
	}
	if raw, found, e := c.workReceipt(ctx, op.Request.RequestID); e != nil || found {
		return raw, e
	}
	prepared, e := c.prepared(ctx, op.Key, func() (any, error) {
		id, e := c.owned(ctx, "well", member.Number)
		if e != nil {
			return nil, e
		}
		well, e := c.r.Well(ctx, id)
		if e != nil {
			return nil, e
		}
		kind := []string{"inspection", "maintenance"}[(in.Ordinal/6)%2]
		day := c.p.Epoch.AddDate(0, 0, 1+(in.Ordinal%80)).Format(time.DateOnly)
		row := domain.WorkMutation{RowKey: op.Key, Action: "create", Intent: "historical_fact", WellID: domain.PassportID(id), ExpectedWellRevision: domain.PassportRevision(well.Revision), SourceNamespace: "stand_seed_v1", SourceRecordKey: op.Key, Kind: domain.Field[string]{Present: true, Value: kind}, Description: domain.Field[string]{Present: true, Value: "Синтетическая плановая работа стенда"}, CompletedOn: domain.Field[domain.PassportDate]{Present: true, Value: domain.PassportDate(day)}, Performer: domain.Field[string]{Present: true, Value: engineer.Name}, SourceReference: domain.Field[string]{Present: true, Value: "stand-physical-v1"}}
		if in.Kind == "replacement" {
			view, e := c.opts.Passports.Read(ctx, domain.PassportID(id))
			if e != nil {
				return nil, e
			}
			var current *domain.PassportInstallation
			for i := range view.Slots {
				if view.Slots[i].Slot == domain.PassportSlotPump {
					current = &view.Slots[i]
					break
				}
			}
			if current == nil {
				return nil, fmt.Errorf("owned current pump unavailable")
			}
			row.Intent = "apply_replacement"
			row.Kind.Value = "replacement"
			row.Equipment = &domain.WorkEquipmentPatch{Slot: current.Slot}
			row.Replacement = &domain.PassportMutation{WellID: view.WellID, ExpectedWellRevision: view.WellRevision, ExpectedPassportRevision: view.Revision, Slot: current.Slot, Action: "replace", ComponentID: current.ComponentID, InstallationID: current.ID, PassportAttributesPatch: domain.PassportAttributesPatch{Model: domain.Field[string]{Present: true, Value: "STAND synthetic replacement"}, SerialNumber: domain.Field[string]{Present: true, Value: member.Number + "-pump-replacement"}}}
		}
		return domain.WorkChangeSet{SchemaVersion: domain.WorkSchemaVersion, Rows: []domain.WorkMutation{row}}, nil
	})
	if e != nil {
		return nil, e
	}
	var change domain.WorkChangeSet
	if e = json.Unmarshal(prepared.Request.Body, &change); e != nil {
		return nil, e
	}
	preview, e := c.opts.Works.Prepare(ctx, change)
	if e != nil {
		return nil, e
	}
	receipt, e := c.opts.Works.Commit(ctx, domain.WorkCommitRequest{PreviewID: preview.ID, Digest: preview.Digest, AcknowledgeWarnings: true, IdempotencyKey: op.Request.RequestID})
	return standSeedJSON(receipt, e)
}
func (c *StandSeedDomainAdapter) operating(ctx context.Context, op domain.StandSeedOperation, in service.StandSeedDomainIntent) (json.RawMessage, error) {
	if c.opts.Operating == nil || c.opts.Recipe == nil {
		return nil, fmt.Errorf("operating service/exact recipe export required")
	}
	member := c.p.Members[in.Ordinal]
	id, e := c.owned(ctx, "well", member.Number)
	if e != nil {
		return nil, e
	}
	prepared, e := c.prepared(ctx, op.Key, func() (any, error) {
		rows, e := c.opts.Recipe.Operating(ctx, c.p, member, id)
		if e != nil {
			return nil, e
		}
		if e = validateStandOperating(c.p, rows); e != nil {
			return nil, e
		}
		// Initial timeline revision must be zero. Existing manual timelines are
		// conflict, never silently merged into a new physical seed history.
		view, e := c.opts.Operating.Timeline(ctx, domain.PassportID(id), domain.OperatingTimelineRequest{From: domain.OperatingTime{Time: c.p.Epoch}, To: domain.OperatingTime{Time: c.p.Config.T0}, PageSize: 100})
		if e != nil {
			return nil, e
		}
		if view.TimelineRevision != 0 {
			return nil, fmt.Errorf("owned initial timeline is occupied")
		}
		commands := make([]domain.OperatingCommand, 0, len(rows))
		for i, row := range rows {
			to := domain.Field[domain.OperatingTime]{Present: true, Null: row.To == nil}
			if row.To != nil {
				to.Value = domain.OperatingTime{Time: *row.To}
			}
			commands = append(commands, domain.OperatingCommand{Action: "create", RequestID: service.DevOperationID(domain.DevSeedPlan{Fingerprint: c.p.Fingerprint}, fmt.Sprintf("%s/%d", op.Key, i)), ExpectedTimelineRevision: domain.PassportRevision(i), Reason: "Синтетическая история stand-physical-v1", Data: domain.OperatingCommandData{State: domain.Field[domain.OperatingState]{Present: true, Value: row.State}, EffectiveFrom: domain.Field[domain.OperatingTime]{Present: true, Value: domain.OperatingTime{Time: row.From}}, EffectiveTo: to, ConfirmContinuing: domain.Field[bool]{Present: row.To == nil, Value: row.To == nil}}})
		}
		return commands, nil
	})
	if e != nil {
		return nil, e
	}
	var commands []domain.OperatingCommand
	if e = json.Unmarshal(prepared.Request.Body, &commands); e != nil {
		return nil, e
	}
	receipts := make([]domain.OperatingReceipt, 0, len(commands))
	for _, command := range commands {
		receipt, e := c.opts.Operating.Command(ctx, domain.PassportID(id), command)
		if e != nil {
			return nil, e
		}
		receipts = append(receipts, receipt)
	}
	return json.Marshal(receipts)
}
func validateStandOperating(p domain.StandSeedPlan, rows []StandSeedOperatingInterval) error {
	if len(rows) < 1 || len(rows) > 1000 {
		return fmt.Errorf("bounded nonempty physical operating timeline required")
	}
	cursor := p.Epoch
	for i, row := range rows {
		if !row.From.Equal(cursor) || row.State != "operating" && row.State != "idle" && row.State != "unknown" {
			return fmt.Errorf("invalid physical operating timeline")
		}
		if row.To == nil {
			if i != len(rows)-1 {
				return fmt.Errorf("open nonterminal operating interval")
			}
			return nil
		}
		if !row.To.After(row.From) || row.To.After(p.Config.T0) {
			return fmt.Errorf("invalid physical operating interval")
		}
		cursor = *row.To
	}
	if !cursor.Equal(p.Config.T0) {
		return fmt.Errorf("physical timeline must cover exact90d")
	}
	return nil
}
func (c *StandSeedDomainAdapter) daily(ctx context.Context, op domain.StandSeedOperation, in service.StandSeedDomainIntent) (json.RawMessage, error) {
	if c.opts.Recipe == nil {
		return nil, fmt.Errorf("exact physical daily export required")
	}
	member := c.p.Members[in.Ordinal]
	id, e := c.owned(ctx, "well", member.Number)
	if e != nil {
		return nil, e
	}
	key := "daily-capture/" + member.Number
	// This operation has a full exact source capsule as its immutable request.
	saved, found, e := c.r.ReadStandSeedOperation(ctx, c.target, key)
	if e != nil {
		return nil, e
	}
	if !found {
		capture, e := c.opts.Recipe.Daily(ctx, c.p, member, id)
		if e != nil {
			return nil, e
		}
		if e = service.ValidateStandSeedDailyCapture(c.p, capture); e != nil {
			return nil, e
		}
		if capture.TargetID != c.target || capture.WellID != id || capture.Number != member.Number {
			return nil, fmt.Errorf("daily capture ownership mismatch")
		}
		raw, e := json.Marshal(capture)
		if e != nil {
			return nil, e
		}
		request := domain.StandSeedRequest{RequestID: service.DevOperationID(domain.DevSeedPlan{Fingerprint: c.p.Fingerprint}, key), Body: raw}
		hash, e := domain.StandSeedRequestCommitment(request)
		if e != nil {
			return nil, e
		}
		saved, e = c.r.BeginStandSeedOperation(ctx, c.target, key, request, hash)
		if e != nil {
			return nil, e
		}
	}
	var capture service.StandSeedDailyCapture
	if e = json.Unmarshal(saved.Request.Body, &capture); e != nil {
		return nil, e
	}
	receipt, e := c.r.CaptureStandSeedDailyFlow(ctx, saved, capture)
	return standSeedJSON(receipt, e)
}
func (c *StandSeedDomainAdapter) notice(ctx context.Context, login string) (context.Context, error) {
	ctx, e := c.actor(ctx, login)
	if e != nil {
		return ctx, e
	}
	caps, e := c.opts.UA.Capabilities(ctx)
	if e != nil {
		return ctx, e
	}
	if caps.Notice.Required {
		// The logins are exactly the newly owned81 synthetic accounts. Existing10
		// acknowledgements and existing policy/gate configuration are never changed.
		if _, e = c.owned(ctx, "account", login); e != nil {
			return ctx, e
		}
		request := standSeedUARequestID(c.p, "notice/"+login+"/"+caps.Notice.Version)
		if _, e = c.opts.UA.AcknowledgeNotice(ctx, domain.UANoticeInput{RequestID: request, PolicyVersion: caps.Notice.Version}); e != nil {
			return ctx, e
		}
		caps, e = c.opts.UA.Capabilities(ctx)
		if e != nil {
			return ctx, e
		}
	}
	if !caps.Tasks.Enabled {
		return ctx, fmt.Errorf("current synthetic task capability unavailable")
	}
	return ctx, nil
}

type standSeedTaskCreate struct {
	Input      domain.UATaskCreate
	WellIDs    []int64
	WellsInput bool
}
type standSeedTaskLink struct {
	TaskID           int64
	RequestID        string
	ExpectedRevision int64
	Target           domain.UAOpenTarget
}
type standSeedTaskOutcome struct {
	TaskID   int64                  `json:"task_id"`
	Receipts []domain.UATaskReceipt `json:"receipts"`
}

func (c *StandSeedDomainAdapter) task(ctx context.Context, op domain.StandSeedOperation, in service.StandSeedDomainIntent) (json.RawMessage, error) {
	if c.opts.UA == nil || c.opts.Tasks == nil || c.opts.Results == nil {
		return nil, fmt.Errorf("active UA services required")
	}
	head, e := c.departmentPersona(in.DepartmentKey, "department_head")
	if e != nil {
		return nil, e
	}
	engineer, e := c.departmentPersona(in.DepartmentKey, "equipment_engineer")
	if e != nil {
		return nil, e
	}
	authorCtx, e := c.notice(ctx, head.Login)
	if e != nil {
		return nil, e
	}
	assigneeCtx, e := c.notice(ctx, engineer.Login)
	if e != nil {
		return nil, e
	}
	assignee, e := c.owned(ctx, "account", engineer.Login)
	if e != nil {
		return nil, e
	}
	prepared, e := c.prepared(authorCtx, op.Key+"/create", func() (any, error) {
		ids := []int64{}
		for _, member := range c.p.Members {
			if member.DepartmentKey == in.DepartmentKey {
				id, e := c.owned(authorCtx, "well", member.Number)
				if e != nil {
					return nil, e
				}
				ids = append(ids, id)
			}
		}
		n := in.Ordinal % 10
		if n == 0 {
			ids = ids[:0]
		} else if n == 1 {
			ids = ids[:1]
		}
		// A common department contains fewer than100 wells; never expand its scope
		// merely to populate a larger UI selection.
		if len(ids) > 100 {
			ids = ids[:100]
		}
		request := standSeedUARequestID(c.p, op.Key+"/create")
		day := c.p.Config.T0.In(time.FixedZone("Europe/Moscow", 3*3600)).AddDate(0, 0, n-5).Format(time.DateOnly)
		input := domain.UATaskCreate{RequestID: request, Visibility: "managed", AssigneeID: &assignee, Title: fmt.Sprintf("Синтетическое поручение %s", in.Key), Description: "Демонстрационный стенд; синтетическое поручение", DueDate: day}
		return standSeedTaskCreate{Input: input, WellIDs: ids, WellsInput: true}, nil
	})
	if e != nil {
		return nil, e
	}
	var create standSeedTaskCreate
	if e = json.Unmarshal(prepared.Request.Body, &create); e != nil {
		return nil, e
	}
	if e = standSeedCheckUARequest(c.p, op.Key+"/create", create.Input.RequestID); e != nil {
		return nil, e
	}
	create.Input.WellIDs = create.WellIDs
	create.Input.WellsInput = create.WellsInput
	created, e := c.opts.Tasks.Create(authorCtx, create.Input)
	if e != nil {
		return nil, e
	}
	outcome := standSeedTaskOutcome{TaskID: created.Receipt.TaskID, Receipts: []domain.UATaskReceipt{created.Receipt}}
	revision := created.Receipt.AppliedRevision
	command := func(action string, note *string) (domain.UATaskReceipt, error) {
		saved, e := c.prepared(assigneeCtx, op.Key+"/"+action, func() (any, error) {
			return domain.UATaskCommand{RequestID: standSeedUARequestID(c.p, op.Key+"/"+action), ExpectedRevision: revision, Action: action, CompletionNote: note}, nil
		})
		if e != nil {
			return domain.UATaskReceipt{}, e
		}
		var input domain.UATaskCommand
		if e = json.Unmarshal(saved.Request.Body, &input); e != nil {
			return domain.UATaskReceipt{}, e
		}
		if e = standSeedCheckUARequest(c.p, op.Key+"/"+action, input.RequestID); e != nil {
			return domain.UATaskReceipt{}, e
		}
		result, e := c.opts.Tasks.Command(assigneeCtx, outcome.TaskID, input)
		return result.Receipt, e
	}
	if in.State != "assigned" {
		receipt, e := command("start", nil)
		if e != nil {
			return nil, e
		}
		outcome.Receipts = append(outcome.Receipts, receipt)
		revision = receipt.AppliedRevision
	}
	if in.State == "completed" {
		var note *string
		if in.Ordinal%10 == 6 {
			link, e := c.linkTaskResult(assigneeCtx, op.Key, outcome.TaskID, revision, create.WellIDs)
			if e != nil {
				return nil, e
			}
			outcome.Receipts = append(outcome.Receipts, link)
			revision = link.AppliedRevision
		} else {
			v := "Синтетическое выполнение для демонстрационного стенда; результат не подтверждён доменным фактом."
			note = &v
		}
		receipt, e := command("complete", note)
		if e != nil {
			return nil, e
		}
		outcome.Receipts = append(outcome.Receipts, receipt)
	}
	return json.Marshal(outcome)
}
func (c *StandSeedDomainAdapter) resultToken(ctx context.Context, target *domain.UAOpenTarget, wells []int64) (string, domain.UAOpenTarget, error) {
	cursor := ""
	for page := 0; page < 20; page++ {
		results, e := c.opts.Results.List(ctx, domain.UAResultQuery{View: "self", WindowDays: 90, Limit: 100, Cursor: cursor})
		if e != nil {
			return "", domain.UAOpenTarget{}, e
		}
		for _, result := range results.Items {
			if !result.CanLink || result.Well == nil || !slices.Contains(wells, result.Well.WellID) {
				continue
			}
			open, e := c.opts.Results.Open(ctx, domain.UAOpenInput{OpenToken: result.OpenToken})
			if e != nil {
				return "", domain.UAOpenTarget{}, e
			}
			if open.Kind != "work_event" {
				continue
			}
			owned, e := c.r.StandSeedOwnedObjectByID(ctx, c.target, "work", open.WorkID)
			if e != nil {
				var missing *domain.Error
				if errors.As(e, &missing) && missing.Kind == domain.Missing {
					continue
				}
				return "", domain.UAOpenTarget{}, e
			}
			if owned.OriginalRevision != open.Revision {
				continue
			}
			if target == nil || reflect.DeepEqual(open, *target) {
				return result.ResultToken, open, nil
			}
		}
		if results.NextCursor == nil {
			break
		}
		cursor = *results.NextCursor
	}
	return "", domain.UAOpenTarget{}, fmt.Errorf("owned actual UA result unavailable")
}
func (c *StandSeedDomainAdapter) linkTaskResult(ctx context.Context, key string, task, revision int64, wells []int64) (domain.UATaskReceipt, error) {
	saved, e := c.prepared(ctx, key+"/link", func() (any, error) {
		_, target, e := c.resultToken(ctx, nil, wells)
		if e != nil {
			return nil, e
		}
		return standSeedTaskLink{TaskID: task, RequestID: standSeedUARequestID(c.p, key+"/link"), ExpectedRevision: revision, Target: target}, nil
	})
	if e != nil {
		return domain.UATaskReceipt{}, e
	}
	var intent standSeedTaskLink
	if e = json.Unmarshal(saved.Request.Body, &intent); e != nil {
		return domain.UATaskReceipt{}, e
	}
	if e = standSeedCheckUARequest(c.p, key+"/link", intent.RequestID); e != nil {
		return domain.UATaskReceipt{}, e
	}
	if intent.TaskID != task {
		return domain.UATaskReceipt{}, fmt.Errorf("task link ownership mismatch")
	}
	// An already committed link needs no live/renewed token. Readback still checks
	// current task/source ACL through the ordinary service before returning it.
	if receipt, found, e := c.r.StandSeedUATaskReceipt(ctx, intent.RequestID); e != nil || found {
		if e != nil {
			return receipt, e
		}
		if receipt.TaskID != task || receipt.Action != "link" {
			return receipt, fmt.Errorf("link receipt identity conflict")
		}
		_, e = c.opts.Tasks.Get(ctx, task)
		return receipt, e
	}
	token, _, e := c.resultToken(ctx, &intent.Target, wells)
	if e != nil {
		return domain.UATaskReceipt{}, e
	}
	result, e := c.opts.Tasks.Command(ctx, task, domain.UATaskCommand{RequestID: intent.RequestID, ExpectedRevision: intent.ExpectedRevision, Action: "link", ResultToken: token})
	return result.Receipt, e
}

// Close revokes only sessions created by this adapter. It never changes account
// passwords, grants, existing sessions or acknowledgements.
func (c *StandSeedDomainAdapter) Close(ctx context.Context) error {
	var all []error
	for _, token := range c.tokens {
		if e := c.opts.Access.Logout(ctx, token); e != nil {
			all = append(all, e)
		}
	}
	c.tokens = map[string]string{}
	return errors.Join(all...)
}

func standSeedPassportObjects(key string, receipt domain.PassportReceipt) []domain.StandSeedObject {
	out := []domain.StandSeedObject{}
	for _, row := range receipt.Rows {
		raw, _ := json.Marshal(row)
		sum := sha256.Sum256(raw)
		hash := hex.EncodeToString(sum[:])
		objectKey := key + "/" + row.RowKey
		out = append(out, domain.StandSeedObject{Kind: "component", Key: objectKey, ObjectID: int64(row.ComponentID), OriginalRevision: 1, OriginalSHA256: hash}, domain.StandSeedObject{Kind: "installation", Key: objectKey, ObjectID: int64(row.InstallationID), OriginalRevision: 1, OriginalSHA256: hash})
	}
	return out
}

// These private journal encoders retain the existing HTTP omission/null/value
// representation. domain.Field is an input decoder, not a persistence encoder.
type standSeedJournalField[T any] struct{ field domain.Field[T] }

func (f standSeedJournalField[T]) MarshalJSON() ([]byte, error) {
	if f.field.Null {
		return []byte("null"), nil
	}
	return json.Marshal(f.field.Value)
}
func standSeedStoredField[T any](f domain.Field[T]) *standSeedJournalField[T] {
	if !f.Present {
		return nil
	}
	return &standSeedJournalField[T]{f}
}

type standSeedAccessApply struct{ domain.AccessApply }

func (v standSeedAccessApply) MarshalJSON() ([]byte, error) {
	type user struct {
		Profile       *standSeedJournalField[standSeedJournalProfile]  `json:"profile,omitempty"`
		ID            *int64                                           `json:"id"`
		Login         string                                           `json:"login"`
		Name          string                                           `json:"name"`
		Active        bool                                             `json:"active"`
		Revision      int64                                            `json:"revision"`
		RoleIDs       []int64                                          `json:"role_ids"`
		GroupIDs      []int64                                          `json:"group_ids"`
		Organization  *standSeedJournalField[domain.OrganizationScope] `json:"organization,omitempty"`
		ResetPassword bool                                             `json:"reset_password"`
	}
	type change struct {
		User  *user                     `json:"user"`
		Role  *domain.RoleAccessChange  `json:"role"`
		Group *domain.GroupAccessChange `json:"group"`
	}
	out := struct {
		Change        change `json:"change"`
		GraphRevision int64  `json:"graph_revision"`
		ActorEpoch    int64  `json:"actor_epoch"`
		Fingerprint   string `json:"fingerprint"`
	}{Change: change{Role: v.Change.Role, Group: v.Change.Group}, GraphRevision: v.GraphRevision, ActorEpoch: v.ActorEpoch, Fingerprint: v.Fingerprint}
	if u := v.Change.User; u != nil {
		profile := domain.Field[standSeedJournalProfile]{Present: u.Profile.Present, Null: u.Profile.Null, Value: standSeedJournalProfile{u.Profile.Value}}
		out.Change.User = &user{Profile: standSeedStoredField(profile), ID: u.ID, Login: u.Login, Name: u.Name, Active: u.Active, Revision: u.Revision, RoleIDs: u.RoleIDs, GroupIDs: u.GroupIDs, Organization: standSeedStoredField(u.Organization), ResetPassword: u.ResetPassword}
	}
	return json.Marshal(out)
}

type standSeedJournalProfile struct{ domain.ProfileInput }

func (v standSeedJournalProfile) MarshalJSON() ([]byte, error) {
	p := v.ProfileInput
	workplace := domain.Field[standSeedJournalWorkplace]{Present: p.Workplace.Present, Null: p.Workplace.Null, Value: standSeedJournalWorkplace{p.Workplace.Value}}
	return json.Marshal(struct {
		FirstName  *standSeedJournalField[string]                    `json:"first_name,omitempty"`
		LastName   *standSeedJournalField[string]                    `json:"last_name,omitempty"`
		MiddleName *standSeedJournalField[string]                    `json:"middle_name,omitempty"`
		BirthDate  *standSeedJournalField[string]                    `json:"birth_date,omitempty"`
		Revision   *standSeedJournalField[int64]                     `json:"revision,omitempty"`
		JobTitle   *standSeedJournalField[string]                    `json:"job_title,omitempty"`
		ManagerID  *standSeedJournalField[int64]                     `json:"manager_id,omitempty"`
		Workplace  *standSeedJournalField[standSeedJournalWorkplace] `json:"workplace,omitempty"`
	}{standSeedStoredField(p.FirstName), standSeedStoredField(p.LastName), standSeedStoredField(p.MiddleName), standSeedStoredField(p.BirthDate), standSeedStoredField(p.Revision), standSeedStoredField(p.JobTitle), standSeedStoredField(p.ManagerID), standSeedStoredField(workplace)})
}

type standSeedJournalWorkplace struct{ domain.WorkplaceInput }

func (v standSeedJournalWorkplace) MarshalJSON() ([]byte, error) {
	p := v.WorkplaceInput
	type reference struct {
		NGDUID       *standSeedJournalField[int64] `json:"ngdu_id,omitempty"`
		DepartmentID *standSeedJournalField[int64] `json:"department_id,omitempty"`
	}
	r := domain.Field[reference]{Present: p.Reference.Present, Null: p.Reference.Null, Value: reference{standSeedStoredField(p.Reference.Value.NGDUID), standSeedStoredField(p.Reference.Value.DepartmentID)}}
	return json.Marshal(struct {
		Organization *standSeedJournalField[string]    `json:"organization,omitempty"`
		Division     *standSeedJournalField[string]    `json:"division,omitempty"`
		Department   *standSeedJournalField[string]    `json:"department,omitempty"`
		Reference    *standSeedJournalField[reference] `json:"reference,omitempty"`
	}{standSeedStoredField(p.Organization), standSeedStoredField(p.Division), standSeedStoredField(p.Department), standSeedStoredField(r)})
}

// UA accepts version4-shaped request identifiers only. Keep the immutable
// fingerprint/key entropy and retry identity; this is not a random credential.
// The outer seed journal retains its existing version5 request identifiers.
func standSeedUARequestID(p domain.StandSeedPlan, key string) string {
	id := []byte(service.DevOperationID(domain.DevSeedPlan{Fingerprint: p.Fingerprint}, key))
	id[14] = '4'
	return string(id)
}

func standSeedCheckUARequest(p domain.StandSeedPlan, key, actual string) error {
	if actual != standSeedUARequestID(p, key) {
		return domain.NewError(domain.Duplicate, "saved_ua_request_identity_conflict")
	}
	return nil
}

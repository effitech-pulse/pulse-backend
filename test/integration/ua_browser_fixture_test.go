package integration

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/crypto/bcrypt"

	"github.com/effitech-pulse/pulse-backend/internal/adapter/ualedger"
	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/repository/postgres"
	"github.com/effitech-pulse/pulse-backend/internal/service"
)

type uaBrowserFixtureConfig struct {
	// Nil preserves the original empty-universe contract.
	MaintenanceAccountID *int64
	Prefix               string
	Password             string
	Now                  time.Time
	Policy               domain.UAPolicy
	Options              service.UAOptions
	CohortID             string
	AppScope             string
	CohortVersion        string
}
type uaBrowserRoleIDs struct{ A, B, ManagerTask, ManagerUsage, ProductOnly int64 }
type uaBrowserAccount struct {
	Login     string `json:"login"`
	Password  string `json:"password"`
	AccountID string `json:"account_id"`
}
type uaBrowserAccounts struct {
	A            uaBrowserAccount `json:"A"`
	B            uaBrowserAccount `json:"B"`
	ManagerTask  uaBrowserAccount `json:"managerTask"`
	ManagerUsage uaBrowserAccount `json:"managerUsage"`
	ProductOnly  uaBrowserAccount `json:"productOnly"`
}
type uaBrowserPersonalTask struct {
	TaskID string `json:"task_id"`
	Title  string `json:"title"`
}
type uaBrowserPersonal struct {
	A uaBrowserPersonalTask `json:"A"`
	B uaBrowserPersonalTask `json:"B"`
}
type uaBrowserManaged struct {
	TaskID     string `json:"task_id"`
	EmployeeID string `json:"employee_id"`
}
type uaBrowserExpected struct {
	ManagerTaskUsageDenied int `json:"managerTaskUsageDenied"`
	ProductPersonalDenied  int `json:"productPersonalDenied"`
}
type uaBrowserFeedback struct {
	OffDescription string `json:"offDescription"`
	OnDescription  string `json:"onDescription"`
	ContactText    string `json:"contactText"`
}
type uaBrowserFixture struct {
	Isolated      bool              `json:"isolated"`
	FixturesReady bool              `json:"fixtures_ready"`
	Accounts      uaBrowserAccounts `json:"accounts"`
	Personal      uaBrowserPersonal `json:"personal"`
	Managed       uaBrowserManaged  `json:"managed"`
	Expected      uaBrowserExpected `json:"expected"`
	Feedback      uaBrowserFeedback `json:"feedback"`
	DraftMarker   string            `json:"draftMarker"`
}
type uaBrowserFixtureResult struct {
	Fixture            uaBrowserFixture
	RoleIDs            uaBrowserRoleIDs
	SourceTaskID       int64
	SourceTaskRevision int64
}
type uaBrowserExportReceipt struct {
	Path  string
	Bytes int64
}

// buildUABrowserFixture writes only a caller-owned empty synthetic schema.
// It never creates the pool/schema, activates gates, opens a ledger or exports credentials.
func buildUABrowserFixture(ctx context.Context, pool *pgxpool.Pool, repository *postgres.Repository, cfg uaBrowserFixtureConfig) (uaBrowserFixtureResult, error) {
	fail := func(err error) (uaBrowserFixtureResult, error) {
		return uaBrowserFixtureResult{}, fmt.Errorf("synthetic browser fixture: %w", err)
	}
	if ctx == nil {
		return fail(errors.New("context required"))
	}
	if err := ctx.Err(); err != nil {
		return fail(err)
	}
	if err := uaBrowserValidateConfig(cfg); err != nil {
		return fail(err)
	}
	if pool == nil || repository == nil {
		return fail(errors.New("caller pool and configured repository required"))
	}
	var schema string
	if err := pool.QueryRow(ctx, `SELECT current_schema()`).Scan(&schema); err != nil {
		return fail(err)
	}
	if schema == "" || schema == "public" || strings.HasPrefix(schema, "pg_") {
		return fail(errors.New("private disposable schema required"))
	}
	var ready, empty bool
	if err := uaBrowserMaintenancePreflight(ctx, pool, cfg.MaintenanceAccountID); err != nil {
		return fail(err)
	}
	if err := pool.QueryRow(ctx, `SELECT restore_ready AND policy_approved AND policy_version=$1 AND catalog_version=$2 AND tasks AND collection AND manager_usage AND product AND feedback AND cutoff_at<=$3 FROM ua_activation WHERE id`, cfg.Policy.Version, domain.UACatalogVersion, cfg.Now).Scan(&ready); err != nil {
		return fail(err)
	}
	if !ready {
		return fail(errors.New("caller activation admission is not ready"))
	}
	if err := repository.ValidateUAConfiguration(ctx, cfg.Policy); err != nil {
		return fail(err)
	}
	if err := pool.QueryRow(ctx, `SELECT NOT EXISTS(SELECT 1 FROM ua_enrollment) AND NOT EXISTS(SELECT 1 FROM ua_task) AND NOT EXISTS(SELECT 1 FROM ua_feedback) AND NOT EXISTS(SELECT 1 FROM ua_intent) AND NOT EXISTS(SELECT 1 FROM ua_outcome) AND NOT EXISTS(SELECT 1 FROM ua_subject_erasure) AND NOT EXISTS(SELECT 1 FROM ua_source_fact) AND NOT EXISTS(SELECT 1 FROM auth_role WHERE name=ANY($1::text[]))`, []string{cfg.Prefix + "-a", cfg.Prefix + "-b", cfg.Prefix + "-task-manager", cfg.Prefix + "-usage-manager", cfg.Prefix + "-product"}).Scan(&empty); err != nil {
		return fail(err)
	}
	if !empty {
		return fail(errors.New("browser fixture requires empty synthetic universe"))
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(cfg.Password), 12)
	if err != nil {
		return fail(errors.New("fixture password hashing failed"))
	}
	permissions := [][]domain.Permission{
		{domain.UATasksSelf, domain.UAUsageSelfRead, domain.UAFeedbackSubmit},
		{domain.UATasksSelf, domain.UAUsageSelfRead},
		{domain.UAWorkEmployeeRead, domain.UATasksEmployeeManage, domain.UAUsageEmployeeRead},
		{domain.UAWorkEmployeeRead, domain.UAUsageEmployeeRead},
		{domain.UAProductRead},
	}
	suffixes := []string{"a", "b", "task-manager", "usage-manager", "product"}
	var ids, roles [5]int64
	var accounts [5]uaBrowserAccount
	tx, err := pool.Begin(ctx)
	if err != nil {
		return fail(err)
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, `SET LOCAL statement_timeout='3s';SET LOCAL lock_timeout='1s'`); err != nil {
		return fail(err)
	}
	for i, suffix := range suffixes {
		login := cfg.Prefix + "-" + suffix
		if err := tx.QueryRow(ctx, `INSERT INTO auth_role(name,description) VALUES($1,'Synthetic Task11 browser fixture only') RETURNING id`, login).Scan(&roles[i]); err != nil {
			return fail(err)
		}
		for _, permission := range permissions[i] {
			if _, err := tx.Exec(ctx, `INSERT INTO auth_role_permission(role_id,permission_key)VALUES($1,$2)`, roles[i], string(permission)); err != nil {
				return fail(err)
			}
		}
		if err := tx.QueryRow(ctx, `INSERT INTO auth_user(login,name,password_hash,role,scope,organization_scope,active,authz_epoch) VALUES($1,$2,$3,'viewer','{"funds":["operational"]}','{"kind":"organization","ngdu_id":null,"department_id":null}',true,1) RETURNING id`, login, "Synthetic "+login, string(hash)).Scan(&ids[i]); err != nil {
			return fail(err)
		}
		if _, err := tx.Exec(ctx, `INSERT INTO auth_user_role(user_id,role_id)VALUES($1,$2)`, ids[i], roles[i]); err != nil {
			return fail(err)
		}
		if _, err := tx.Exec(ctx, `INSERT INTO ua_enrollment(subject_id,cohort_id,app_scope,cohort_version,enabled_from)VALUES($1,$2,$3,$4,$5)`, ids[i], cfg.CohortID, cfg.AppScope, cfg.CohortVersion, cfg.Now); err != nil {
			return fail(err)
		}
		if _, err := tx.Exec(ctx, `INSERT INTO ua_policy_notice(subject_id,policy_version,acknowledged_at)VALUES($1,$2,$3)`, ids[i], cfg.Policy.Version, cfg.Now); err != nil {
			return fail(err)
		}
		accounts[i] = uaBrowserAccount{login, cfg.Password, strconv.FormatInt(ids[i], 10)}
	}
	for _, grant := range []struct {
		viewer     int
		permission domain.Permission
	}{{2, domain.UAWorkEmployeeRead}, {2, domain.UATasksEmployeeManage}, {3, domain.UAWorkEmployeeRead}, {3, domain.UAUsageEmployeeRead}} {
		if _, err := tx.Exec(ctx, `INSERT INTO ua_employee_grant(viewer_id,subject_id,permission,app_scope,cohort_version,org_kind)VALUES($1,$2,$3,$4,$5,'organization')`, ids[grant.viewer], ids[0], string(grant.permission), cfg.AppScope, cfg.CohortVersion); err != nil {
			return fail(err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return fail(err)
	}
	tasks, err := service.NewUATasks(repository, cfg.Options)
	if err != nil {
		return fail(err)
	}
	access, err := service.NewAccess(repository, true)
	if err != nil {
		return fail(err)
	}
	access.WithRBACMode(domain.RBACEnforce)
	// Authenticate using existing Access only. Setup sessions stay memory-only and are
	// revoked before success; the browser must perform its own fresh UI login.
	var tokens []string
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		for _, token := range tokens {
			_ = access.Logout(cleanup, token)
		}
	}()
	var contexts [5]context.Context
	for i, account := range accounts {
		user, token, err := access.Login(ctx, account.Login, account.Password, "synthetic-browser-fixture")
		if err != nil {
			return fail(err)
		}
		tokens = append(tokens, token)
		if user.ID != ids[i] {
			return fail(errors.New("fixture login identity mismatch"))
		}
		view, err := access.SessionView(ctx, token)
		if err != nil {
			return fail(err)
		}
		sum := sha256.Sum256([]byte(token))
		contexts[i] = domain.WithUASessionDigest(domain.WithRBACMode(domain.WithPrincipal(ctx, access.ViewPrincipal(view)), domain.RBACEnforce), hex.EncodeToString(sum[:]))
	}
	due := cfg.Now.In(time.FixedZone("fixture-org", 3*60*60)).AddDate(0, 0, 1).Format("2006-01-02")
	titleA, titleB := cfg.Prefix+" synthetic private alpha", cfg.Prefix+" synthetic private beta"
	personalA, err := tasks.Create(contexts[0], domain.UATaskCreate{RequestID: uaBrowserRequest(cfg.Prefix + ":personal-a"), Visibility: "personal", Title: titleA, DueDate: due})
	if err != nil {
		return fail(err)
	}
	personalB, err := tasks.Create(contexts[1], domain.UATaskCreate{RequestID: uaBrowserRequest(cfg.Prefix + ":personal-b"), Visibility: "personal", Title: titleB, DueDate: due})
	if err != nil {
		return fail(err)
	}
	managed, err := tasks.Create(contexts[2], domain.UATaskCreate{RequestID: uaBrowserRequest(cfg.Prefix + ":managed"), Visibility: "managed", AssigneeID: &ids[0], Title: cfg.Prefix + " synthetic managed", DueDate: due})
	if err != nil {
		return fail(err)
	}
	started, err := tasks.Command(contexts[0], personalA.Task.ID, domain.UATaskCommand{RequestID: uaBrowserRequest(cfg.Prefix + ":start"), ExpectedRevision: personalA.Task.Revision, Action: "start"})
	if err != nil {
		return fail(err)
	}
	if started.Task.Status != "in_progress" || started.Task.Revision != 2 {
		return fail(errors.New("task source transition mismatch"))
	}
	var sourceCount int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM ua_task_command c JOIN ua_capture_outbox o ON o.source_actor_id=c.actor_id AND o.action='ua_tasks.start' WHERE c.actor_id=$1 AND c.request_id=$2::uuid AND c.task_id=$3 AND c.action='start' AND c.changed AND c.applied_revision=2 AND o.recorded_at=$4`, ids[0], uaBrowserRequest(cfg.Prefix+":start"), personalA.Task.ID, cfg.Now).Scan(&sourceCount); err != nil {
		return fail(err)
	}
	if sourceCount != 1 {
		return fail(errors.New("caller task source capture unavailable"))
	}
	result := uaBrowserFixtureResult{RoleIDs: uaBrowserRoleIDs{roles[0], roles[1], roles[2], roles[3], roles[4]}, SourceTaskID: started.Task.ID, SourceTaskRevision: started.Task.Revision, Fixture: uaBrowserFixture{Isolated: true, Accounts: uaBrowserAccounts{accounts[0], accounts[1], accounts[2], accounts[3], accounts[4]}, Personal: uaBrowserPersonal{uaBrowserPersonalTask{strconv.FormatInt(personalA.Task.ID, 10), titleA}, uaBrowserPersonalTask{strconv.FormatInt(personalB.Task.ID, 10), titleB}}, Managed: uaBrowserManaged{strconv.FormatInt(managed.Task.ID, 10), accounts[0].AccountID}, Expected: uaBrowserExpected{404, 404}, Feedback: uaBrowserFeedback{cfg.Prefix + " synthetic feedback off", cfg.Prefix + " synthetic feedback on", cfg.Prefix + " synthetic contact"}, DraftMarker: cfg.Prefix + " synthetic unsent draft"}}
	if err := uaBrowserCheckAuthority(ctx, repository, cfg, contexts, tasks, personalA.Task.ID, personalB.Task.ID, managed.Task.ID, ids[0]); err != nil {
		return fail(err)
	}
	for _, token := range tokens {
		if err := access.Logout(ctx, token); err != nil {
			return fail(err)
		}
	}
	tokens = nil
	result.Fixture.FixturesReady = true
	if err := uaBrowserValidateFixture(result.Fixture); err != nil {
		return fail(err)
	}
	return result, nil
}
func uaBrowserRequest(namespace string) string {
	sum := sha256.Sum256([]byte(namespace))
	sum[6] = (sum[6] & 15) | 64
	sum[8] = (sum[8] & 63) | 128
	return fmt.Sprintf("%x-%x-%x-%x-%x", sum[:4], sum[4:6], sum[6:8], sum[8:10], sum[10:16])
}
func uaBrowserErrorKind(err error, want domain.Kind) bool {
	var e *domain.Error
	return errors.As(err, &e) && e.Kind == want
}
func uaBrowserCheckAuthority(ctx context.Context, repository *postgres.Repository, cfg uaBrowserFixtureConfig, contexts [5]context.Context, tasks *service.UATasks, personalA, personalB, managed, employee int64) error {
	mismatch := errors.New("synthetic browser fixture authority mismatch")
	capabilities, err := service.NewUAAccess(repository, cfg.Options)
	if err != nil {
		return err
	}
	usage, err := service.NewUAUsage(repository, cfg.Options)
	if err != nil {
		return err
	}
	for i, c := range contexts {
		caps, err := capabilities.Capabilities(c)
		if err != nil {
			return err
		}
		if caps.Notice.Required {
			return mismatch
		}
		switch i {
		case 0, 1:
			if !caps.Tasks.Enabled || !caps.CanCreatePersonal || i == 0 && !caps.Feedback.Enabled {
				return mismatch
			}
		case 2:
			if !caps.ManagerWork.Enabled || !caps.CanManageTasks || caps.CanReadEmployeeUsage {
				return mismatch
			}
		case 3:
			if !caps.ManagerUsage.Enabled || !caps.CanReadEmployeeUsage {
				return mismatch
			}
		case 4:
			if !caps.Product.Enabled || caps.Tasks.Enabled || caps.SelfHistory.Enabled || caps.SelfUsage.Enabled || caps.ManagerWork.Enabled || caps.ManagerUsage.Enabled || caps.CanCreatePersonal {
				return mismatch
			}
		}
	}
	for _, probe := range []struct {
		actor  int
		task   int64
		denied domain.Kind
	}{{0, personalA, ""}, {1, personalB, ""}, {2, managed, ""}, {0, personalB, domain.Missing}, {1, personalA, domain.Missing}, {2, personalA, domain.Missing}, {4, personalA, domain.Missing}} {
		task, err := tasks.Get(contexts[probe.actor], probe.task)
		if probe.denied != "" {
			if !uaBrowserErrorKind(err, probe.denied) {
				return mismatch
			}
		} else if err != nil || task.ID != probe.task {
			return mismatch
		}
	}
	if _, err := usage.Summary(contexts[2], domain.UAUsageQuery{WindowDays: 28, EmployeeID: &employee}); !uaBrowserErrorKind(err, domain.Missing) {
		return mismatch
	}
	if _, err := usage.Summary(contexts[3], domain.UAUsageQuery{WindowDays: 28, EmployeeID: &employee}); err != nil {
		return err
	}
	directory, err := tasks.Employees(contexts[3], domain.UAEmployeeQuery{Purpose: "usage", Limit: 25})
	if err != nil {
		return err
	}
	if len(directory.Items) != 1 || directory.Items[0].AccountID != employee || !directory.Items[0].Active {
		return mismatch
	}
	if _, err := usage.Product(contexts[4], 28); err != nil {
		return err
	}
	if _, err := usage.Summary(contexts[4], domain.UAUsageQuery{WindowDays: 28}); !uaBrowserErrorKind(err, domain.Forbidden) {
		return mismatch
	}
	return ctx.Err()
}

func writeUABrowserFixture(ctx context.Context, taskRoot, destination string, fixture uaBrowserFixture) (uaBrowserExportReceipt, error) {
	invalid := errors.New("invalid synthetic browser fixture export")
	if ctx == nil {
		return uaBrowserExportReceipt{}, invalid
	}
	if err := ctx.Err(); err != nil {
		return uaBrowserExportReceipt{}, err
	}
	if err := uaBrowserValidateFixture(fixture); err != nil {
		return uaBrowserExportReceipt{}, err
	}
	if !filepath.IsAbs(taskRoot) || !filepath.IsAbs(destination) || filepath.Clean(taskRoot) != taskRoot || filepath.Clean(destination) != destination {
		return uaBrowserExportReceipt{}, invalid
	}
	rel, err := filepath.Rel(taskRoot, destination)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return uaBrowserExportReceipt{}, invalid
	}
	// Resolve no symlink components; the pinned os.Root also confines subsequent operations.
	for current := filepath.Dir(destination); ; current = filepath.Dir(current) {
		info, err := os.Lstat(current)
		if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return uaBrowserExportReceipt{}, invalid
		}
		if current == string(filepath.Separator) {
			break
		}
	}
	root, err := os.OpenRoot(taskRoot)
	if err != nil {
		return uaBrowserExportReceipt{}, errors.New("browser export root unavailable")
	}
	defer root.Close()
	raw, err := json.Marshal(fixture)
	if err != nil || len(raw) > 65536 {
		return uaBrowserExportReceipt{}, invalid
	}
	if err := ctx.Err(); err != nil {
		return uaBrowserExportReceipt{}, err
	}
	file, err := root.OpenFile(rel, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return uaBrowserExportReceipt{}, errors.New("browser export destination unavailable")
	}
	info, err := file.Stat()
	success := false
	defer func() {
		file.Close()
		if !success && info != nil {
			if current, e := root.Lstat(rel); e == nil && os.SameFile(info, current) {
				_ = root.Remove(rel)
			}
		}
	}()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 {
		return uaBrowserExportReceipt{}, invalid
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || int(stat.Uid) != os.Getuid() {
		return uaBrowserExportReceipt{}, invalid
	}
	n, err := file.Write(raw)
	if err != nil || n != len(raw) {
		return uaBrowserExportReceipt{}, errors.New("browser export write failed")
	}
	if err := ctx.Err(); err != nil {
		return uaBrowserExportReceipt{}, err
	}
	if err := file.Sync(); err != nil {
		return uaBrowserExportReceipt{}, errors.New("browser export sync failed")
	}
	if err := file.Close(); err != nil {
		return uaBrowserExportReceipt{}, errors.New("browser export close failed")
	}
	success = true
	return uaBrowserExportReceipt{destination, int64(n)}, nil
}

var uaBrowserPrefix = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{2,39}$`)
var uaBrowserLogin = regexp.MustCompile(`^[a-z0-9][a-z0-9._@-]{2,79}$`)

func uaBrowserValidateConfig(cfg uaBrowserFixtureConfig) error {
	invalid := errors.New("invalid synthetic browser fixture config")
	_, zone := cfg.Now.Zone()
	if cfg.MaintenanceAccountID != nil && *cfg.MaintenanceAccountID <= 0 {
		return invalid
	}
	if !uaBrowserPrefix.MatchString(cfg.Prefix) || !uaBrowserPassword(cfg.Password) || cfg.Now.IsZero() || zone != 0 || cfg.Now.Year() < 2000 || cfg.Now.Year() > 2100 || cfg.Options.Now == nil || !cfg.Options.Now().Equal(cfg.Now) || cfg.Options.AuthMode != "local" || !reflect.DeepEqual(cfg.Options.Policy, cfg.Policy) || !cfg.Policy.Approved || cfg.Policy.Validate() != nil || len(cfg.Options.CursorKey) != 32 || !uaBrowserText(cfg.CohortID, 120) {
		return invalid
	}
	if cfg.AppScope != "research" && cfg.AppScope != "cohort" || cfg.AppScope == "research" && (cfg.CohortVersion != "" || cfg.Options.Scope != nil) || cfg.AppScope == "cohort" && (!uaBrowserText(cfg.CohortVersion, 120) || cfg.Options.Scope == nil) {
		return invalid
	}
	return nil
}
func uaBrowserPassword(s string) bool {
	return utf8.ValidString(s) && utf8.RuneCountInString(s) >= 15 && len(s) <= 72
}
func uaBrowserText(s string, max int) bool {
	return utf8.ValidString(s) && strings.TrimSpace(s) != "" && utf8.RuneCountInString(s) <= max
}
func uaBrowserID(s string) bool {
	n, err := strconv.ParseInt(s, 10, 64)
	return err == nil && n > 0 && strconv.FormatInt(n, 10) == s
}
func uaBrowserAccountList(f uaBrowserFixture) []uaBrowserAccount {
	return []uaBrowserAccount{f.Accounts.A, f.Accounts.B, f.Accounts.ManagerTask, f.Accounts.ManagerUsage, f.Accounts.ProductOnly}
}
func uaBrowserValidateFixture(f uaBrowserFixture) error {
	invalid := errors.New("invalid synthetic browser fixture payload")
	if !f.Isolated || !f.FixturesReady || f.Expected.ManagerTaskUsageDenied != 404 || f.Expected.ProductPersonalDenied != 404 {
		return invalid
	}
	ids, logins := map[string]bool{}, map[string]bool{}
	for _, a := range uaBrowserAccountList(f) {
		if !uaBrowserID(a.AccountID) || !uaBrowserLogin.MatchString(a.Login) || !uaBrowserPassword(a.Password) || ids[a.AccountID] || logins[a.Login] {
			return invalid
		}
		ids[a.AccountID] = true
		logins[a.Login] = true
	}
	if !uaBrowserID(f.Personal.A.TaskID) || !uaBrowserID(f.Personal.B.TaskID) || !uaBrowserID(f.Managed.TaskID) || f.Personal.A.TaskID == f.Personal.B.TaskID || f.Managed.TaskID == f.Personal.A.TaskID || f.Managed.TaskID == f.Personal.B.TaskID || f.Managed.EmployeeID != f.Accounts.A.AccountID {
		return invalid
	}
	markers := []string{f.Personal.A.Title, f.Personal.B.Title, f.DraftMarker, f.Feedback.OffDescription, f.Feedback.OnDescription, f.Feedback.ContactText}
	for i, s := range markers {
		limit := 160
		if i == 3 || i == 4 {
			limit = 500
		}
		if i == 5 {
			limit = 200
		}
		if !uaBrowserText(s, limit) {
			return invalid
		}
		for j := 0; j < i; j++ {
			if strings.Contains(s, markers[j]) || strings.Contains(markers[j], s) {
				return invalid
			}
		}
	}
	return nil
}

func uaBrowserPureConfig() uaBrowserFixtureConfig {
	now := time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)
	policy := domain.UAPolicy{Approved: true, Version: "browser-synthetic-v1", Purpose: "Synthetic browser proof", ContactText: "Synthetic support contact", NoticeText: "Synthetic notice", EmployeeRecipients: []string{"Synthetic manager"}}
	return uaBrowserFixtureConfig{Prefix: "ua-browser", Password: "synthetic-fixture-password", Now: now, Policy: policy, Options: service.UAOptions{AuthMode: "local", Policy: policy, Now: func() time.Time { return now }, CursorKey: []byte(strings.Repeat("k", 32))}, CohortID: "synthetic-browser", AppScope: "research"}
}
func uaBrowserPureFixture() uaBrowserFixture {
	return uaBrowserFixture{Isolated: true, FixturesReady: true, Accounts: uaBrowserAccounts{A: uaBrowserAccount{"synthetic-a", "synthetic-fixture-password", "11"}, B: uaBrowserAccount{"synthetic-b", "synthetic-fixture-password", "12"}, ManagerTask: uaBrowserAccount{"synthetic-task-manager", "synthetic-fixture-password", "13"}, ManagerUsage: uaBrowserAccount{"synthetic-usage-manager", "synthetic-fixture-password", "14"}, ProductOnly: uaBrowserAccount{"synthetic-product", "synthetic-fixture-password", "15"}}, Personal: uaBrowserPersonal{A: uaBrowserPersonalTask{"21", "Synthetic personal alpha"}, B: uaBrowserPersonalTask{"22", "Synthetic personal beta"}}, Managed: uaBrowserManaged{"23", "11"}, Expected: uaBrowserExpected{404, 404}, Feedback: uaBrowserFeedback{"Synthetic feedback off", "Synthetic feedback on", "Synthetic contact"}, DraftMarker: "Synthetic unsent draft"}
}
func uaBrowserTempRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal("temporary root unavailable")
	}
	return root
}

func TestUABrowserFixturePureConfig(t *testing.T) {
	if err := uaBrowserValidateConfig(uaBrowserPureConfig()); err != nil {
		t.Fatal("valid synthetic config rejected")
	}
	cases := map[string]func(*uaBrowserFixtureConfig){"prefix": func(c *uaBrowserFixtureConfig) { c.Prefix = "../outside" }, "password": func(c *uaBrowserFixtureConfig) { c.Password = "short" }, "password_bytes": func(c *uaBrowserFixtureConfig) { c.Password = strings.Repeat("x", 73) }, "clock": func(c *uaBrowserFixtureConfig) { c.Now = time.Time{} }, "clock_mismatch": func(c *uaBrowserFixtureConfig) { c.Now = c.Now.Add(time.Hour) }, "policy": func(c *uaBrowserFixtureConfig) { c.Policy.Approved = false }, "policy_mismatch": func(c *uaBrowserFixtureConfig) { c.Options.Policy.Version = "other" }, "auth": func(c *uaBrowserFixtureConfig) { c.Options.AuthMode = "legacy" }, "cohort": func(c *uaBrowserFixtureConfig) { c.CohortID = "" }, "scope": func(c *uaBrowserFixtureConfig) { c.AppScope = "public" }, "cohort_version": func(c *uaBrowserFixtureConfig) { c.CohortVersion = "unexpected" }, "cursor": func(c *uaBrowserFixtureConfig) { c.Options.CursorKey = []byte("short") }}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			cfg := uaBrowserPureConfig()
			mutate(&cfg)
			if uaBrowserValidateConfig(cfg) == nil {
				t.Fatal("invalid configuration accepted")
			}
		})
	}
}
func TestUABrowserFixturePureExport(t *testing.T) {
	root := uaBrowserTempRoot(t)
	path := filepath.Join(root, "fixture.json")
	receipt, err := writeUABrowserFixture(context.Background(), root, path, uaBrowserPureFixture())
	if err != nil {
		t.Fatal("valid fixture export rejected")
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || receipt.Bytes != info.Size() || receipt.Path != path {
		t.Fatal("invalid export metadata")
	}
	if _, err := writeUABrowserFixture(context.Background(), root, path, uaBrowserPureFixture()); err == nil {
		t.Fatal("existing export overwritten")
	}
}

func TestUABrowserFixturePureExportRejectsUnsafePayload(t *testing.T) {
	cases := map[string]func(*uaBrowserFixture){"not_ready": func(f *uaBrowserFixture) { f.FixturesReady = false }, "not_isolated": func(f *uaBrowserFixture) { f.Isolated = false }, "duplicate_id": func(f *uaBrowserFixture) { f.Accounts.B.AccountID = f.Accounts.A.AccountID }, "duplicate_login": func(f *uaBrowserFixture) { f.Accounts.B.Login = f.Accounts.A.Login }, "wrong_employee": func(f *uaBrowserFixture) { f.Managed.EmployeeID = f.Accounts.B.AccountID }, "zero_id": func(f *uaBrowserFixture) { f.Personal.A.TaskID = "0" }, "duplicate_task": func(f *uaBrowserFixture) { f.Managed.TaskID = f.Personal.A.TaskID }, "denial": func(f *uaBrowserFixture) { f.Expected.ManagerTaskUsageDenied = 200 }, "marker_overlap": func(f *uaBrowserFixture) { f.DraftMarker = f.Personal.A.Title + " suffix" }, "unbounded": func(f *uaBrowserFixture) { f.Feedback.ContactText = strings.Repeat("x", 65537) }}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			root := uaBrowserTempRoot(t)
			target := filepath.Join(root, "fixture.json")
			fixture := uaBrowserPureFixture()
			mutate(&fixture)
			_, err := writeUABrowserFixture(context.Background(), root, target, fixture)
			if err == nil {
				t.Fatal("unsafe payload exported")
			}
			if _, err = os.Lstat(target); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("rejected export left a file")
			}
		})
	}
}
func TestUABrowserFixturePureExportPathsAndCancellation(t *testing.T) {
	root := uaBrowserTempRoot(t)
	other := uaBrowserTempRoot(t)
	if err := os.Symlink(other, filepath.Join(root, "link")); err != nil {
		t.Fatal("cannot prepare synthetic symlink")
	}
	cases := []string{filepath.Join(other, "outside.json"), filepath.Join(root, "link", "escaped.json"), "relative.json", root}
	for _, target := range cases {
		if _, err := writeUABrowserFixture(context.Background(), root, target, uaBrowserPureFixture()); err == nil {
			t.Fatal("unsafe destination accepted")
		}
	}
	if err := os.Symlink(filepath.Join(other, "target.json"), filepath.Join(root, "output.json")); err != nil {
		t.Fatal("cannot prepare synthetic output symlink")
	}
	if _, err := writeUABrowserFixture(context.Background(), root, filepath.Join(root, "output.json"), uaBrowserPureFixture()); err == nil {
		t.Fatal("output symlink accepted")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := writeUABrowserFixture(ctx, root, filepath.Join(root, "cancelled.json"), uaBrowserPureFixture()); !errors.Is(err, context.Canceled) {
		t.Fatal("cancellation not respected")
	}
	if _, err := os.Stat(filepath.Join(root, "cancelled.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("cancelled export exists")
	}
}
func TestUABrowserFixturePureExportJSONAndOwnership(t *testing.T) {
	root := uaBrowserTempRoot(t)
	target := filepath.Join(root, "fixture.json")
	fixture := uaBrowserPureFixture()
	receipt, err := writeUABrowserFixture(context.Background(), root, target, fixture)
	if err != nil {
		t.Fatal("export failed")
	}
	raw, err := os.ReadFile(target)
	if err != nil {
		t.Fatal("export read failed")
	}
	if len(raw) > 65536 || int64(len(raw)) != receipt.Bytes {
		t.Fatal("export bounds")
	}
	var decoded uaBrowserFixture
	if err := json.Unmarshal(raw, &decoded); err != nil || !reflect.DeepEqual(fixture, decoded) {
		t.Fatal("typed JSON round trip failed")
	}
	info, err := os.Stat(target)
	if err != nil {
		t.Fatal("export stat failed")
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || int(stat.Uid) != os.Getuid() {
		t.Fatal("export not owned by current user")
	}
	if _, err := writeUABrowserFixture(context.Background(), root, target, fixture); err == nil {
		t.Fatal("existing output overwritten")
	}
	after, err := os.ReadFile(target)
	if err != nil || string(after) != string(raw) {
		t.Fatal("existing output changed")
	}
}

func TestUABrowserFixturePureBuilderRejectsMissingCaller(t *testing.T) {
	cfg := uaBrowserPureConfig()
	if _, err := buildUABrowserFixture(context.Background(), nil, nil, cfg); err == nil {
		t.Fatal("missing caller dependencies accepted")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := buildUABrowserFixture(ctx, nil, nil, cfg); !errors.Is(err, context.Canceled) {
		t.Fatal("builder ignored cancellation")
	}
	if _, err := buildUABrowserFixture(nil, nil, nil, cfg); err == nil {
		t.Fatal("nil context accepted")
	}
}

// This caller owns disposable testDB cleanup and the real empty independent ledger.
// It is not the persistent browser fixture and proves no operator/production profile.
func TestUABrowserFixturePGSyntheticPersonas(t *testing.T) {
	pool := testDB(t)
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	cfg := uaBrowserPureConfig()
	cfg.Now = time.Now().UTC().Truncate(time.Microsecond)
	cfg.Options.Now = func() time.Time { return cfg.Now }
	ledgerPath := filepath.Join(uaBrowserTempRoot(t), "ledger")
	if _, err := ualedger.Create(ledgerPath); err != nil {
		t.Fatal("independent synthetic ledger creation failed")
	}
	guard, err := ualedger.OpenReadOnly(ledgerPath)
	if err != nil {
		t.Fatal("independent synthetic ledger read failed")
	}
	repository := postgres.New(pool).WithUAClock(cfg.Options.Now).WithUAProducer("research", "", "api").WithUASources(true, domain.UASourceCapabilities{Tasks: true}).WithUALedgerGuard(guard)
	if _, err := buildUABrowserFixture(ctx, pool, repository, cfg); err == nil {
		t.Fatal("builder silently enabled caller gates")
	}
	var count int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM auth_user`).Scan(&count); err != nil || count != 0 {
		t.Fatal("failed preflight changed caller users")
	}
	// Explicit synthetic caller admission; never executed by the builder.
	if _, err := pool.Exec(ctx, `UPDATE ua_activation SET restore_ready=true,policy_approved=true,policy_version=$1,cutoff_at=$2,tasks=true,collection=true,manager_usage=true,product=true,feedback=true`, cfg.Policy.Version, cfg.Now); err != nil {
		t.Fatal("synthetic caller activation failed")
	}
	missingLedger := postgres.New(pool).WithUALedgerGuard(nil)
	if _, err := buildUABrowserFixture(ctx, pool, missingLedger, cfg); err == nil {
		t.Fatal("missing independent ledger accepted")
	}
	result, err := buildUABrowserFixture(ctx, pool, repository, cfg)
	if err != nil {
		t.Fatalf("builder failed: %v", err)
	}
	if err := uaBrowserValidateFixture(result.Fixture); err != nil {
		t.Fatal("builder returned malformed harness input")
	}
	roles := []int64{result.RoleIDs.A, result.RoleIDs.B, result.RoleIDs.ManagerTask, result.RoleIDs.ManagerUsage, result.RoleIDs.ProductOnly}
	seen := map[int64]bool{}
	for _, role := range roles {
		if role <= 0 || seen[role] {
			t.Fatal("role IDs are not distinct native database IDs")
		}
		seen[role] = true
	}
	if result.SourceTaskRevision != 2 || strconv.FormatInt(result.SourceTaskID, 10) != result.Fixture.Personal.A.TaskID {
		t.Fatal("source transition receipt mismatch")
	}
	for _, check := range []struct {
		query string
		want  int
	}{
		{`SELECT count(*) FROM auth_user`, 5},
		{`SELECT count(*) FROM auth_user WHERE role<>'viewer' OR NOT active OR authz_epoch<>1`, 0},
		{`SELECT count(*) FROM auth_session`, 0},
		{`SELECT count(*) FROM ua_enrollment`, 5},
		{`SELECT count(*) FROM ua_policy_notice`, 5},
		{`SELECT count(*) FROM ua_employee_grant`, 4},
		{`SELECT count(*) FROM ua_task`, 3},
		{`SELECT count(*) FROM ua_task WHERE visibility='personal'`, 2},
		{`SELECT count(*) FROM ua_task WHERE visibility='managed'`, 1},
		{`SELECT count(*) FROM ua_task_command`, 4},
		{`SELECT count(*) FROM ua_feedback`, 0},
		{`SELECT count(*) FROM ua_eligibility_day`, 0},
		{`SELECT count(*) FROM ua_coverage_day`, 0},
		{`SELECT count(*) FROM auth_user_role ur JOIN auth_role_permission p ON p.role_id=ur.role_id WHERE p.permission_key IN('access.manage_global','users.create','roles.manage')`, 0},
	} {
		if err := pool.QueryRow(ctx, check.query).Scan(&count); err != nil || count != check.want {
			t.Fatalf("fixture count mismatch want=%d got=%d: %v", check.want, count, err)
		}
	}
	expected := [][]domain.Permission{{domain.UATasksSelf, domain.UAUsageSelfRead, domain.UAFeedbackSubmit}, {domain.UATasksSelf, domain.UAUsageSelfRead}, {domain.UAWorkEmployeeRead, domain.UATasksEmployeeManage, domain.UAUsageEmployeeRead}, {domain.UAWorkEmployeeRead, domain.UAUsageEmployeeRead}, {domain.UAProductRead}}
	for i, account := range uaBrowserAccountList(result.Fixture) {
		id, err := strconv.ParseInt(account.AccountID, 10, 64)
		if err != nil {
			t.Fatal("invalid builder account ID")
		}
		auth, err := repository.Authorization(ctx, id)
		if err != nil {
			t.Fatal("effective fixture authorization unavailable")
		}
		if len(auth.Permissions) != len(expected[i]) {
			t.Fatal("unexpected persona permission count")
		}
		for _, key := range expected[i] {
			if auth.Require(key) != nil {
				t.Fatal("required persona permission absent")
			}
		}
	}
	// A retry is rejected instead of adding another five subjects/tasks.
	if _, err := buildUABrowserFixture(ctx, pool, repository, cfg); err == nil {
		t.Fatal("populated fixture admitted twice")
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM auth_user`).Scan(&count); err != nil || count != 5 {
		t.Fatal("repeat invocation changed universe")
	}
}

var uaBrowserMaintenancePermissions = []string{"users.read", "users.create", "users.update", "users.roles.assign", "users.groups.assign", "users.scope.assign", "roles.read", "roles.manage", "groups.read", "groups.manage", "access.manage_global"}

type uaBrowserQueryRower interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

// Exact retained service account only; no login, group inheritance or UA identity.
func uaBrowserMaintenancePreflight(ctx context.Context, db uaBrowserQueryRower, id *int64) error {
	var valid bool
	if id == nil {
		if err := db.QueryRow(ctx, `SELECT NOT EXISTS(SELECT 1 FROM auth_user)`).Scan(&valid); err != nil {
			return err
		}
	} else {
		if *id <= 0 {
			return errors.New("invalid maintenance identity")
		}
		err := db.QueryRow(ctx, `SELECT
   (SELECT count(*) FROM auth_user)=1 AND
   EXISTS(SELECT 1 FROM auth_user WHERE id=$1 AND active AND authz_epoch>0
     AND password_hash='' AND last_login IS NULL
     AND organization_scope='{"kind":"organization","ngdu_id":null,"department_id":null}'::jsonb)
   AND NOT EXISTS(SELECT 1 FROM auth_session)
   AND NOT EXISTS(SELECT 1 FROM auth_identity)
   AND NOT EXISTS(SELECT 1 FROM auth_group_member)
   AND (SELECT count(*) FROM auth_user_role WHERE user_id=$1)=1
   AND (SELECT count(*) FROM auth_user_role ur JOIN auth_role_permission rp ON rp.role_id=ur.role_id WHERE ur.user_id=$1)=11
   AND NOT EXISTS(SELECT 1 FROM auth_user_role ur JOIN auth_role_permission rp ON rp.role_id=ur.role_id WHERE ur.user_id=$1 AND NOT(rp.permission_key=ANY($2::text[])))
   AND NOT EXISTS(SELECT 1 FROM auth_user_role ur JOIN auth_role r ON r.id=ur.role_id WHERE ur.user_id=$1 AND r.builtin_key IS NOT NULL)
   AND NOT EXISTS(SELECT 1 FROM ua_subject_erasure)
   AND NOT EXISTS(SELECT 1 FROM ua_enrollment)
   AND NOT EXISTS(SELECT 1 FROM ua_policy_notice)
   AND NOT EXISTS(SELECT 1 FROM ua_employee_grant)
   AND NOT EXISTS(SELECT 1 FROM ua_task)
   AND NOT EXISTS(SELECT 1 FROM ua_source_fact)
   AND NOT EXISTS(SELECT 1 FROM ua_intent)
   AND NOT EXISTS(SELECT 1 FROM ua_outcome)
   AND NOT EXISTS(SELECT 1 FROM ua_eligibility_day)
   AND NOT EXISTS(SELECT 1 FROM ua_coverage_day)`, *id, uaBrowserMaintenancePermissions).Scan(&valid)
		if err != nil {
			return err
		}
	}
	if !valid {
		return errors.New("browser fixture requires empty universe or exact service-only maintenance account")
	}
	return nil
}

func uaBrowserMaintenanceManager(ctx context.Context, pool *pgxpool.Pool, login string) (int64, error) {
	tx, e := pool.Begin(ctx)
	if e != nil {
		return 0, e
	}
	defer tx.Rollback(ctx)
	var id, role int64
	if e = tx.QueryRow(ctx, `INSERT INTO auth_role(name,description)VALUES($1,'Synthetic service-only maintenance bootstrap')RETURNING id`, login).Scan(&role); e != nil {
		return 0, e
	}
	for _, p := range uaBrowserMaintenancePermissions {
		if _, e = tx.Exec(ctx, `INSERT INTO auth_role_permission(role_id,permission_key)VALUES($1,$2)`, role, p); e != nil {
			return 0, e
		}
	}
	e = tx.QueryRow(ctx, `INSERT INTO auth_user(login,name,password_hash,role,scope,organization_scope)VALUES($1,'Synthetic service operator','','viewer','{"funds":["operational"]}','{"kind":"organization","ngdu_id":null,"department_id":null}')RETURNING id`, login).Scan(&id)
	if e != nil {
		return 0, e
	}
	if _, e = tx.Exec(ctx, `INSERT INTO auth_user_role(user_id,role_id)VALUES($1,$2)`, id, role); e != nil {
		return 0, e
	}
	return id, tx.Commit(ctx)
}

// Removing the positive-ID check must fail before opening any caller resource.
func TestUABrowserMaintenancePureConfig(t *testing.T) {
	for _, id := range []int64{0, -1} {
		cfg := uaBrowserPureConfig()
		cfg.MaintenanceAccountID = &id
		if uaBrowserValidateConfig(cfg) == nil {
			t.Fatal("invalid maintenance identity accepted")
		}
	}
	cfg := uaBrowserPureConfig()
	id := int64(27)
	cfg.MaintenanceAccountID = &id
	if err := uaBrowserValidateConfig(cfg); err != nil {
		t.Fatal(err)
	}
}

// Widening the sole-user exception, allowing login or inherited authority must
// fail against real SQL before a persona is inserted. These are not CLI proof.
func TestUABrowserMaintenancePGPreflight(t *testing.T) {
	pool := testDB(t)
	ctx := context.Background()
	id, err := uaBrowserMaintenanceManager(ctx, pool, "maintenance-negative")
	if err != nil {
		t.Fatal(err)
	}
	if err = postgres.New(pool).ActivateRBAC(ctx); err != nil {
		t.Fatal(err)
	}
	if err = uaBrowserMaintenancePreflight(ctx, pool, &id); err != nil {
		t.Fatal(err)
	}
	if err = uaBrowserMaintenancePreflight(ctx, pool, nil); err == nil {
		t.Fatal("nil admitted existing account")
	}
	wrong := id + 1
	if err = uaBrowserMaintenancePreflight(ctx, pool, &wrong); err == nil {
		t.Fatal("wrong account admitted")
	}
	cases := []struct{ name, sql string }{
		{"inactive", `UPDATE auth_user SET active=false`},
		{"organization", `UPDATE auth_user SET organization_scope='{"kind":"none","ngdu_id":null,"department_id":null}'`},
		{"group", `WITH g AS (INSERT INTO auth_group(name)VALUES('unexpected')RETURNING id) INSERT INTO auth_group_member(group_id,user_id)SELECT g.id,u.id FROM g,auth_user u`},
		{"password", `UPDATE auth_user SET password_hash='not-a-login-fixture'`},
		{"session", `INSERT INTO auth_session(token_hash,user_id,expires_at,authz_epoch) SELECT 'test',id,now()+interval '1 hour',authz_epoch FROM auth_user`},
		{"identity", `INSERT INTO auth_identity(provider_id,subject,user_id)SELECT 'synthetic','test',id FROM auth_user`},
		{"extra-user", `INSERT INTO auth_user(login,name,password_hash,role,scope)VALUES('extra','Extra','','viewer','{}')`},
		{"widened-role", `INSERT INTO auth_role_permission(role_id,permission_key) SELECT role_id,'wells.read' FROM auth_user_role`},
		{"missing-authority", `DELETE FROM auth_role_permission WHERE permission_key='access.manage_global'`},
		{"enrollment", `INSERT INTO ua_enrollment(subject_id,cohort_id,app_scope,cohort_version,enabled_from) SELECT id,'synthetic','research','',now() FROM auth_user`},
		{"notice", `INSERT INTO ua_policy_notice(subject_id,policy_version)SELECT id,'test' FROM auth_user`},
		{"erasure", `INSERT INTO ua_subject_erasure(subject_id,requested_at,effective_at,applied_watermark) SELECT id,now(),now(),1 FROM auth_user`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			tx, e := pool.Begin(ctx)
			if e != nil {
				t.Fatal(e)
			}
			defer tx.Rollback(ctx)
			// Separate connection is not used: the real preflight accepts pgx's query interface.
			if _, e = tx.Exec(ctx, c.sql); e != nil {
				t.Fatal(e)
			}
			if e = uaBrowserMaintenancePreflight(ctx, tx, &id); e == nil {
				t.Fatal("unsafe maintenance universe admitted")
			}
			var n int
			if e = tx.QueryRow(ctx, `SELECT count(*) FROM auth_user WHERE login LIKE 'ua-browser-%'`).Scan(&n); e != nil || n != 0 {
				t.Fatal("negative inserted browser users")
			}
		})
	}
}

// Real builder/services/SQL with retained service account; this synthetic caller
// admission is deliberately distinct from the opt-in normal CLI prepare phase.
func TestUABrowserMaintenancePGPersonas(t *testing.T) {
	pool := testDB(t)
	ctx := context.Background()
	id, e := uaBrowserMaintenanceManager(ctx, pool, "maintenance-positive")
	if e != nil {
		t.Fatal(e)
	}
	if e = postgres.New(pool).ActivateRBAC(ctx); e != nil {
		t.Fatal(e)
	}
	cfg := uaBrowserPureConfig()
	cfg.MaintenanceAccountID = &id
	cfg.Now = time.Now().UTC().Truncate(time.Microsecond)
	cfg.Options.Now = func() time.Time { return cfg.Now }
	ledgerPath := filepath.Join(uaBrowserTempRoot(t), "independent-ledger")
	if _, e = ualedger.Create(ledgerPath); e != nil {
		t.Fatal(e)
	}
	guard, e := ualedger.OpenReadOnly(ledgerPath)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = pool.Exec(ctx, `UPDATE ua_activation SET restore_ready=true,policy_approved=true,policy_version=$1,cutoff_at=$2,tasks=true,collection=true,manager_usage=true,product=true,feedback=true`, cfg.Policy.Version, cfg.Now); e != nil {
		t.Fatal(e)
	}
	store := postgres.New(pool).WithUAClock(cfg.Options.Now).WithUAProducer("research", "", "api").WithUASources(true, domain.UASourceCapabilities{Tasks: true}).WithUALedgerGuard(guard)
	result, e := buildUABrowserFixture(ctx, pool, store, cfg)
	if e != nil {
		t.Fatal(e)
	}
	for _, a := range uaBrowserAccountList(result.Fixture) {
		if a.AccountID == strconv.FormatInt(id, 10) {
			t.Fatal("operator exported as browser persona")
		}
	}
	var valid bool
	if e = pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM auth_user)=6 AND (SELECT count(*) FROM ua_enrollment)=5 AND (SELECT count(*) FROM ua_policy_notice)=5 AND (SELECT count(*) FROM ua_employee_grant)=4 AND NOT EXISTS(SELECT 1 FROM ua_enrollment WHERE subject_id=$1) AND NOT EXISTS(SELECT 1 FROM auth_session WHERE user_id=$1) AND EXISTS(SELECT 1 FROM auth_user WHERE id=$1 AND password_hash='' AND last_login IS NULL)`, id).Scan(&valid); e != nil || !valid {
		t.Fatal("retained operator/browser universe mismatch")
	}
	if e = store.ValidateRBAC(ctx, domain.RBACEnforce); e != nil {
		t.Fatal(e)
	}
}

package integration

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/crypto/bcrypt"

	"github.com/effitech-pulse/pulse-backend/internal/adapter/spreadsheet"
	"github.com/effitech-pulse/pulse-backend/internal/adapter/ualedger"
	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/repository/postgres"
	"github.com/effitech-pulse/pulse-backend/internal/service"
)

type uaLinuxOperatorProfile struct {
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

// Runs production binaries with the real compiled UID0/profile/ACL predicates.
// It is not the injected trust seam used by ordinary filesystem unit tests.
func TestUALinuxNormalOperatorProfile(t *testing.T) {
	if os.Getenv("PULSE_UA_LINUX_OPERATOR") != "1" {
		t.Skip("explicit owned Linux operator container required")
	}
	if runtime.GOOS != "linux" || os.Getuid() != 0 {
		t.Fatal("normal profile proof requires actual Linux UID0")
	}
	pool := testDB(t)
	ctx := context.Background()
	nonce := fmt.Sprintf("%d", time.Now().UnixNano())
	profileDir := "/etc/pulse-ua-test/" + nonce
	ledgerDir := "/root/ua-operator-private/ledger/" + nonce
	for _, dir := range []string{profileDir, ledgerDir} {
		if e := os.MkdirAll(dir, 0755); e != nil {
			t.Fatal(e)
		}
	}
	t.Cleanup(func() { os.RemoveAll(profileDir); os.RemoveAll(ledgerDir) })
	actor := rbacReadUser(t, pool, "linux-operator-"+nonce, `{"kind":"organization","ngdu_id":null,"department_id":null}`, "users.read", "users.create", "users.update", "users.roles.assign", "users.groups.assign", "users.scope.assign", "roles.read", "roles.manage", "groups.read", "groups.manage", "access.manage_global")
	profile := uaLinuxOperatorProfile{AppRole: "ua_linux_app_" + nonce, AccountID: actor, AppScope: "research", PolicyVersion: "p1", LedgerPath: filepath.Join(ledgerDir, "deletions.jsonl")}
	if e := pool.QueryRow(ctx, `SELECT current_database(),current_schema(),session_user::text`).Scan(&profile.Database, &profile.Schema, &profile.Role); e != nil {
		t.Fatal(e)
	}
	profile.DatabaseURL = pool.Config().ConnConfig.ConnString()
	quoted := pgx.Identifier{profile.AppRole}.Sanitize()
	if _, e := pool.Exec(ctx, `CREATE ROLE `+quoted+` LOGIN PASSWORD 'ua-only-linux-proof'`); e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { pool.Exec(ctx, `DROP OWNED BY `+quoted); pool.Exec(ctx, `DROP ROLE `+quoted) })
	if _, e := pool.Exec(ctx, `UPDATE ua_activation SET policy_approved=true,policy_version='p1'`); e != nil {
		t.Fatal(e)
	}
	raw, e := json.Marshal(profile)
	if e != nil {
		t.Fatal(e)
	}
	profilePath := filepath.Join(profileDir, "operator.json")
	if e = os.WriteFile(profilePath, raw, 0600); e != nil {
		t.Fatal(e)
	}
	call := func(action string, args ...string) []byte {
		t.Helper()
		commandCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		cmd := exec.CommandContext(commandCtx, "/app/ua-admin", append([]string{action}, args...)...)
		cmd.Env = append(os.Environ(), "UA_OPERATOR_PROFILE_PATH="+profilePath)
		result, e := cmd.CombinedOutput()
		if e != nil {
			t.Fatalf("normal CLI %s failed: %v %s", action, e, result)
		}
		t.Logf("normal Linux UID0 CLI action=%s success", action)
		return result
	}
	call("ledger-create")
	raw = call("restore-prepare", "--request-id", uaReq(880001), "--policy", "p1", "--generation", "1")
	var prepared domain.UARestoreReceipt
	if e = json.Unmarshal(raw, &prepared); e != nil {
		t.Fatal(e)
	}
	common := []string{"--restore-id", prepared.RestoreID, "--policy", "p1", "--generation", fmt.Sprint(prepared.Generation), "--ledger-sequence", "0", "--ledger-digest", ""}
	raw = call("restore-reconcile", append([]string{"--request-id", uaReq(880002)}, common...)...)
	var progress domain.UARestoreProgress
	if e = json.Unmarshal(raw, &progress); e != nil || progress.Remaining != 0 {
		t.Fatal("normal reconcile", e, progress.Remaining)
	}
	raw = call("verify", append([]string{"--request-id", uaReq(880003)}, common...)...)
	var proof domain.UARestoreProof
	if e = json.Unmarshal(raw, &proof); e != nil || len(proof.Digest) != 64 {
		t.Fatal("normal proof", e)
	}
	raw = call("restore-open", append(append([]string{"--request-id", uaReq(880004)}, common...), "--verify-digest", proof.Digest)...)
	var opened domain.UARestoreReceipt
	if e = json.Unmarshal(raw, &opened); e != nil || !opened.Ready {
		t.Fatal("normal open", e)
	}
	if os.Getenv("PULSE_UA_READONLY_PROOF") == "1" {
		uaLinuxReadOnlyProcessProof(t, pool, profile, ledgerDir, nonce)
	}
	// A normal command must reject an unsafe profile even with a valid DB account.
	if e = os.Chmod(profilePath, 0644); e != nil {
		t.Fatal(e)
	}
	cmd := exec.CommandContext(ctx, "/app/ua-maintenance", "sweep", "--dry-run")
	cmd.Env = append(os.Environ(), "UA_OPERATOR_PROFILE_PATH="+profilePath)
	if result, e := cmd.CombinedOutput(); e == nil {
		t.Fatalf("normal CLI accepted public profile: %s", result)
	}
	if e = os.Chmod(profilePath, 0600); e != nil {
		t.Fatal(e)
	}
	var gates bool
	if e = pool.QueryRow(ctx, `SELECT tasks OR self_history OR collection OR manager_usage OR product OR feedback FROM ua_activation WHERE id`).Scan(&gates); e != nil || gates {
		t.Fatal("normal open enabled feature gates", e)
	}
	t.Log("normal CLI restore ready=true; all6 gates remain off; unsafe0644 profile refused")
}

// Mixed personas cross the actual HTTP/session/store boundary in one isolated schema.
func TestUAAcceptancePersonasDroppedResponseAndGateIsolation(t *testing.T) {
	pool := testDB(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	cfg := testConfig()
	cfg.AuthMode = "local"
	app := New(cfg, pool, &fakeML{})
	app.store.WithUAClock(func() time.Time { return now })
	ledger, e := ualedger.Create(filepath.Join(t.TempDir(), "independent-ledger"))
	if e != nil {
		t.Fatal(e)
	}
	app.store.WithUALedgerGuard(ledger)
	if _, e = pool.Exec(ctx, `UPDATE ua_activation SET policy_approved=true,policy_version='p1',restore_ready=true,tasks=true,self_history=true,collection=true,manager_usage=true,product=true,feedback=true,cutoff_at=$1`, now.Add(-time.Hour)); e != nil {
		t.Fatal(e)
	}
	opts := uaIngestOptions(&now, domain.UAIngestLimits{})
	fixture, e := buildUABrowserFixture(ctx, pool, app.store, uaBrowserFixtureConfig{Prefix: fmt.Sprintf("uaac%d", time.Now().UnixNano()), Password: "synthetic-browser-password", Now: now, Policy: opts.Policy, Options: opts, CohortID: "acceptance", AppScope: "research"})
	if e != nil {
		t.Fatal(e)
	}
	app.http.Access, e = service.NewAccess(app.store, true)
	if e != nil {
		t.Fatal(e)
	}
	app.http.Access.WithRBACMode(domain.RBACEnforce)
	app.http.UAAccess, e = service.NewUAAccess(app.store, opts)
	if e != nil {
		t.Fatal(e)
	}
	app.http.UATasks, e = service.NewUATasks(app.store, opts)
	if e != nil {
		t.Fatal(e)
	}
	app.http.UAUsage, e = service.NewUAUsage(app.store, opts)
	if e != nil {
		t.Fatal(e)
	}
	app.http.UAResults, e = service.NewUAResults(app.store, opts)
	if e != nil {
		t.Fatal(e)
	}
	server := httptest.NewServer(app.Handler())
	defer server.Close()
	call := func(method, path string, body []byte, cookie *http.Cookie, want int, headers ...map[string]string) []byte {
		t.Helper()
		req, e := http.NewRequestWithContext(ctx, method, server.URL+"/api/v1"+path, bytes.NewReader(body))
		if e != nil {
			t.Fatal(e)
		}
		req.Header.Set("Content-Type", "application/json")
		for _, values := range headers {
			for key, value := range values {
				req.Header.Set(key, value)
			}
		}
		if cookie != nil {
			req.AddCookie(cookie)
		}
		response, e := server.Client().Do(req)
		if e != nil {
			t.Fatal(e)
		}
		defer response.Body.Close()
		raw, e := io.ReadAll(response.Body)
		if e != nil || response.StatusCode != want {
			t.Fatalf("%s %s status%d want%d err%v body%s", method, path, response.StatusCode, want, e, raw)
		}
		return raw
	}
	login := func(account uaBrowserAccount) *http.Cookie {
		t.Helper()
		body, _ := json.Marshal(struct {
			Login    string `json:"login"`
			Password string `json:"password"`
		}{account.Login, account.Password})
		response, e := server.Client().Post(server.URL+"/api/v1/auth/login", "application/json", bytes.NewReader(body))
		if e != nil {
			t.Fatal(e)
		}
		defer response.Body.Close()
		io.Copy(io.Discard, response.Body)
		if response.StatusCode != 200 || len(response.Cookies()) != 1 {
			t.Fatal("real login failed", response.StatusCode)
		}
		return response.Cookies()[0]
	}
	a := login(fixture.Fixture.Accounts.A)
	b := login(fixture.Fixture.Accounts.B)
	taskManager := login(fixture.Fixture.Accounts.ManagerTask)
	usageManager := login(fixture.Fixture.Accounts.ManagerUsage)
	product := login(fixture.Fixture.Accounts.ProductOnly)
	personal := "/ua/tasks/" + fixture.Fixture.Personal.A.TaskID
	call("GET", personal, nil, a, 200)
	call("GET", personal, nil, b, 404)
	call("GET", personal, nil, taskManager, 404)
	call("GET", personal, nil, product, 404)
	call("GET", "/ua/tasks/"+fixture.Fixture.Managed.TaskID, nil, taskManager, 200)
	employee := "/ua/usage/employees/" + fixture.Fixture.Managed.EmployeeID + "?window_days=7"
	call("GET", employee, nil, taskManager, 404)
	call("GET", employee, nil, usageManager, 200)
	call("GET", "/ua/usage/self?window_days=7", nil, product, 403)
	report := call("GET", "/ua/product?window_days=28", nil, product, 200)
	if bytes.Contains(report, []byte("task_id")) || bytes.Contains(report, []byte("account_id")) || bytes.Contains(report, []byte(fixture.Fixture.Personal.A.Title)) {
		t.Fatal("product leaked personal identifiers")
	}
	// Read headers only and drop the connection after the server committed. No receipt body reaches caller.
	command := []byte(fmt.Sprintf(`{"request_id":%q,"expected_revision":%q,"action":"complete","completion_note":"Synthetic completion"}`, uaReq(890001), fmt.Sprint(fixture.SourceTaskRevision)))
	req, e := http.NewRequest("POST", server.URL+personal+"/commands", bytes.NewReader(command))
	if e != nil {
		t.Fatal(e)
	}
	req.URL.Path = "/api/v1" + personal + "/commands"
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(a)
	connection, e := net.DialTimeout("tcp", server.Listener.Addr().String(), time.Second)
	if e != nil {
		t.Fatal(e)
	}
	if e = req.Write(connection); e != nil {
		connection.Close()
		t.Fatal(e)
	}
	response, e := http.ReadResponse(bufio.NewReader(connection), req)
	if e != nil || response.StatusCode != 200 {
		connection.Close()
		t.Fatal("dropped-response mutation", e)
	}
	connection.Close()
	first := call("POST", personal+"/commands", command, a, 200)
	second := call("POST", personal+"/commands", command, a, 200)
	if !bytes.Equal(first, second) {
		t.Fatal("exact retry changed receipt")
	}
	// Foreign current authority is checked before the same UUID can reveal dedup state.
	call("POST", personal+"/commands", command, b, 404)
	var commands int
	if e = pool.QueryRow(ctx, `SELECT count(*)FROM ua_task_command WHERE request_id=$1::uuid`, uaReq(890001)).Scan(&commands); e != nil || commands != 1 {
		t.Fatal("dropped response duplicated command", commands, e)
	}

	// A genuinely admitted start followed by a definitive stale revision is one
	// error on the original use, even with a new command request UUID.
	capRaw := call("GET", "/ua/capabilities", nil, a, 200)
	var captureCaps domain.UACapabilities
	if e = json.Unmarshal(capRaw, &captureCaps); e != nil || captureCaps.Collection.Token == nil {
		t.Fatal("stale command collection token", e)
	}
	admittedEvent := domain.UAIntentEvent{IntentID: uaReq(890005), EventID: uaReq(890006), ActionID: "ua_tasks.start", Stage: domain.UAUse}
	batchRaw, _ := json.Marshal(uaBatch(*captureCaps.Collection.Token, admittedEvent))
	admittedRaw := call("POST", "/ua/intents", batchRaw, a, 200)
	var admission domain.UAIngestResult
	if e = json.Unmarshal(admittedRaw, &admission); e != nil || len(admission.Accepted) != 1 {
		t.Fatal("stale command intent not accepted", string(admittedRaw), e)
	}
	for _, requestID := range []string{uaReq(890007), uaReq(890007), uaReq(890008)} {
		staleBody := []byte(fmt.Sprintf(`{"request_id":%q,"expected_revision":"1","action":"start"}`, requestID))
		call("POST", personal+"/commands", staleBody, a, 409, map[string]string{"X-Pulse-UA-Intent": admittedEvent.IntentID, "X-Pulse-UA-Token": *captureCaps.Collection.Token})
	}
	// Source commits use wall time; let the synthetic collector reach their real next_attempt_at.
	now = time.Now().UTC().Truncate(time.Microsecond)
	if _, e = app.store.ReconcileUASources(ctx, 100); e != nil {
		t.Fatal(e)
	}
	var uses, terminal int
	if e = pool.QueryRow(ctx, `SELECT (SELECT count(*)FROM ua_intent WHERE intent_id=$1::uuid AND stage='use'),(SELECT count(*)FROM ua_outcome WHERE intent_id=$1::uuid AND kind='error'AND code='conflict')`, admittedEvent.IntentID).Scan(&uses, &terminal); e != nil || uses != 1 || terminal != 1 {
		var aliases, outbox, facts int
		_ = pool.QueryRow(ctx, `SELECT (SELECT count(*)FROM ua_intent_delivery WHERE intent_id=$1::uuid),(SELECT count(*)FROM ua_capture_outbox WHERE intent_id=$1::uuid),(SELECT count(*)FROM ua_source_fact WHERE source_kind='terminal_error')`, admittedEvent.IntentID).Scan(&aliases, &outbox, &facts)
		t.Fatal("actual409 must produce exactlyone error/use", uses, terminal, e, "aliases/outbox/facts", aliases, outbox, facts)

	}
	// Generic audit-only readers have no UA employee grant or task permission.
	var privateAudit int
	if e = pool.QueryRow(ctx, `SELECT count(*)FROM action_log WHERE path ~ '(^|/)ua(/|$)'`).Scan(&privateAudit); e != nil || privateAudit != 0 {
		t.Fatal("private UA command reached generic audit", privateAudit, e)
	}
	auditorID := rbacReadUser(t, pool, "ua-audit-only", `{"kind":"organization","ngdu_id":null,"department_id":null}`, "audit.read")
	hash, e := bcrypt.GenerateFromPassword([]byte("synthetic-audit-password"), 12)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = pool.Exec(ctx, `UPDATE auth_user SET password_hash=$1,scope='{"funds":["operational","presentation"]}' WHERE id=$2`, string(hash), auditorID); e != nil {
		t.Fatal(e)
	}
	auditCookie := login(uaBrowserAccount{Login: "ua-audit-only", Password: "synthetic-audit-password"})
	legacyPath := "/api/v1" + personal + "/commands"
	if _, e = pool.Exec(ctx, `INSERT INTO action_log(actor,method,path,status_code)VALUES('user:private-legacy','POST',$1,409),('normal-audit-marker','PATCH','/api/v1/wells/ordinary-audit-marker',200)`, legacyPath); e != nil {
		t.Fatal(e)
	}
	tablePath := "/audit?table_query=" + url.QueryEscape(`{"version":1,"filters":[],"sort":[]}`)
	for _, path := range []string{"/audit", tablePath} {
		audit := call("GET", path, nil, auditCookie, 200)
		if bytes.Contains(audit, []byte(legacyPath)) || bytes.Contains(audit, []byte("user:private-legacy")) || !bytes.Contains(audit, []byte("normal-audit-marker")) {
			t.Fatal("audit-only read leaked UA or hid normal log", path, string(audit))
		}
	}
	app.http.TableExports = service.NewTableExports(service.TableExportDependencies{Catalog: app.http.Catalog, Access: app.http.Access}, spreadsheet.TableExportEncoder{})
	export := call("POST", "/table-exports/audit", []byte(`{"format":"csv","schema_version":1,"view":"default","context":{},"table_query":{"version":1,"filters":[],"sort":[]},"columns":["actor","path","status_code"]}`), auditCookie, 200)
	if bytes.Contains(export, []byte(legacyPath)) || bytes.Contains(export, []byte("user:private-legacy")) || !bytes.Contains(export, []byte("normal-audit-marker")) {
		t.Fatal("audit-only export leaked UA or hid normal log", string(export))
	}
	if _, e = pool.Exec(ctx, `UPDATE ua_activation SET collection=false`); e != nil {
		t.Fatal(e)
	}
	call("GET", personal, nil, a, 200)
	call("GET", "/ua/product?window_days=7", nil, product, 200)
	caps := call("GET", "/ua/capabilities", nil, a, 200)
	var capability domain.UACapabilities
	if e = json.Unmarshal(caps, &capability); e != nil || capability.Collection.Enabled || capability.Collection.Token != nil {
		t.Fatal("collection-off token", e)
	}
	if _, e = pool.Exec(ctx, `UPDATE ua_activation SET tasks=false,self_history=false,manager_usage=false,product=false,feedback=false`); e != nil {
		t.Fatal(e)
	}
	call("GET", personal, nil, a, 403)
	off := call("GET", "/ua/capabilities", nil, a, 200)
	if strings.Contains(string(off), `"token":"`) {
		t.Fatal("full off retained token")
	}
}

func uaLinuxReadOnlyProcessProof(t *testing.T, pool *pgxpool.Pool, profile uaLinuxOperatorProfile, ledgerDir, nonce string) {
	t.Helper()
	ctx := context.Background()
	if e := os.Chmod("/root/ua-operator-private", 0700); e != nil {
		t.Fatal(e)
	}
	if e := os.Chown(profile.LedgerPath, 65532, 65532); e != nil {
		t.Fatal(e)
	}
	schema := pgx.Identifier{profile.Schema}.Sanitize()
	role := pgx.Identifier{profile.AppRole}.Sanitize()
	for _, q := range []string{`GRANT USAGE ON SCHEMA ` + schema + ` TO ` + role, `GRANT SELECT,INSERT,UPDATE,DELETE ON ALL TABLES IN SCHEMA ` + schema + ` TO ` + role, `GRANT USAGE ON ALL SEQUENCES IN SCHEMA ` + schema + ` TO ` + role} {
		if _, e := pool.Exec(ctx, q); e != nil {
			t.Fatal(e)
		}
	}
	appActor := rbacReadUser(t, pool, "linux-app-"+nonce, `{"kind":"organization","ngdu_id":null,"department_id":null}`, "ua.tasks.self", "ua.usage.self.read")
	hash, e := bcrypt.GenerateFromPassword([]byte("long-local-test-password"), 12)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = pool.Exec(ctx, `UPDATE auth_user SET password_hash=$1 WHERE id=$2`, string(hash), appActor); e != nil {
		t.Fatal(e)
	}
	// Normal enforce-mode bootstrap requires the actual maintenance activation receipt.
	if e := postgres.New(pool).WithExecutionProfile("local", "research").ActivateRBAC(ctx); e != nil {
		t.Fatal("synthetic maintenance RBAC activation", e)
	}
	policy := uaIngestOptions(ptr(time.Now().UTC()), domain.UAIngestLimits{}).Policy
	raw, e := json.Marshal(policy)
	if e != nil {
		t.Fatal(e)
	}
	if e = os.WriteFile(filepath.Join(ledgerDir, "policy.json"), raw, 0644); e != nil {
		t.Fatal(e)
	}
	u, e := url.Parse(os.Getenv("TEST_DATABASE_URL"))
	if e != nil {
		t.Fatal(e)
	}
	u.User = url.UserPassword(profile.AppRole, "ua-only-linux-proof")
	query := u.Query()
	query.Set("search_path", profile.Schema)
	u.RawQuery = query.Encode()
	appDSN := u.String()
	readonlyDir := "/var/lib/pulse-ua-readonly/" + nonce
	readonlyLedger := filepath.Join(readonlyDir, "deletions.jsonl")
	env := []string{"PATH=/usr/bin:/bin", "HOME=/tmp", "GOMAXPROCS=4", "GIN_MODE=release", "DATABASE_URL=" + appDSN, "AUTH_MODE=local", "AUTH_COOKIE_SECURE=false", "RBAC_MODE=enforce", "APP_SCOPE=research", "HTTP_ADDR=127.0.0.1:18095", "DB_POOL_SIZE=8", "UA_POLICY_PATH=" + filepath.Join(readonlyDir, "policy.json"), "UA_LEDGER_PATH=" + readonlyLedger}
	command := exec.Command("/proof/api")
	command.Env = env
	command.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: 65532, Gid: 65532}}
	var output uaLinuxProofLog
	command.Stdout = &output
	command.Stderr = &output
	if e = command.Start(); e != nil {
		t.Fatal(e)
	}
	done := make(chan struct{})
	var waitError error
	go func() { waitError = command.Wait(); close(done) }()
	defer func() {
		command.Process.Signal(os.Interrupt)
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			command.Process.Kill()
			<-done
		}
	}()
	client := &http.Client{Timeout: time.Second}
	ready := false
	for i := 0; i < 100; i++ {
		select {
		case <-done:
			t.Fatalf("normal API stopped %v log%s", waitError, output.String())
		default:
		}
		response, e := client.Get("http://127.0.0.1:18095/api/v1/auth/me")
		if e == nil {
			io.Copy(io.Discard, response.Body)
			response.Body.Close()
			if response.StatusCode == 200 {
				ready = true
				break
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !ready {
		t.Fatalf("normal API not ready log%s", output.String())
	}
	processStatus, e := os.ReadFile(fmt.Sprintf("/proc/%d/status", command.Process.Pid))
	if e != nil {
		t.Fatal(e)
	}
	if !bytes.Contains(processStatus, []byte("Uid:\t65532\t65532\t65532\t65532")) {
		t.Fatal("normal API is not actually UID65532")
	}
	loginBody, _ := json.Marshal(struct {
		Login    string `json:"login"`
		Password string `json:"password"`
	}{"linux-app-" + nonce, "long-local-test-password"})
	response, e := client.Post("http://127.0.0.1:18095/api/v1/auth/login", "application/json", bytes.NewReader(loginBody))
	if e != nil {
		t.Fatal(e)
	}
	io.Copy(io.Discard, response.Body)
	response.Body.Close()
	if response.StatusCode != 200 || len(response.Cookies()) == 0 {
		t.Fatal("normal API real login", response.StatusCode)
	}
	cookie := response.Cookies()[0]
	apiCaps := func(want int) {
		t.Helper()
		request, _ := http.NewRequest("GET", "http://127.0.0.1:18095/api/v1/ua/capabilities", nil)
		request.AddCookie(cookie)
		response, e := client.Do(request)
		if e != nil {
			t.Fatal(e)
		}
		defer response.Body.Close()
		io.Copy(io.Discard, response.Body)
		if response.StatusCode != want {
			t.Fatal("normal API ledger guard", response.StatusCode, want)
		}
	}
	apiCaps(200)
	probe := func(mismatch bool) {
		t.Helper()
		binary, e := os.Executable()
		if e != nil {
			t.Fatal(e)
		}
		command := exec.Command(binary, "-test.run=^TestUALinuxReadOnlyProducerProbe$", "-test.v", "-test.timeout=30s")
		command.Env = []string{"PATH=/usr/bin:/bin", "HOME=/tmp", "GOMAXPROCS=4", "PULSE_UA_READ_PROBE=1", "PULSE_UA_PROBE_DSN=" + appDSN, "PULSE_UA_PROBE_RO=" + readonlyLedger, "PULSE_UA_PROBE_RW=" + profile.LedgerPath, "PULSE_UA_PROBE_MISMATCH=" + fmt.Sprint(mismatch)}
		command.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: 65532, Gid: 65532}}
		result, e := command.CombinedOutput()
		if e != nil {
			t.Fatalf("readonly producer probe failed %v %s", e, result)
		}
	}
	probe(false)
	// Negative fixture only: the independently fsynced file is never corrupted.
	if _, e = pool.Exec(ctx, `UPDATE ua_activation SET ledger_watermark=1,ledger_digest=repeat('a',64)`); e != nil {
		t.Fatal(e)
	}
	apiCaps(503)
	request, _ := http.NewRequest("GET", "http://127.0.0.1:18095/api/v1/auth/me", nil)
	request.AddCookie(cookie)
	base, e := client.Do(request)
	if e != nil {
		t.Fatal(e)
	}
	io.Copy(io.Discard, base.Body)
	base.Body.Close()
	if base.StatusCode != 200 {
		t.Fatal("ledger mismatch blocked base auth", base.StatusCode)
	}
	probe(true)
	t.Log("actual UID65532 normal API+producer roles: readonly fsync/exact tip accepted, stale DB tip refused; EROFS viaRO and EACCES via privateRW")
}

func TestUALinuxReadOnlyProducerProbe(t *testing.T) {
	if os.Getenv("PULSE_UA_READ_PROBE") != "1" {
		t.Skip("owned parent runtime probe required")
	}
	if runtime.GOOS != "linux" || os.Getuid() != 65532 {
		t.Fatal("probe requires actual Linux UID65532")
	}
	ro, rw := os.Getenv("PULSE_UA_PROBE_RO"), os.Getenv("PULSE_UA_PROBE_RW")
	if f, e := os.OpenFile(ro, os.O_WRONLY, 0); !errors.Is(e, syscall.EROFS) {
		if f != nil {
			f.Close()
		}
		t.Fatal("readonly mount did not refuse write", e)
	}
	if f, e := os.OpenFile(rw, os.O_WRONLY, 0); !errors.Is(e, syscall.EACCES) {
		if f != nil {
			f.Close()
		}
		t.Fatal("private operator RW path visible", e)
	}
	ledger, e := ualedger.OpenReadOnly(ro)
	if e != nil {
		t.Fatal(e)
	}
	tip, e := ledger.Current(context.Background())
	if e != nil || tip.Sequence != 0 {
		t.Fatal("readonly durable fsync/read", e)
	}
	pool, e := pgxpool.New(context.Background(), os.Getenv("PULSE_UA_PROBE_DSN"))
	if e != nil {
		t.Fatal(e)
	}
	defer pool.Close()
	for _, role := range []string{"api", "file_worker"} {
		store := postgres.New(pool).WithUALedgerGuard(ledger).WithUAProducer("research", "", role)
		e := store.UACaptureHeartbeat(context.Background())
		if mismatch := os.Getenv("PULSE_UA_PROBE_MISMATCH") == "true"; mismatch == (e == nil) {
			t.Fatal("producer role tip guard", role, e)
		}
	}
}

type uaLinuxProofLog struct {
	mu   sync.Mutex
	data bytes.Buffer
}

func (b *uaLinuxProofLog) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.data.Len()+len(p) <= 1<<20 {
		b.data.Write(p)
	}
	return len(p), nil
}
func (b *uaLinuxProofLog) String() string { b.mu.Lock(); defer b.mu.Unlock(); return b.data.String() }

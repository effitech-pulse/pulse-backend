// Explicit synthetic seed for a NEW own jobs DB; never connects to the core stand.
package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/effitech-pulse/pulse-backend/internal/adapter/jobqueue"
	"github.com/effitech-pulse/pulse-backend/internal/adapter/parameterfile"
	"github.com/effitech-pulse/pulse-backend/internal/bootstrap"
	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/migrations"
	"github.com/effitech-pulse/pulse-backend/internal/repository/postgres"
	"github.com/effitech-pulse/pulse-backend/internal/service"
)

type runRecord struct {
	RunID     string `json:"run_id"`
	Profile   string `json:"profile"`
	Schema    string `json:"schema"`
	ExpiresAt int64  `json:"expires_at"`
}

func write(dir, name string, v any) ([]byte, error) {
	var raw []byte
	var err error
	if text, ok := v.(string); ok {
		raw = []byte(text)
	} else {
		raw, err = json.Marshal(v)
	}
	if err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(dir, name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	_, err = f.Write(raw)
	return raw, err
}
func read(dir, name string, v any) error {
	raw, e := os.ReadFile(filepath.Join(dir, name))
	if e != nil {
		return e
	}
	return json.Unmarshal(raw, v)
}
func syntheticCSV(start time.Time, schema *domain.TelemetrySchemaSnapshot) (string, error) {
	names := []string{"F_out", "Ia", "Ib", "Ic", "Ped_load", "CosF"}
	values := map[string]float64{"F_out": 50, "Ia": 20, "Ib": 20, "Ic": 20, "Ped_load": 65, "CosF": 0.85}
	var output strings.Builder
	output.WriteString("timestamp," + strings.Join(names, ",") + "\n")
	for hour := 0; hour <= 31*24; hour++ {
		output.WriteString(start.Add(time.Duration(hour) * time.Hour).Format(time.RFC3339))
		for _, name := range names {
			value := values[name]
			if schema != nil {
				found := false
				for _, channel := range schema.Channels {
					if channel.Canonical == name {
						if channel.Scale == 0 {
							return "", fmt.Errorf("invalid synthetic scale")
						}
						value = (value - channel.Offset) / channel.Scale
						found = true
						break
					}
				}
				if !found {
					return "", fmt.Errorf("synthetic channel missing")
				}
			}
			output.WriteString("," + strconv.FormatFloat(value, 'g', -1, 64))
		}
		output.WriteString("\n")
	}
	return output.String(), nil
}

func cohortCSV(start time.Time) string {
	var output strings.Builder
	output.WriteString("timestamp,CosF,F_out,Ia,Motor_winding_temperature,Ped_load,Pump_intake_pressure_kgs,qg\n")
	for hour := 0; hour <= 31*24; hour++ {
		fmt.Fprintf(&output, "%s,0.85,50,20,90,65,80,100\n", start.Add(time.Duration(hour)*time.Hour).Format(time.RFC3339))
	}
	return output.String()
}
func validateCohortFixture(f domain.CohortFixtureManifest, canonical string, start time.Time) error {
	raw, e := domain.CanonicalCohortFixture(f)
	if e != nil {
		return e
	}
	sha := domain.FileSHA256(raw)
	commit, e := domain.CohortRequestCommitment(1, f.FixtureID, sha)
	if e != nil {
		return e
	}
	prepared := domain.PreparedCohortJob{ActorAccountID: 1, RequestKey: "jobs-seed-validation", RequestCommitmentSHA256: commit, Fixture: f, FixtureJSON: raw, FixtureSHA256: sha}
	last := start.Add(31 * 24 * time.Hour)
	end := last.Add(time.Nanosecond)
	for id := int64(1); id <= 100; id++ {
		input := domain.CohortFrozenInput{Identity: domain.PinnedInputIdentity{SourceKind: "cohort_snapshot", CanonicalSHA256: domain.FileSHA256([]byte(canonical)), CanonicalBytes: int64(len(canonical))}, Canonical: []byte(canonical), Bounds: domain.TelemetryBounds{Start: &start, End: &end}, Watermark: &last, Resolution: "supplied_canonical", Rows: 745, Columns: 7}
		prepared.Members = append(prepared.Members, domain.CohortFrozenMember{Ordinal: int(id), Well: domain.Well{ID: id, Active: true}, Input: &input})
	}
	return domain.ValidatePreparedCohortJob(prepared)
}

func run(dir string) error {
	var record runRecord
	if e := read(dir, "run.json", &record); e != nil {
		return e
	}
	if time.Now().Unix() >= record.ExpiresAt {
		return fmt.Errorf("expired")
	}
	if record.Schema != "jobs_"+record.RunID && record.Schema != "q2c2_"+record.RunID {
		return fmt.Errorf("identity mismatch")
	}
	cfg, e := pgxpool.ParseConfig(os.Getenv("DATABASE_URL"))
	if e != nil {
		return e
	}
	if cfg.ConnConfig.Host != "postgres" || cfg.ConnConfig.Database != "jobs" || cfg.ConnConfig.User != "jobs" || cfg.ConnConfig.RuntimeParams["search_path"] != record.Schema {
		return fmt.Errorf("own jobs DB required")
	}
	cfg.MaxConns = 3
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	adminCfg := cfg.Copy()
	adminCfg.ConnConfig.RuntimeParams["search_path"] = "public"
	admin, e := pgxpool.NewWithConfig(ctx, adminCfg)
	if e != nil {
		return e
	}
	defer admin.Close()
	if _, e = admin.Exec(ctx, "CREATE SCHEMA "+pgx.Identifier{record.Schema}.Sanitize()); e != nil {
		return e
	}
	pool, e := pgxpool.NewWithConfig(ctx, cfg)
	if e != nil {
		return e
	}
	defer pool.Close()
	if e = migrations.Apply(ctx, pool); e != nil {
		return e
	}
	tx, e := pool.Begin(ctx)
	if e != nil {
		return e
	}
	defer tx.Rollback(ctx)
	if _, e = tx.Exec(ctx, `INSERT INTO department(id,name) OVERRIDING SYSTEM VALUE VALUES(-900,'Synthetic jobs')`); e != nil {
		return e
	}
	for id := 1; id <= 2; id++ {
		if _, e = tx.Exec(ctx, `INSERT INTO auth_user(id,login,name,password_hash,role,scope,organization_scope) OVERRIDING SYSTEM VALUE VALUES($1,$2,'Synthetic jobs','unused','admin','{"funds":["operational","presentation"],"ngdus":null,"departments":null}','{"kind":"organization","ngdu_id":null,"department_id":null}')`, id, fmt.Sprintf("jobs-%d", id)); e != nil {
			return e
		}
	}
	if _, e = tx.Exec(ctx, `INSERT INTO auth_user_role(user_id,role_id) SELECT u.id,r.id FROM auth_user u CROSS JOIN auth_role r WHERE u.id IN (1,2) AND r.builtin_key='admin'`); e != nil {
		return e
	}
	for id := 1; id <= 100; id++ {
		if _, e = tx.Exec(ctx, `INSERT INTO well(id,unitek_id,ngdu,department,active,fund_type) OVERRIDING SYSTEM VALUE VALUES($1,$2,-900,-900,true,'presentation')`, id, -900000-(id-1)); e != nil {
			return e
		}
	}
	if e = tx.Commit(ctx); e != nil {
		return e
	}
	cohort, e := postgres.New(pool).CaptureCohort(ctx, "jobs-synthetic-v1")
	if e != nil {
		return e
	}
	if e = postgres.New(pool).ActivateRBAC(ctx); e != nil {
		return e
	}
	tokenBytes := make([]byte, 32)
	if _, e = rand.Read(tokenBytes); e != nil {
		return e
	}
	token := hex.EncodeToString(tokenBytes)
	h := sha256.Sum256([]byte(token))
	if _, e = pool.Exec(ctx, `INSERT INTO auth_session(token_hash,user_id,expires_at,authz_epoch) SELECT $1,id,to_timestamp($2),authz_epoch FROM auth_user WHERE id=1`, hex.EncodeToString(h[:]), record.ExpiresAt); e != nil {
		return e
	}
	_, e = write(dir, "session-token", token)
	if e != nil {
		return e
	}
	_, e = write(dir, "parameters.json", map[string][]string{"F_out": {"F_out"}, "Ia": {"Ia"}, "Ib": {"Ib"}, "Ic": {"Ic"}, "Ped_load": {"Ped_load"}, "CosF": {"CosF"}})
	if e != nil {
		return e
	}
	var manifest any
	if record.Profile == "q2-collection" {
		var policy domain.CollectionPolicy
		if e = read(dir, "collection-policy.json", &policy); e != nil {
			return e
		}
		if policy.RunID != record.RunID || policy.TestSchema != record.Schema {
			return fmt.Errorf("collection identity")
		}
		raw, e := write(dir, "manifest.json", policy)
		if e != nil {
			return e
		}
		sum := sha256.Sum256(raw)
		if _, e = pool.Exec(ctx, `INSERT INTO collection_job_guard(id,run_id,manifest_sha256,test_schema,fixture_origin,synthetic_only,accepting,expires_at) VALUES(true,$1,$2,$3,$4,true,true,to_timestamp($5))`, record.RunID, hex.EncodeToString(sum[:]), record.Schema, policy.FixtureOrigin, record.ExpiresAt); e != nil {
			return e
		}
		for _, binding := range policy.Bindings {
			source := domain.TelemetrySource{ID: binding.SourceID, Name: "Synthetic jobs", Kind: "json_pull", Status: "running", IntervalSeconds: 86400, Endpoint: policy.FixtureOrigin + "/v1/collection-capture", WellIdentity: "unitek", WellField: "well_id", TimeField: "timestamp", ProfileVersion: 1, Mappings: policy.Fixtures[0].Mappings}
			raw, _ := json.Marshal(source)
			if _, e = pool.Exec(ctx, `INSERT INTO telemetry_source(id,config,next_poll) VALUES($1,$2::jsonb,to_timestamp($3))`, source.ID, raw, record.ExpiresAt+86400); e != nil {
				return e
			}
			if _, e = pool.Exec(ctx, `INSERT INTO telemetry_source_profile(source_id,version,config) VALUES($1,1,$2::jsonb)`, source.ID, raw); e != nil {
				return e
			}
		}
		return nil
	}
	var pin domain.ExecutionPin
	if e = read(dir, "pin.json", &pin); e != nil {
		return e
	}
	channels := []string{"F_out", "Ia", "Ib", "Ic", "Ped_load", "CosF"}
	start := time.Date(2026, 9, 19, 0, 0, 0, 0, time.UTC)
	canonical, e := syntheticCSV(start, nil)
	if e != nil {
		return e
	}
	if record.Profile == "q1" {
		schema, e := (parameterfile.TelemetrySchemaReader{Path: filepath.Join(dir, "schema.json")}).Load(ctx)
		if e != nil {
			return e
		}
		rawInput, err := syntheticCSV(start, &schema)
		if err != nil {
			return err
		}
		if _, e = write(dir, "input.csv", rawInput); e != nil {
			return e
		}
		spec := domain.FileParseSpec{Version: "file_input_v1", Format: "csv", Delimiter: ",", HeaderRow: 1, TimeColumn: "timestamp", TimestampLayout: "rfc3339", Timezone: "UTC", Mappings: []domain.Mapping{}}
		for _, name := range channels {
			for _, c := range schema.Channels {
				if c.Canonical == name {
					spec.Mappings = append(spec.Mappings, domain.Mapping{Field: name, Parameter: name, Unit: c.Unit, Scale: c.Scale, Offset: c.Offset})
				}
			}
		}
		specRaw, e := service.FileJobClientSpecJSON(spec)
		if e != nil {
			return e
		}
		if _, e = write(dir, "parse-spec.json", string(specRaw)); e != nil {
			return e
		}
		policy := domain.DefaultFileJobPolicy()
		policy.RunID = record.RunID
		policy.CohortVersion = cohort.Version
		policy.CohortManifestSHA256 = cohort.ManifestSHA256
		policy.AllowedInputs = []domain.FileJobAllowedInput{{WellID: 1, RawSHA256: domain.FileSHA256([]byte(rawInput)), Format: "csv", ClientSpecJSON: specRaw, ClientSpecSHA256: domain.FileSHA256(specRaw), ExecutionPin: pin}}
		manifest = bootstrap.SyntheticFileManifest{RunID: record.RunID, TestSchema: record.Schema, AccountIDs: []int64{1, 2}, SchemaPath: "/jobs/schema.json", SchemaSHA256: schema.SHA256, Policy: policy}
	} else if record.Profile == "q2-cohort" {
		canonical = cohortCSV(start)
		if _, e = write(dir, "input.csv", canonical); e != nil {
			return e
		}
		var images struct {
			APISHA string `json:"api_sha256"`
		}
		if e = read(dir, "images.json", &images); e != nil {
			return e
		}
		fixture := domain.CohortFixtureManifest{Version: "cohort_fixture_v1", FixtureID: "jobs-real-model", CohortVersion: cohort.Version, CohortManifestSHA256: cohort.ManifestSHA256, AsOf: start.Add(31 * 24 * time.Hour), ExecutionPin: pin, CaptureRecipe: domain.CohortCaptureRecipe{Version: "cohort_fixture_capture_v1", Normalization: "none_supplied_canonical", BackendBuildSHA256: images.APISHA}}
		inputs := []bootstrap.SyntheticCohortInput{}
		for id := int64(1); id <= 100; id++ {
			fixture.Members = append(fixture.Members, domain.CohortFixtureMember{WellID: id, CanonicalSHA256: domain.FileSHA256([]byte(canonical)), CanonicalBytes: int64(len(canonical))})
			inputs = append(inputs, bootstrap.SyntheticCohortInput{WellID: id, Path: "input.csv"})
		}
		if e = validateCohortFixture(fixture, canonical, start); e != nil {
			return e
		}
		manifest = bootstrap.SyntheticCohortManifest{RunID: record.RunID, TestSchema: record.Schema, AllowedAccountIDs: []int64{1, 2}, CohortVersion: cohort.Version, CohortManifestSHA256: cohort.ManifestSHA256, Fixtures: []bootstrap.SyntheticCohortFixture{{Manifest: fixture, Inputs: inputs}}}
	} else {
		return fmt.Errorf("unsupported profile")
	}
	raw, e := write(dir, "manifest.json", manifest)
	if e != nil {
		return e
	}
	table := "file_job_pilot_guard"
	if record.Profile == "q2-cohort" {
		table = "cohort_job_guard"
	}
	_, e = pool.Exec(ctx, "INSERT INTO "+table+"(id,run_id,manifest_sha256,synthetic_only) VALUES(true,$1,$2,true)", record.RunID, domain.FileSHA256(raw))
	return e
}

// duplicate republishes the same opaque persisted outbox event via the accepted adapter.
func duplicate(dir, job string) error {
	var record runRecord
	if e := read(dir, "run.json", &record); e != nil {
		return e
	}
	if time.Now().Unix() >= record.ExpiresAt {
		return fmt.Errorf("expired")
	}
	cfg, e := pgxpool.ParseConfig(os.Getenv("DATABASE_URL"))
	if e != nil {
		return e
	}
	if cfg.ConnConfig.Host != "postgres" || cfg.ConnConfig.Database != "jobs" || cfg.ConnConfig.RuntimeParams["search_path"] != record.Schema {
		return fmt.Errorf("own jobs DB required")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	pool, e := pgxpool.NewWithConfig(ctx, cfg)
	if e != nil {
		return e
	}
	defer pool.Close()
	table := "file_job_outbox"
	if record.Profile == "q2-cohort" {
		table = "cohort_job_outbox"
	}
	if record.Profile == "q2-collection" {
		table = "collection_job_outbox"
	}
	var event string
	var generation int
	if e = pool.QueryRow(ctx, "SELECT event_id,generation FROM "+table+" WHERE job_id=$1 ORDER BY generation DESC LIMIT 1", job).Scan(&event, &generation); e != nil {
		return e
	}
	var outcome string
	switch record.Profile {
	case "q1":
		publisher := jobqueue.NewPublisher(os.Getenv("FILE_JOB_PRODUCER_AMQP_URL"))
		defer publisher.Close()
		result, err := publisher.Publish(ctx, domain.FileJobMessage{Version: 1, EventID: event, JobID: job, Generation: generation})
		outcome = string(result)
		e = err
	case "q2-cohort":
		publisher := jobqueue.NewCohortPublisher(os.Getenv("COHORT_JOB_PRODUCER_AMQP_URL"))
		defer publisher.Close()
		result, err := publisher.Publish(ctx, domain.CohortJobMessage{Version: 1, Kind: "cohort.ready.v1", EventID: event, JobID: job, Generation: generation})
		outcome = string(result)
		e = err
	case "q2-collection":
		publisher := jobqueue.NewCollectionPublisher(os.Getenv("COLLECTION_JOB_PRODUCER_AMQP_URL"))
		defer publisher.Close()
		result, err := publisher.Publish(ctx, domain.CollectionMessage{Version: 1, Kind: "collection.ready.v1", EventID: event, JobID: job, Generation: generation})
		outcome = string(result)
		e = err
	default:
		return fmt.Errorf("profile invalid")
	}
	if e != nil || outcome != "confirmed" {
		return fmt.Errorf("duplicate wake unconfirmed")
	}
	fmt.Println("same opaque wakeup confirmed")
	return nil
}

func main() {
	directory := flag.String("directory", "", "own run directory")
	job := flag.String("duplicate-job", "", "republish persisted event for own job")
	counters := flag.Bool("fixture-counters", false, "read fixed own collection fixture counters")
	flag.Parse()
	if *directory == "" {
		os.Exit(2)
	}
	if *counters {
		client := http.Client{Timeout: 3 * time.Second}
		response, err := client.Get("http://fixture:8080/counters")
		if err != nil || response.StatusCode != 200 {
			os.Exit(1)
		}
		defer response.Body.Close()
		raw, err := io.ReadAll(io.LimitReader(response.Body, 65537))
		if err != nil || len(raw) > 65536 {
			os.Exit(1)
		}
		var values map[string]json.RawMessage
		if json.Unmarshal(raw, &values) != nil {
			os.Exit(1)
		}
		fmt.Println(string(raw))
		return
	}
	var e error
	if *job != "" {
		e = duplicate(*directory, *job)
	} else {
		e = run(*directory)
	}
	if e != nil {
		_, _ = write(*directory, "seed-error-"+fmt.Sprint(time.Now().UnixNano())+".private", e.Error())
		fmt.Fprintln(os.Stderr, "isolated jobs seed failed; private error receipt saved")
		os.Exit(1)
	}
}

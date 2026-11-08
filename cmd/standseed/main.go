// Command standseed планирует изолированный фонд; writes требуют явного --apply.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/bootstrap"
	appconfig "github.com/effitech-pulse/pulse-backend/internal/config"
	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/service"
)

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "standseed:", err)
		os.Exit(1)
	}
}
func decodeFile(path string, dst any) error {
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("cannot open operator config")
	}
	defer f.Close()
	d := json.NewDecoder(io.LimitReader(f, 4<<20))
	d.DisallowUnknownFields()
	if err = d.Decode(dst); err != nil {
		return fmt.Errorf("invalid operator JSON")
	}
	var extra any
	if d.Decode(&extra) != io.EOF {
		return fmt.Errorf("trailing operator JSON")
	}
	return nil
}

// validateCredentialsPath не создаёт файл. Private81 публикуются только после write admission.
func validateCredentialsPath(path string) error {
	if !filepath.IsAbs(path) {
		return fmt.Errorf("absolute credentials-out required")
	}
	parent := filepath.Dir(path)
	for current := parent; ; current = filepath.Dir(current) {
		st, err := os.Lstat(current)
		if err != nil || !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("unsafe credential directory")
		}
		if current == parent && st.Mode().Perm() != 0700 {
			return fmt.Errorf("credential directory must be private0700")
		}
		if filepath.Dir(current) == current {
			break
		}
	}
	st, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil || !st.Mode().IsRegular() || st.Mode().Perm() != 0600 {
		return fmt.Errorf("credentials must be regular0600 without symlinks")
	}
	return nil
}

type standOperator interface {
	service.StandSeedRuntimePort
	service.StandSeedPhasePort
	Close()
}
type standOperatorFactory func(context.Context, domain.StandSeedPlan, bootstrap.StandSeedOperatorOptions) (standOperator, error)

func run(args []string, w io.Writer) error {
	return runWithOperator(args, w, func(ctx context.Context, p domain.StandSeedPlan, o bootstrap.StandSeedOperatorOptions) (standOperator, error) {
		return bootstrap.OpenStandSeedOperator(ctx, p, o)
	})
}
func runWithOperator(args []string, w io.Writer, open standOperatorFactory) error {
	if len(args) == 0 {
		return fmt.Errorf("command required: plan, preflight, apply, resume, verify, collect, model, retention")
	}
	mode := args[0]
	switch mode {
	case "plan", "preflight", "apply", "resume", "verify", "collect", "model", "retention":
	default:
		return fmt.Errorf("invalid standseed command")
	}
	flags := flag.NewFlagSet("standseed", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	config := flags.String("config", "configs/stand-seed-v1.json", "public recipe")
	lockPath := flags.String("lock", "", "approved lock JSON")
	stateDir := flags.String("state-dir", "", "private operator state directory")
	phase := flags.String("phase", "", "catalog, people, upstream, domain, tasks, model")
	ownerProfile := flags.String("owner-profile", "", "protected owner provision profile; never used by observe")
	upstreamDirectory := flags.String("upstream-directory", "", "existing private0700 upstream handoff directory")
	dataEndpoint := flags.String("data-endpoint", "", "credential-free PostgreSQL endpoint for private Data DSNs")
	upstreamRecipe := flags.String("upstream-recipe-sha256", "", "exact authoritative Data recipe SHA256")
	retentionStage := flags.String("retention-stage", "", "explicit handoff, approve or prune")
	retentionBatch := flags.Int("retention-batch", 1000, "bounded retention keys,1..1000")
	apply := flags.Bool("apply", false, "explicitly authorize writes")
	credentialsOut := flags.String("credentials-out", "", "private credential path reused for newly owned81")
	cycles := flags.Int("max-cycles", 0, "bounded collection cycles")
	observe := flags.Bool("observe", false, "read fresh external evidence and actual DB identity without writes")
	targetID := flags.String("target-id", "", "canonical isolated target UUID for observation")
	runtimeEvidence := flags.String("runtime-evidence", "", "independent fresh private0600 evidence JSON")
	operatorCredentials := flags.String("operator-credentials", "", "existing actual operator private0600 credentials")
	recipeDirectory := flags.String("recipe-directory", "", "immutable Data domain export directory")
	recipeManifestSHA := flags.String("recipe-manifest-sha256", "", "exact manifest.json SHA256")
	uaOperatorProfile := flags.String("ua-operator-profile", "", "protected existing UA maintenance profile")
	uaPolicy := flags.String("ua-policy", os.Getenv("UA_POLICY_PATH"), "existing approved UA policy JSON")
	uaLedger := flags.String("ua-ledger", os.Getenv("UA_LEDGER_PATH"), "existing UA ledger path; no implicit activation")
	modelStage := flags.String("model-stage", "", "capture, batch or publish; no training")
	batchSize := flags.Int("batch-size", 25, "sequential model members,1..25")
	executionPin := flags.String("execution-pin", "", "private actual ExecutionPin JSON")
	executionPinSHA := flags.String("execution-pin-sha256", "", "exact immutable pin bytes SHA256")
	preparationPython := flags.String("preparation-python", "", "absolute Python with official Data package installed")
	preparationSources := flags.String("preparation-sources", "", "private exact five-file Data source SHA map")
	installCaptureGuard := flags.Bool("install-capture-guard", false, "explicit Task6 durable capture guard installation")
	deadline := flags.Duration("deadline", 0, "bounded operator duration")
	if err := flags.Parse(args[1:]); err != nil || flags.NArg() != 0 {
		return fmt.Errorf("invalid standseed flags")
	}
	var c domain.StandSeedConfig
	if err := decodeFile(*config, &c); err != nil {
		return err
	}
	p, err := service.PlanStandSeed(c)
	if err != nil {
		return err
	}
	if *batchSize < 1 || *batchSize > 25 {
		return fmt.Errorf("batch-size must be1..25")
	}
	if mode == "model" || mode == "collect" || mode == "retention" {
		*phase = mode
	}
	if *cycles < 0 || *cycles > c.Limits.MaxCycles || *deadline < 0 || *deadline > time.Duration(c.Limits.DeadlineSeconds)*time.Second {
		return fmt.Errorf("operator limits exceed recipe")
	}
	// Default dry-run does not open state, secrets, environment DSNs, or runtime ports.
	if mode == "plan" || (!*apply && mode != "preflight" && mode != "verify") {
		return json.NewEncoder(w).Encode(p)
	}
	if *credentialsOut != "" {
		if err = validateCredentialsPath(*credentialsOut); err != nil {
			return err
		}
	}
	if *stateDir != "" {
		st, e := os.Lstat(*stateDir)
		if e != nil || !st.IsDir() || st.Mode().Perm() != 0700 {
			return fmt.Errorf("state-dir must be existing private0700 directory")
		}
	}
	if *observe && (mode != "preflight" || *apply) {
		return fmt.Errorf("--observe is read-only preflight only")
	}
	if *lockPath == "" && !*observe {
		return fmt.Errorf("approved --lock required")
	}
	var lock domain.StandSeedLock
	if !*observe {
		if err = decodeFile(*lockPath, &lock); err != nil {
			return err
		}
		if *targetID != "" && *targetID != lock.TargetID {
			return fmt.Errorf("target-id/lock mismatch")
		}
		*targetID = lock.TargetID
	}
	if *targetID == "" {
		return fmt.Errorf("explicit target-id required for observation")
	}
	// No DATABASE_URL fallback and no adapter connection before explicit operator intent.
	if *apply && os.Getenv("STAND_SEED_DATABASE_URL") == "" {
		return fmt.Errorf("STAND_SEED_DATABASE_URL required")
	}
	duration := time.Duration(c.Limits.DeadlineSeconds) * time.Second
	if *deadline > 0 {
		duration = *deadline
	}
	ctx, cancel := context.WithTimeout(context.Background(), duration)
	defer cancel()
	if mode == "verify" && !*apply {
		return fmt.Errorf("phase verification requires --apply for own temporary authenticated sessions")
	}
	if *apply && *stateDir == "" {
		return fmt.Errorf("existing private --state-dir required")
	}
	if *runtimeEvidence == "" {
		*runtimeEvidence = filepath.Join(*stateDir, "runtime-evidence.json")
	}
	if *operatorCredentials == "" {
		*operatorCredentials = filepath.Join(*stateDir, "operator.json")
	}
	if *credentialsOut == "" {
		*credentialsOut = filepath.Join(*stateDir, "new81-credentials.json")
	}
	if *apply {
		if err = validateCredentialsPath(*credentialsOut); err != nil {
			return err
		}
	}
	application := appconfig.Config{UAPolicyPath: *uaPolicy, UALedgerPath: *uaLedger, FileCheckMode: os.Getenv("FILE_CHECK_MODE")}
	if *phase == "model" {
		application.MLTarget = os.Getenv("ML_SERVICE_TARGET")
		application.MLKey = os.Getenv("ML_SERVICE_API_KEY")
		application.MLTimeout = 5 * time.Minute
		if *modelStage == "batch" && mode != "verify" && application.MLTarget == "" {
			return fmt.Errorf("explicit ML_SERVICE_TARGET required for model stages")
		}
	}
	operator, err := open(ctx, p, bootstrap.StandSeedOperatorOptions{OwnerProfileFile: *ownerProfile, Upstream: bootstrap.StandSeedUpstreamOptions{HandoffDirectory: *upstreamDirectory, DataEndpointURI: *dataEndpoint, RecipeSHA256: *upstreamRecipe}, CollectionCycles: *cycles, CollectionDeadline: duration, RetentionStage: *retentionStage, RetentionBatch: *retentionBatch, Model: bootstrap.StandSeedModelOptions{Stage: *modelStage, BatchSize: *batchSize, ArchiveDirectory: filepath.Join(*stateDir, "model-inputs"), ExecutionPinPath: *executionPin, ExecutionPinSHA256: *executionPinSHA, PreparationPython: *preparationPython, PreparationSourcesPath: *preparationSources, InstallCaptureGuard: *installCaptureGuard}, DatabaseURL: os.Getenv("STAND_SEED_DATABASE_URL"), TargetID: *targetID, RuntimeEvidencePath: *runtimeEvidence, OperatorCredentialsPath: *operatorCredentials, CredentialsOut: *credentialsOut, RecipeDirectory: *recipeDirectory, RecipeManifestSHA256: *recipeManifestSHA, UAOperatorProfile: *uaOperatorProfile, Application: application})
	if err != nil {
		return err
	}
	defer operator.Close()
	if *observe {
		actual, err := operator.ObserveStandSeed(ctx)
		if err != nil {
			return err
		}
		return json.NewEncoder(w).Encode(actual)
	}
	runner := bootstrap.NewStandSeed(operator, operator).WithLock(lock)
	result, err := runner.RunStandSeed(ctx, mode, *phase, p)
	if err != nil {
		return err
	}
	return json.NewEncoder(w).Encode(result)
}

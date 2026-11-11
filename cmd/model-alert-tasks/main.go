package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/bootstrap"
	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

func main() {
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	if e := run(ctx, os.Args[1:], os.Stdout); e != nil {
		_, _ = io.WriteString(os.Stderr, "Model alert task operator failed: "+e.Error()+"\n")
		os.Exit(1)
	}
}
func parseModelTaskCommand(args []string) (domain.ModelTaskOperatorInput, error) {
	var out domain.ModelTaskOperatorInput
	bad := errors.New("invalid operator arguments")
	if len(args) == 0 {
		return out, bad
	}
	out.Action = args[0]
	if out.Action != "inspect" && out.Action != "backfill-latest" && out.Action != "reconcile" {
		return out, bad
	}
	fs := flag.NewFlagSet("model-alert-tasks", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&out.SourceCohortVersion, "source-cohort", "", "")
	fs.BoolVar(&out.Apply, "apply", false, "")
	fs.Int64Var(&out.ExpectedRunID, "expected-run-id", 0, "")
	fs.StringVar(&out.ExpectedSnapshotID, "expected-snapshot-id", "", "")
	fs.StringVar(&out.ExpectedSHA256, "expected-sha256", "", "")
	if fs.Parse(args[1:]) != nil || fs.NArg() != 0 || strings.TrimSpace(out.SourceCohortVersion) == "" || len(out.SourceCohortVersion) > 200 || out.Apply && (out.Action == "inspect" || out.ExpectedRunID <= 0 || out.ExpectedSnapshotID == "" || !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(out.ExpectedSHA256)) {
		return out, bad
	}
	return out, nil
}
func run(ctx context.Context, args []string, out io.Writer) error {
	command, e := parseModelTaskCommand(args)
	if e != nil {
		return e
	}
	profile := os.Getenv("UA_OPERATOR_PROFILE_PATH")
	if profile == "" {
		profile = "/etc/pulse/ua-operator.json"
	}
	h, e := bootstrap.OpenModelAlertTaskOperator(ctx, profile)
	if e != nil {
		return e
	}
	defer h.Close()
	result, e := h.Repository.ModelAlertTaskOperator(h.Context, h.Scope, command)
	if e != nil {
		return e
	}
	return json.NewEncoder(out).Encode(result)
}

package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"os"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/bootstrap"
	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

func main() {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if e := runUAAdmin(ctx, os.Args[1:], os.Stdout); e != nil {
		_, _ = io.WriteString(os.Stderr, "UA operator command failed\n")
		os.Exit(1)
	}
}
func runUAAdmin(ctx context.Context, args []string, out io.Writer) error {
	if len(args) == 0 {
		return errors.New("missing command")
	}
	profile := os.Getenv("UA_OPERATOR_PROFILE_PATH")
	if profile == "" {
		profile = "/etc/pulse/ua-operator.json"
	}
	var grant *grantCommand
	var command operatorCommand
	if args[0] == "grant-preview" || args[0] == "grant-apply" {
		v, e := parseGrantCommand(args)
		if e != nil {
			return e
		}
		grant = &v
	} else {
		v, e := parseOperatorCommand(args)
		if e != nil {
			return e
		}
		command = v
	}
	h, e := bootstrap.OpenUAOperator(ctx, profile, command.action == "ledger-create")
	if e != nil {
		return e
	}
	defer h.Close()
	var result any
	if grant != nil {
		if grant.Change.AppScope != h.Scope.AppScope || grant.Change.CohortVersion != h.Scope.CohortVersion {
			return errors.New("operator scope mismatch")
		}
		result, e = dispatchGrant(h.Context, *grant, grantCallbacks{PreviewGrant: func(ctx context.Context, in domain.UAGrantChange) (domain.UAGrantPreview, error) {
			return h.Operator.PreviewGrant(ctx, h.Scope, in)
		}, ApplyGrant: func(ctx context.Context, in domain.UAGrantChange, digest string) (domain.UAGrantReceipt, error) {
			return h.Operator.ApplyGrant(ctx, h.Scope, in, digest)
		}})
	} else {
		if command.action != "ledger-create" && command.expected.ExpectedPolicy != h.Scope.PolicyVersion {
			return errors.New("operator policy mismatch")
		}
		restore := domain.UARestoreInput{UAOperatorExpected: command.expected, RestoreID: command.restoreID, ExpectedLedger: command.watermark}
		switch command.action {
		case "ledger-create":
			result = struct {
				Created bool `json:"created"`
			}{true}
		case "erase-subject":
			result, e = h.Operator.EraseSubject(h.Context, domain.UAEraseSubjectInput{UAOperatorExpected: command.expected, SubjectID: command.subject})
		case "restore-prepare":
			result, e = h.Operator.RestorePrepare(h.Context, domain.UARestorePrepareInput{UAOperatorExpected: command.expected})
		case "restore-reconcile":
			result, e = h.Operator.RestoreReconcile(h.Context, restore)
		case "verify":
			result, e = h.Operator.Verify(h.Context, restore)
		case "restore-open":
			result, e = h.Operator.RestoreOpen(h.Context, domain.UARestoreOpenInput{UARestoreInput: restore, VerifyDigest: command.proof})
		}
	}
	if e != nil {
		return e
	}
	if e = ctx.Err(); e != nil {
		return e
	}
	return json.NewEncoder(out).Encode(result)
}

type operatorCommand struct {
	action           string
	expected         domain.UAOperatorExpected
	subject          int64
	restoreID, proof string
	watermark        domain.UALedgerWatermark
}

func parseOperatorCommand(args []string) (operatorCommand, error) {
	bad := errors.New("invalid operator arguments")
	var out operatorCommand
	if len(args) == 0 {
		return out, bad
	}
	budget := 16 * 1024
	for _, arg := range args {
		if len(arg) >= budget {
			return out, bad
		}
		budget -= len(arg) + 1
	}
	out.action = args[0]
	switch out.action {
	case "ledger-create":
		if len(args) != 1 {
			return out, bad
		}
		return out, nil
	case "erase-subject", "restore-prepare", "restore-reconcile", "verify", "restore-open":
	default:
		return out, bad
	}
	fs := flag.NewFlagSet("ua-admin", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.Usage = func() {}
	request := fs.String("request-id", "", "")
	policy := fs.String("policy", "", "")
	generation := fs.String("generation", "", "")
	var subject, restore, sequence, digest, proof *string
	if out.action == "erase-subject" {
		subject = fs.String("subject-id", "", "")
	}
	if out.action == "restore-reconcile" || out.action == "verify" || out.action == "restore-open" {
		restore = fs.String("restore-id", "", "")
		sequence = fs.String("ledger-sequence", "", "")
		digest = fs.String("ledger-digest", "", "")
	}
	if out.action == "restore-open" {
		proof = fs.String("verify-digest", "", "")
	}
	if _, e := scanGrantFlags(fs, args[1:]); e != nil {
		return out, bad
	}
	if fs.Parse(args[1:]) != nil || fs.NArg() != 0 {
		return out, bad
	}
	n, e := parseGrantNumber(*generation, true)
	if e != nil || !validOperatorUUID(*request) || *policy == "" {
		return out, bad
	}
	out.expected = domain.UAOperatorExpected{RequestID: *request, ExpectedPolicy: *policy, ExpectedGeneration: n}
	if subject != nil {
		out.subject, e = parseGrantNumber(*subject, true)
		if e != nil {
			return out, bad
		}
	}
	if restore != nil {
		if !validOperatorUUID(*restore) {
			return out, bad
		}
		out.restoreID = *restore
		out.watermark.Sequence, e = parseGrantNumber(*sequence, false)
		if e != nil {
			return out, bad
		}
		out.watermark.Digest = *digest
		if out.watermark.Sequence == 0 {
			if *digest != "" {
				return out, bad
			}
		} else if !operatorDigest(*digest) {
			return out, bad
		}
	}
	if proof != nil {
		if !operatorDigest(*proof) {
			return out, bad
		}
		out.proof = *proof
	}
	return out, nil
}
func operatorDigest(v string) bool {
	if len(v) != 64 {
		return false
	}
	for _, c := range v {
		if c < '0' || c > '9' && c < 'a' || c > 'f' {
			return false
		}
	}
	return true
}

func validOperatorUUID(v string) bool {
	return validGrantUUID(v) && v[14] == '4' && (v[19] == '8' || v[19] == '9' || v[19] == 'a' || v[19] == 'b')
}

package main

import (
	"context"
	"errors"
	"flag"
	"io"
	"strconv"
	"strings"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

const grantArgvBytes = 16 * 1024

type grantOperation string

type grantCommand struct {
	Operation grantOperation
	Change    domain.UAGrantChange
	Digest    string
}

type grantCallbacks struct {
	PreviewGrant func(context.Context, domain.UAGrantChange) (domain.UAGrantPreview, error)
	ApplyGrant   func(context.Context, domain.UAGrantChange, string) (domain.UAGrantReceipt, error)
}

type grantOutput struct {
	Preview *domain.UAGrantPreview
	Receipt *domain.UAGrantReceipt
}

// parseGrantCommand разбирает только grant commands без IO и process globals.
// Бюджет argv включает завершающий NUL каждого аргумента.
func parseGrantCommand(args []string) (grantCommand, error) {
	invalid := errors.New("invalid grant arguments")
	budget := grantArgvBytes
	for _, arg := range args {
		if len(arg) >= budget {
			return grantCommand{}, invalid
		}
		budget -= len(arg) + 1
	}
	if len(args) == 0 || args[0] != "grant-preview" && args[0] != "grant-apply" {
		return grantCommand{}, invalid
	}
	fs := flag.NewFlagSet("ua-admin", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.Usage = func() {}
	values := make(map[string]*string)
	for _, name := range []string{"request-id", "viewer-id", "subject-id", "permission", "app-scope", "cohort-version", "org-kind", "ngdu-id", "department-id", "expected-revision", "digest"} {
		values[name] = fs.String(name, "", "")
	}
	var revoke bool
	fs.BoolVar(&revoke, "revoke", false, "")
	seen, err := scanGrantFlags(fs, args[1:])
	if err != nil {
		return grantCommand{}, invalid
	}
	if err := fs.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return grantCommand{}, flag.ErrHelp
		}
		return grantCommand{}, invalid
	}
	if fs.NArg() != 0 {
		return grantCommand{}, invalid
	}
	for _, name := range []string{"request-id", "viewer-id", "subject-id", "permission", "app-scope", "org-kind", "expected-revision"} {
		if !seen[name] {
			return grantCommand{}, invalid
		}
	}
	if args[0] == "grant-preview" && seen["digest"] || *values["app-scope"] == "research" && seen["cohort-version"] {
		return grantCommand{}, invalid
	}
	if *values["org-kind"] == "organization" && (seen["ngdu-id"] || seen["department-id"]) || *values["org-kind"] == "ngdu" && seen["department-id"] {
		return grantCommand{}, invalid
	}
	cmd := grantCommand{Operation: grantOperation(args[0]), Digest: *values["digest"]}
	change := &cmd.Change
	change.RequestID = *values["request-id"]
	change.Permission = domain.Permission(*values["permission"])
	change.AppScope = *values["app-scope"]
	change.CohortVersion = *values["cohort-version"]
	change.Organization.Kind = *values["org-kind"]
	change.Revoke = revoke
	change.ViewerID, err = parseGrantNumber(*values["viewer-id"], true)
	if err != nil {
		return grantCommand{}, invalid
	}
	change.SubjectID, err = parseGrantNumber(*values["subject-id"], true)
	if err != nil {
		return grantCommand{}, invalid
	}
	change.ExpectedRevision, err = parseGrantNumber(*values["expected-revision"], false)
	if err != nil {
		return grantCommand{}, invalid
	}
	for _, field := range []struct {
		name   string
		target **int64
	}{{"ngdu-id", &change.Organization.NGDUID}, {"department-id", &change.Organization.DepartmentID}} {
		if *values[field.name] != "" {
			v, err := parseGrantNumber(*values[field.name], true)
			if err != nil {
				return grantCommand{}, invalid
			}
			*field.target = &v
		}
	}
	if err := validateGrantCommand(cmd); err != nil {
		return grantCommand{}, invalid
	}
	return cmd, nil
}

// dispatchGrant передаёт ровно одну уже проверенную команду trusted callback.
// Authority/context создаёт реальный main; этот helper не выдаёт operator rights.
func dispatchGrant(ctx context.Context, cmd grantCommand, cb grantCallbacks) (grantOutput, error) {
	if ctx == nil {
		return grantOutput{}, errors.New("grant context required")
	}
	if err := ctx.Err(); err != nil {
		return grantOutput{}, err
	}
	if err := validateGrantCommand(cmd); err != nil {
		return grantOutput{}, err
	}
	var out grantOutput
	var err error
	switch cmd.Operation {
	case "grant-preview":
		if cb.PreviewGrant == nil {
			return grantOutput{}, errors.New("grant preview callback unavailable")
		}
		var preview domain.UAGrantPreview
		preview, err = cb.PreviewGrant(ctx, cmd.Change)
		out.Preview = &preview
	case "grant-apply":
		if cb.ApplyGrant == nil {
			return grantOutput{}, errors.New("grant apply callback unavailable")
		}
		var receipt domain.UAGrantReceipt
		receipt, err = cb.ApplyGrant(ctx, cmd.Change, cmd.Digest)
		out.Receipt = &receipt
	}
	if err != nil {
		return grantOutput{}, &grantCallbackFailure{cause: err}
	}
	if err = ctx.Err(); err != nil {
		return grantOutput{}, err
	}
	return out, nil
}

type grantCallbackFailure struct{ cause error }

func (e *grantCallbackFailure) Error() string { return "grant operation failed" }

func (e *grantCallbackFailure) Unwrap() error { return e.cause }

// scanGrantFlags preserves stdlib syntax but forbids last-value-wins and leftovers.
func scanGrantFlags(fs *flag.FlagSet, args []string) (map[string]bool, error) {
	seen := make(map[string]bool)
	invalid := errors.New("invalid grant arguments")
	for i := 0; i < len(args); i++ {
		token := args[i]
		if !strings.HasPrefix(token, "-") || token == "-" || token == "--" {
			return nil, invalid
		}
		token = strings.TrimPrefix(token, "-")
		token = strings.TrimPrefix(token, "-")
		name, _, hasValue := strings.Cut(token, "=")
		if name == "h" {
			name = "help"
		}
		isHelp := name == "help"
		if seen[name] || !isHelp && fs.Lookup(name) == nil {
			return nil, invalid
		}
		seen[name] = true
		if name != "revoke" && !isHelp && !hasValue {
			i++
			if i >= len(args) {
				return nil, invalid
			}
		}
	}
	return seen, nil
}

func parseGrantNumber(raw string, positive bool) (int64, error) {
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || n < 0 || positive && n == 0 || strconv.FormatInt(n, 10) != raw {
		return 0, errors.New("invalid grant number")
	}
	return n, nil
}

func validGrantHex(s string, length int) bool {
	if len(s) != length {
		return false
	}
	for _, c := range s {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

func validGrantUUID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i, c := range s {
		if i == 8 || i == 13 || i == 18 || i == 23 {
			if c != '-' {
				return false
			}
		} else if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

func validateGrantCommand(cmd grantCommand) error {
	invalid := errors.New("invalid grant command")
	change := cmd.Change
	if !validGrantUUID(change.RequestID) || change.ViewerID <= 0 || change.SubjectID <= 0 || change.ExpectedRevision < 0 || !domain.UAManagerPermission(change.Permission) || len(change.CohortVersion) > grantArgvBytes {
		return invalid
	}
	switch change.AppScope {
	case "research":
		if change.CohortVersion != "" {
			return invalid
		}
	case "cohort":
		if change.CohortVersion == "" {
			return invalid
		}
	default:
		return invalid
	}
	org := change.Organization
	switch org.Kind {
	case "organization":
		if org.NGDUID != nil || org.DepartmentID != nil {
			return invalid
		}
	case "ngdu":
		if org.NGDUID == nil || *org.NGDUID <= 0 || org.DepartmentID != nil {
			return invalid
		}
	case "department":
		if org.NGDUID == nil || *org.NGDUID <= 0 || org.DepartmentID == nil || *org.DepartmentID <= 0 {
			return invalid
		}
	default:
		return invalid
	}
	switch cmd.Operation {
	case "grant-preview":
		if cmd.Digest != "" {
			return invalid
		}
	case "grant-apply":
		if !validGrantHex(cmd.Digest, 64) {
			return invalid
		}
	default:
		return invalid
	}
	return nil
}

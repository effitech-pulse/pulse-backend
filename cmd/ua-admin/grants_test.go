package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"os"
	"os/exec"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

func uaGrantCLIArgs() []string {
	return []string{"grant-preview", "--request-id", "a1234567-1234-1234-1234-123456789abc", "--viewer-id", "9007199254740993", "--subject-id", "9223372036854775807", "--permission", "ua.tasks.employee.manage", "--app-scope", "cohort", "--cohort-version", "pilot / v1", "--org-kind", "department", "--ngdu-id", "12", "--department-id", "34", "--expected-revision", "0", "--revoke"}
}
func uaGrantCLIExpected() grantCommand {
	ngdu, department := int64(12), int64(34)
	return grantCommand{Operation: "grant-preview", Change: domain.UAGrantChange{RequestID: "a1234567-1234-1234-1234-123456789abc", ViewerID: 9007199254740993, SubjectID: 9223372036854775807, Permission: domain.UATasksEmployeeManage, AppScope: "cohort", CohortVersion: "pilot / v1", Organization: domain.OrganizationScope{Kind: "department", NGDUID: &ngdu, DepartmentID: &department}, ExpectedRevision: 0, Revoke: true}}
}
func TestUAGrantCLIExactParsing(t *testing.T) {
	got, err := parseGrantCommand(uaGrantCLIArgs())
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, uaGrantCLIExpected()) {
		t.Fatalf("parsed %+v want %+v", got, uaGrantCLIExpected())
	}
}

func uaGrantCLIReplace(args []string, key, value string) []string {
	out := slices.Clone(args)
	for i := 1; i < len(out); i++ {
		if out[i] == "--"+key {
			out[i+1] = value
			return out
		}
	}
	panic("test flag not found")
}
func TestUAGrantCLIRejectMalformedArguments(t *testing.T) {
	cases := map[string][]string{
		"empty":                nil,
		"unknowncommand":       append([]string{"erase-subject"}, uaGrantCLIArgs()[1:]...),
		"mixedcommand":         append(uaGrantCLIArgs(), "grant-apply"),
		"leftover":             append(uaGrantCLIArgs(), "payload"),
		"duplicate":            append(uaGrantCLIArgs(), "--viewer-id", "1"),
		"duplicatemixedsyntax": append(uaGrantCLIArgs(), "-viewer-id=1"),
		"unknown":              append(uaGrantCLIArgs(), "--force"),
		"operatoridentity":     append(uaGrantCLIArgs(), "--operator-account-id", "1"),
		"negativeid":           uaGrantCLIReplace(uaGrantCLIArgs(), "viewer-id", "-1"),
		"zeroid":               uaGrantCLIReplace(uaGrantCLIArgs(), "viewer-id", "0"),
		"plusid":               uaGrantCLIReplace(uaGrantCLIArgs(), "viewer-id", "+1"),
		"leadingzero":          uaGrantCLIReplace(uaGrantCLIArgs(), "subject-id", "01"),
		"overflow":             uaGrantCLIReplace(uaGrantCLIArgs(), "subject-id", "9223372036854775808"),
		"emptyid":              uaGrantCLIReplace(uaGrantCLIArgs(), "subject-id", ""),
		"negativeRevision":     uaGrantCLIReplace(uaGrantCLIArgs(), "expected-revision", "-1"),
		"noncanonicalRevision": uaGrantCLIReplace(uaGrantCLIArgs(), "expected-revision", "00"),
		"negativezeroRevision": uaGrantCLIReplace(uaGrantCLIArgs(), "expected-revision", "-0"),
		"unknownpermission":    uaGrantCLIReplace(uaGrantCLIArgs(), "permission", "users.update"),
		"uppercaseuuid":        uaGrantCLIReplace(uaGrantCLIArgs(), "request-id", "A1234567-1234-1234-1234-123456789ABC"),
		"uuidshape":            uaGrantCLIReplace(uaGrantCLIArgs(), "request-id", "a1234567123412341234123456789abc"),
		"uuidhex":              uaGrantCLIReplace(uaGrantCLIArgs(), "request-id", "g1234567-1234-1234-1234-123456789abc"),
		"unknownapp":           uaGrantCLIReplace(uaGrantCLIArgs(), "app-scope", "other"),
		"researchversion":      uaGrantCLIReplace(uaGrantCLIArgs(), "app-scope", "research"),
		"emptycohortversion":   uaGrantCLIReplace(uaGrantCLIArgs(), "cohort-version", ""),
		"unknownorg":           uaGrantCLIReplace(uaGrantCLIArgs(), "org-kind", "none"),
		"organizationwithids":  uaGrantCLIReplace(uaGrantCLIArgs(), "org-kind", "organization"),
		"ngduwithdepartment":   uaGrantCLIReplace(uaGrantCLIArgs(), "org-kind", "ngdu"),
		"zerongdu":             uaGrantCLIReplace(uaGrantCLIArgs(), "ngdu-id", "0"),
		"emptydepartment":      uaGrantCLIReplace(uaGrantCLIArgs(), "department-id", ""),
		"previewdigest":        append(uaGrantCLIArgs(), "--digest", strings.Repeat("a", 64)),
		"previewemptydigest":   append(uaGrantCLIArgs(), "--digest="),
		"hugeargv":             uaGrantCLIReplace(uaGrantCLIArgs(), "cohort-version", strings.Repeat("a", 16385)),
		"badbool":              append(uaGrantCLIArgs()[:len(uaGrantCLIArgs())-1], "--revoke=maybe"),
	}
	for name, args := range cases {
		t.Run(name, func(t *testing.T) {
			got, err := parseGrantCommand(args)
			if err == nil {
				t.Fatal("malformed argv accepted")
			}
			if len(err.Error()) > 100 || strings.Contains(err.Error(), "9007199254740993") || strings.Contains(err.Error(), "a1234567-") {
				t.Fatal("parser error exposes arguments or is unbounded")
			}
			if !reflect.DeepEqual(got, grantCommand{}) {
				t.Fatal("error returned partial command")
			}
		})
	}
}
func TestUAGrantCLIApplyDigestAndHelp(t *testing.T) {
	args := uaGrantCLIArgs()
	args[0] = "grant-apply"
	if _, err := parseGrantCommand(args); err == nil {
		t.Fatal("apply without digest accepted")
	}
	for _, digest := range []string{"", strings.Repeat("a", 63), strings.Repeat("A", 64), strings.Repeat("g", 64)} {
		if _, err := parseGrantCommand(append(slices.Clone(args), "--digest", digest)); err == nil {
			t.Fatal("invalid digest accepted")
		}
	}
	digest := strings.Repeat("a", 64)
	got, err := parseGrantCommand(append(slices.Clone(args), "--digest", digest))
	if err != nil || got.Operation != "grant-apply" || got.Digest != digest {
		t.Fatalf("apply: %+v %v", got, err)
	}
	for _, help := range []string{"-h", "--help"} {
		if _, err := parseGrantCommand([]string{"grant-preview", help}); !errors.Is(err, flag.ErrHelp) {
			t.Fatalf("help: %v", err)
		}
	}
}

func TestUAGrantCLIDispatchExactlyOneCallback(t *testing.T) {
	ctx := context.Background()
	for _, op := range []grantOperation{"grant-preview", "grant-apply"} {
		t.Run(string(op), func(t *testing.T) {
			cmd := uaGrantCLIExpected()
			cmd.Operation = op
			if op == "grant-apply" {
				cmd.Digest = strings.Repeat("b", 64)
			}
			previews, applies := 0, 0
			wantPreview := domain.UAGrantPreview{Digest: strings.Repeat("c", 64), Revision: 0}
			wantReceipt := domain.UAGrantReceipt{RequestID: cmd.Change.RequestID, Revision: 1, RecordedAt: "2026-11-04T00:00:00.000000Z"}
			cb := grantCallbacks{
				PreviewGrant: func(gotCtx context.Context, got domain.UAGrantChange) (domain.UAGrantPreview, error) {
					previews++
					if gotCtx != ctx || !reflect.DeepEqual(got, cmd.Change) {
						t.Fatal("preview input changed")
					}
					return wantPreview, nil
				},
				ApplyGrant: func(gotCtx context.Context, got domain.UAGrantChange, digest string) (domain.UAGrantReceipt, error) {
					applies++
					if gotCtx != ctx || !reflect.DeepEqual(got, cmd.Change) || digest != cmd.Digest {
						t.Fatal("apply input changed")
					}
					return wantReceipt, nil
				},
			}
			out, err := dispatchGrant(ctx, cmd, cb)
			if err != nil {
				t.Fatal(err)
			}
			if op == "grant-preview" {
				if previews != 1 || applies != 0 || out.Preview == nil || out.Receipt != nil || *out.Preview != wantPreview {
					t.Fatalf("preview dispatch: %+v calls%d/%d", out, previews, applies)
				}
			} else {
				if previews != 0 || applies != 1 || out.Receipt == nil || out.Preview != nil || *out.Receipt != wantReceipt {
					t.Fatalf("apply dispatch: %+v calls%d/%d", out, previews, applies)
				}
			}
		})
	}
}

func TestUAGrantCLIRejectsForgedTypedCommands(t *testing.T) {
	cases := map[string]func(*grantCommand){
		"op":              func(c *grantCommand) { c.Operation = "restore-open" },
		"uuid":            func(c *grantCommand) { c.Change.RequestID = "A1234567-1234-1234-1234-123456789ABC" },
		"viewer":          func(c *grantCommand) { c.Change.ViewerID = 0 },
		"subject":         func(c *grantCommand) { c.Change.SubjectID = -1 },
		"permission":      func(c *grantCommand) { c.Change.Permission = "users.update" },
		"revision":        func(c *grantCommand) { c.Change.ExpectedRevision = -1 },
		"app":             func(c *grantCommand) { c.Change.AppScope = "unknown" },
		"researchversion": func(c *grantCommand) { c.Change.AppScope = "research" },
		"emptycohort":     func(c *grantCommand) { c.Change.CohortVersion = "" },
		"hugeversion":     func(c *grantCommand) { c.Change.CohortVersion = strings.Repeat("a", 16385) },
		"orgkind":         func(c *grantCommand) { c.Change.Organization.Kind = "none" },
		"orgngdu":         func(c *grantCommand) { c.Change.Organization.NGDUID = nil },
		"orgdepartment":   func(c *grantCommand) { z := int64(0); c.Change.Organization.DepartmentID = &z },
		"previewdigest":   func(c *grantCommand) { c.Digest = strings.Repeat("a", 64) },
		"applydigest":     func(c *grantCommand) { c.Operation = "grant-apply"; c.Digest = strings.Repeat("A", 64) },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			cmd := uaGrantCLIExpected()
			mutate(&cmd)
			calls := 0
			cb := grantCallbacks{PreviewGrant: func(context.Context, domain.UAGrantChange) (domain.UAGrantPreview, error) {
				calls++
				return domain.UAGrantPreview{}, nil
			}, ApplyGrant: func(context.Context, domain.UAGrantChange, string) (domain.UAGrantReceipt, error) {
				calls++
				return domain.UAGrantReceipt{}, nil
			}}
			out, err := dispatchGrant(context.Background(), cmd, cb)
			if err == nil || calls != 0 || out.Preview != nil || out.Receipt != nil {
				t.Fatal("forged typed command reached callback")
			}
		})
	}
}

func TestUAGrantCLICallbackErrorSafeAndNoRetry(t *testing.T) {
	cause := errors.New("private SQL or token must not appear in public error")
	for _, op := range []grantOperation{"grant-preview", "grant-apply"} {
		cmd := uaGrantCLIExpected()
		cmd.Operation = op
		if op == "grant-apply" {
			cmd.Digest = strings.Repeat("b", 64)
		}
		calls := 0
		cb := grantCallbacks{
			PreviewGrant: func(context.Context, domain.UAGrantChange) (domain.UAGrantPreview, error) {
				calls++
				return domain.UAGrantPreview{Digest: "not acknowledged"}, cause
			},
			ApplyGrant: func(context.Context, domain.UAGrantChange, string) (domain.UAGrantReceipt, error) {
				calls++
				return domain.UAGrantReceipt{RequestID: "not acknowledged"}, cause
			},
		}
		out, err := dispatchGrant(context.Background(), cmd, cb)
		if !errors.Is(err, cause) || err.Error() == cause.Error() || len(err.Error()) > 100 || strings.Contains(err.Error(), "private") {
			t.Fatalf("unsafe/lost error: %v", err)
		}
		if calls != 1 || out.Preview != nil || out.Receipt != nil {
			t.Fatal("callback error was retried or acknowledged")
		}
	}
}

func TestUAGrantCLIContextAndNilCallbacks(t *testing.T) {
	cmd := uaGrantCLIExpected()
	for _, op := range []grantOperation{"grant-preview", "grant-apply"} {
		cmd.Operation = op
		cmd.Digest = ""
		if op == "grant-apply" {
			cmd.Digest = strings.Repeat("b", 64)
		}
		if _, err := dispatchGrant(context.Background(), cmd, grantCallbacks{}); err == nil || len(err.Error()) > 100 {
			t.Fatal("nil callback not rejected safely")
		}
		if _, err := dispatchGrant(nil, cmd, grantCallbacks{}); err == nil {
			t.Fatal("nil context not rejected")
		}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		calls := 0
		cb := grantCallbacks{PreviewGrant: func(context.Context, domain.UAGrantChange) (domain.UAGrantPreview, error) {
			calls++
			return domain.UAGrantPreview{}, nil
		}, ApplyGrant: func(context.Context, domain.UAGrantChange, string) (domain.UAGrantReceipt, error) {
			calls++
			return domain.UAGrantReceipt{}, nil
		}}
		if _, err := dispatchGrant(ctx, cmd, cb); !errors.Is(err, context.Canceled) || calls != 0 {
			t.Fatal("canceled context dispatched")
		}
	}
}

func uaGrantCLIRemove(args []string, names ...string) []string {
	var out []string
	for i := 0; i < len(args); i++ {
		skip := false
		for _, name := range names {
			if args[i] == "--"+name {
				if name != "revoke" {
					i++
				}
				skip = true
				break
			}
		}
		if !skip {
			out = append(out, args[i])
		}
	}
	return out
}

func TestUAGrantCLIAppOrgPermissionCombinations(t *testing.T) {
	for _, app := range []string{"research", "cohort"} {
		for _, org := range []string{"organization", "ngdu", "department"} {
			for _, permission := range []domain.Permission{domain.UAWorkEmployeeRead, domain.UATasksEmployeeManage, domain.UAUsageEmployeeRead} {
				args := uaGrantCLIArgs()
				args = uaGrantCLIReplace(args, "app-scope", app)
				args = uaGrantCLIReplace(args, "org-kind", org)
				args = uaGrantCLIReplace(args, "permission", string(permission))
				args = uaGrantCLIRemove(args, "revoke")
				if app == "research" {
					args = uaGrantCLIRemove(args, "cohort-version")
				}
				if org == "organization" {
					args = uaGrantCLIRemove(args, "ngdu-id", "department-id")
				} else if org == "ngdu" {
					args = uaGrantCLIRemove(args, "department-id")
				}
				got, err := parseGrantCommand(args)
				if err != nil {
					t.Fatalf("%s/%s/%s: %v", app, org, permission, err)
				}
				if got.Change.AppScope != app || got.Change.Organization.Kind != org || got.Change.Permission != permission || got.Change.Revoke {
					t.Fatal("valid flags altered")
				}
				if app == "research" && got.Change.CohortVersion != "" || app == "cohort" && got.Change.CohortVersion != "pilot / v1" {
					t.Fatal("cohort version normalized")
				}
				if org == "organization" && (got.Change.Organization.NGDUID != nil || got.Change.Organization.DepartmentID != nil) || org == "ngdu" && (got.Change.Organization.NGDUID == nil || *got.Change.Organization.NGDUID != 12 || got.Change.Organization.DepartmentID != nil) {
					t.Fatal("org fields altered")
				}
			}
		}
	}
}

func TestUAGrantCLIRequiredFlagsAndExplicitAbsence(t *testing.T) {
	for _, name := range []string{"request-id", "viewer-id", "subject-id", "permission", "app-scope", "org-kind", "expected-revision", "cohort-version", "ngdu-id", "department-id"} {
		if _, err := parseGrantCommand(uaGrantCLIRemove(uaGrantCLIArgs(), name)); err == nil {
			t.Fatalf("missing %s accepted", name)
		}
	}
	research := uaGrantCLIReplace(uaGrantCLIRemove(uaGrantCLIArgs(), "cohort-version", "ngdu-id", "department-id"), "app-scope", "research")
	research = uaGrantCLIReplace(research, "org-kind", "organization")
	if _, err := parseGrantCommand(research); err != nil {
		t.Fatal(err)
	}
	for _, extra := range [][]string{{"--cohort-version="}, {"--ngdu-id="}, {"--department-id="}, {"--revoke=false"}, {"--"}, {"--revoke", "false"}} {
		if _, err := parseGrantCommand(append(slices.Clone(research), extra...)); err == nil {
			t.Fatal("explicit absent/duplicate/leftover flag accepted")
		}
	}
}

func TestUAGrantCLIStdlibSyntaxBoundAndIndependentCalls(t *testing.T) {
	before := flag.CommandLine
	args := uaGrantCLIArgs()
	original := slices.Clone(args)
	var equals []string
	equals = append(equals, args[0])
	for i := 1; i < len(args); i++ {
		if args[i] == "--revoke" {
			equals = append(equals, "-revoke=false")
			continue
		}
		equals = append(equals, "-"+strings.TrimPrefix(args[i], "--")+"="+args[i+1])
		i++
	}
	got, err := parseGrantCommand(equals)
	if err != nil || got.Change.Revoke {
		t.Fatalf("equals syntax: %+v %v", got, err)
	}
	a, err := parseGrantCommand(args)
	if err != nil {
		t.Fatal(err)
	}
	b, err := parseGrantCommand(args)
	if err != nil {
		t.Fatal(err)
	}
	*a.Change.Organization.NGDUID = 99
	if *b.Change.Organization.NGDUID != 12 || flag.CommandLine != before || !slices.Equal(args, original) {
		t.Fatal("parser state aliases caller/global/next call")
	}
	budget := 0
	emptyVersion := uaGrantCLIReplace(args, "cohort-version", "")
	for _, arg := range emptyVersion {
		budget += len(arg) + 1
	}
	bound := uaGrantCLIReplace(emptyVersion, "cohort-version", strings.Repeat("v", 16384-budget))
	if _, err := parseGrantCommand(bound); err != nil {
		t.Fatal("exact16KiB argv rejected")
	}
	over := slices.Clone(bound)
	for i := range over {
		if over[i] == "--cohort-version" {
			over[i+1] += "v"
			break
		}
	}
	if _, err := parseGrantCommand(over); err == nil {
		t.Fatal("over16KiB argv accepted")
	}
	maxRevision := uaGrantCLIReplace(args, "expected-revision", "9223372036854775807")
	if got, err := parseGrantCommand(maxRevision); err != nil || got.Change.ExpectedRevision != 9223372036854775807 {
		t.Fatal("revision precision changed")
	}
}

func TestUAGrantCLICanceledDuringCallbackAndErrorTypes(t *testing.T) {
	for _, op := range []grantOperation{"grant-preview", "grant-apply"} {
		cmd := uaGrantCLIExpected()
		cmd.Operation = op
		if op == "grant-apply" {
			cmd.Digest = strings.Repeat("a", 64)
		}
		ctx, cancel := context.WithCancel(context.Background())
		calls := 0
		cb := grantCallbacks{PreviewGrant: func(context.Context, domain.UAGrantChange) (domain.UAGrantPreview, error) {
			calls++
			cancel()
			return domain.UAGrantPreview{Digest: "unacknowledged"}, nil
		}, ApplyGrant: func(context.Context, domain.UAGrantChange, string) (domain.UAGrantReceipt, error) {
			calls++
			cancel()
			return domain.UAGrantReceipt{RequestID: "unacknowledged"}, nil
		}}
		out, err := dispatchGrant(ctx, cmd, cb)
		if !errors.Is(err, context.Canceled) || calls != 1 || out.Preview != nil || out.Receipt != nil {
			t.Fatal("mid-callback cancellation acknowledged or retried")
		}
		cause := &domain.Error{Kind: domain.Unavailable, Message: "private cause"}
		cb.PreviewGrant = func(context.Context, domain.UAGrantChange) (domain.UAGrantPreview, error) {
			return domain.UAGrantPreview{}, cause
		}
		cb.ApplyGrant = func(context.Context, domain.UAGrantChange, string) (domain.UAGrantReceipt, error) {
			return domain.UAGrantReceipt{}, cause
		}
		_, err = dispatchGrant(context.Background(), cmd, cb)
		var classified *domain.Error
		if !errors.As(err, &classified) || classified != cause || err.Error() != "grant operation failed" {
			t.Fatal("classification/cause leaked or lost")
		}
	}
}

func TestUAGrantCLINoFallbackToOtherCallback(t *testing.T) {
	calls := 0
	cmd := uaGrantCLIExpected()
	applyOnly := grantCallbacks{ApplyGrant: func(context.Context, domain.UAGrantChange, string) (domain.UAGrantReceipt, error) {
		calls++
		return domain.UAGrantReceipt{}, nil
	}}
	if _, err := dispatchGrant(context.Background(), cmd, applyOnly); err == nil || calls != 0 {
		t.Fatal("preview fell back to apply")
	}
	cmd.Operation = "grant-apply"
	cmd.Digest = strings.Repeat("a", 64)
	previewOnly := grantCallbacks{PreviewGrant: func(context.Context, domain.UAGrantChange) (domain.UAGrantPreview, error) {
		calls++
		return domain.UAGrantPreview{}, nil
	}}
	if _, err := dispatchGrant(context.Background(), cmd, previewOnly); err == nil || calls != 0 {
		t.Fatal("apply fell back to preview")
	}
	expired, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	if _, err := dispatchGrant(expired, cmd, applyOnly); !errors.Is(err, context.DeadlineExceeded) || calls != 0 {
		t.Fatal("expired command dispatched")
	}
}

func TestUAGrantCLIConcurrentIndependentParses(t *testing.T) {
	input := uaGrantCLIArgs()
	before := slices.Clone(input)
	global := flag.CommandLine
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cmd, err := parseGrantCommand(input)
			if err != nil || !reflect.DeepEqual(cmd, uaGrantCLIExpected()) {
				t.Errorf("independent parse: %v", err)
				return
			}
			*cmd.Change.Organization.NGDUID = 99
		}()
	}
	wg.Wait()
	if !slices.Equal(input, before) || flag.CommandLine != global {
		t.Fatal("concurrent parser changed process/input state")
	}
}

func TestUAGrantCLISilence(t *testing.T) {
	command := exec.Command(os.Args[0], "-test.run=^TestUAGrantCLIProcessSilenceHelper$", "--", "ua-grant-silence")
	var stdout, stderr bytes.Buffer
	command.Stdout = &stdout
	command.Stderr = &stderr
	if err := command.Run(); err != nil {
		t.Fatalf("silence helper failed: %v", err)
	}
	if stdout.String() != "PASS\n" || stderr.Len() != 0 {
		t.Fatal("grant helper wrote stdout/stderr")
	}
}
func TestUAGrantCLIProcessSilenceHelper(t *testing.T) {
	if !slices.Contains(flag.Args(), "ua-grant-silence") {
		return
	}
	valid := uaGrantCLIArgs()
	for _, args := range [][]string{valid, {"grant-preview", "--help"}, append(slices.Clone(valid), "--unknown-private-flag"), append(slices.Clone(valid[:len(valid)-1]), "--revoke=private-value")} {
		_, _ = parseGrantCommand(args)
	}
	cause := errors.New("private callback failure")
	_, err := dispatchGrant(context.Background(), uaGrantCLIExpected(), grantCallbacks{PreviewGrant: func(ctx context.Context, _ domain.UAGrantChange) (domain.UAGrantPreview, error) {
		if _, ok := domain.UAOperator(ctx); ok {
			t.Fatal("helper manufactured operator authority")
		}
		return domain.UAGrantPreview{}, cause
	}})
	if !errors.Is(err, cause) || err.Error() != "grant operation failed" {
		t.Fatal("callback error behavior changed")
	}
}

package bootstrap

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"

	"github.com/google/uuid"

	"github.com/effitech-pulse/pulse-backend/internal/adapter/telemetry"
	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/repository/postgres"
	"github.com/effitech-pulse/pulse-backend/internal/service"
)

const StandSeedStorageLayout = "stand-storage-ack-v2"

// StandSeedUpstreamOptions передаётся только из защищённого operator profile; URI не логируется.
type StandSeedUpstreamOptions struct {
	HandoffDirectory string
	DataEndpointURI  string `json:"-"`
	RecipeSHA256     string
}

// StandSeedUpstreamHandoff возвращает только private locators и публичную binding identity.
type StandSeedUpstreamHandoff struct {
	Status        string                  `json:"status"`
	StorageLayout string                  `json:"storage_layout"`
	Binding       domain.StandSeedBinding `json:"binding"`
	ReaderRole    string                  `json:"reader_role"`
	WriterRole    string                  `json:"writer_role"`
	ReaderDSNFile string                  `json:"-"`
	WriterDSNFile string                  `json:"-"`
	BindingFile   string                  `json:"-"`
}

type StandSeedRetentionPort interface {
	ApproveStandSeedRetention(context.Context, domain.StandSeedOperation, domain.StandSeedRetentionPolicy) error
	RetainStandSeed(context.Context, string, int) (domain.StandSeedRetentionReport, error)
}
type StandSeedCollectionHandoffPort interface {
	StandSeedCollectionProgress(context.Context, string) (domain.StandSeedCollectionProgress, error)
	HandoffStandSeedCollection(context.Context, string, domain.StandSeedCollectionProgress) error
}

// StandSeedUpstreamServices соединяет прежние ordinary Integrations/collection/retention ports.
type StandSeedUpstreamServices struct {
	Collection *service.StandSeedCollection
	Retention  StandSeedRetentionPort
	Handoff    StandSeedCollectionHandoffPort
}

type StandSeedPublisher interface {
	PublishStandSeedUpstreamCredentials(context.Context, domain.StandSeedBinding, postgres.StandSeedCredential, postgres.StandSeedCredential) error
}

type StandSeedUpstream struct {
	store     *postgres.Repository
	publisher StandSeedPublisher
	target    string
	plan      domain.StandSeedPlan
	options   StandSeedUpstreamOptions
}

func requireStandUpstreamActor(ctx context.Context) error {
	p, ok := domain.CurrentPrincipal(ctx)
	if !ok || !domain.RBACEnforced(ctx) || domain.ExecutionActor(ctx) != domain.ExecutionAccount || p.AccountID == nil || *p.AccountID <= 0 || p.Authorization == nil || p.Authorization.AccountID != *p.AccountID || !p.Authorization.FullApplicationScope() {
		return domain.NewError(domain.Forbidden, "personal_stand_operator_required")
	}
	if !domain.ValidFileSHA256("sha256:" + domain.CurrentUASessionDigest(ctx)) {
		return domain.NewError(domain.Unauthorized, "personal_stand_session_required")
	}
	for _, permission := range domain.PermissionCatalog() {
		if e := p.Authorization.Require(permission.Key); e != nil {
			return e
		}
	}
	return nil
}

// NewStandSeedUpstream не выполняет writes и не создаёт principal/runtime lock.
// Publish вызывается только внутри существующего guarded operator phase с новым nine-dimension lock.
func NewStandSeedUpstream(ctx context.Context, store *postgres.Repository, publisher StandSeedPublisher, target string, plan domain.StandSeedPlan, opt StandSeedUpstreamOptions) (*StandSeedUpstream, error) {
	if e := requireStandUpstreamActor(ctx); e != nil {
		return nil, e
	}
	canonical, e := service.PlanStandSeed(plan.Config)
	id, idErr := uuid.Parse(target)
	if e != nil || !reflect.DeepEqual(canonical, plan) || idErr != nil || id == uuid.Nil || id.String() != target || store == nil || publisher == nil || reflect.ValueOf(publisher).Kind() == reflect.Pointer && reflect.ValueOf(publisher).IsNil() || !domain.ValidFileSHA256("sha256:"+opt.RecipeSHA256) {
		return nil, fmt.Errorf("exact stand upstream configuration required")
	}
	bound, ok := publisher.(interface {
		standSeedPublisherFor(*postgres.Repository, string, string, string) bool
	})
	if !ok || !bound.standSeedPublisherFor(store, target, plan.Fingerprint, opt.RecipeSHA256) {
		return nil, fmt.Errorf("publisher must bind the actual application target/plan")
	}
	if _, e = standUpstreamEndpoint(opt.DataEndpointURI); e != nil {
		return nil, e
	}
	root, e := standUpstreamDirectory(opt.HandoffDirectory)
	if e != nil {
		return nil, e
	}
	root.Close()
	return &StandSeedUpstream{store: store, publisher: publisher, target: target, plan: plan, options: opt}, nil
}

// Publish готовит journal-owned source/current canonical capture, экспортирует новые private credentials,
// затем вызывает реальный atomic role/publisher adapter. Файлы никогда не перезаписываются.
func (s *StandSeedUpstream) Publish(ctx context.Context) (out StandSeedUpstreamHandoff, err error) {
	if e := requireStandUpstreamActor(ctx); e != nil {
		return out, e
	}
	binding, e := s.store.PrepareStandSeedUpstream(ctx, s.target, s.plan, s.options.RecipeSHA256)
	if e != nil {
		return out, e
	}
	bundle, e := standUpstreamBundle(s.options, binding)
	if e != nil {
		return out, e
	}
	if e = s.publisher.PublishStandSeedUpstreamCredentials(ctx, binding, bundle.Reader, bundle.Writer); e != nil {
		return out, e
	}
	out = StandSeedUpstreamHandoff{Status: "published_unverified", StorageLayout: StandSeedStorageLayout, Binding: binding, ReaderRole: bundle.Reader.Role, WriterRole: bundle.Writer.Role, ReaderDSNFile: filepath.Join(s.options.HandoffDirectory, "reader.dsn"), WriterDSNFile: filepath.Join(s.options.HandoffDirectory, "writer.dsn"), BindingFile: filepath.Join(s.options.HandoffDirectory, "binding.json")}
	root, e := standUpstreamDirectory(s.options.HandoffDirectory)
	if e != nil {
		return out, e
	}
	defer root.Close()
	raw, e := json.MarshalIndent(out, "", "  ")
	if e != nil {
		return out, e
	}
	if e = standUpstreamWrite(root, "binding.json", append(raw, '\n'), true); e != nil {
		return out, e
	}
	return out, nil
}

// Services сохраняет actor context и обычные lease/current-authority пути; ML не подключается.
func (s *StandSeedUpstream) Services(ctx context.Context) (StandSeedUpstreamServices, error) {
	return standSeedUpstreamServices(ctx, s.store, s.target)
}

func standSeedUpstreamServices(ctx context.Context, store *postgres.Repository, target string) (StandSeedUpstreamServices, error) {
	var out StandSeedUpstreamServices
	if e := requireStandUpstreamActor(ctx); e != nil {
		return out, e
	}
	progress, e := store.StandSeedCollectionProgress(ctx, target)
	if e != nil {
		return out, e
	}
	if progress.SourceID == "" {
		return out, fmt.Errorf("published upstream source required")
	}
	scope, e := service.NewFundScope(ctx, store, "stand-fleet-v1")
	if e != nil {
		return out, e
	}
	integrations := service.NewIntegrations(store, telemetry.Connector{AllowedHosts: []string{"stand-data"}}, telemetry.Secrets{}).WithScope(scope)
	out = StandSeedUpstreamServices{Collection: service.NewStandSeedCollection(store, integrations), Retention: store, Handoff: store}
	return out, nil
}

type standPrivateUpstreamBundle struct {
	StorageLayout string                       `json:"storage_layout"`
	Binding       domain.StandSeedBinding      `json:"binding"`
	ReaderRole    string                       `json:"reader_role"`
	WriterRole    string                       `json:"writer_role"`
	Reader        postgres.StandSeedCredential `json:"-"`
	Writer        postgres.StandSeedCredential `json:"-"`
}

func standUpstreamEndpoint(raw string) (*url.URL, error) {
	u, e := url.Parse(raw)
	if e != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") || u.User != nil || u.Hostname() == "" || u.Port() == "" || u.Path == "" || u.Path == "/" || u.RawPath != "" || u.Fragment != "" || u.Opaque != "" {
		return nil, fmt.Errorf("explicit single PostgreSQL URI required")
	}
	q, e := url.ParseQuery(u.RawQuery)
	if e != nil {
		return nil, fmt.Errorf("ambiguous PostgreSQL URI")
	}
	clean := url.Values{}
	for k, v := range q {
		if len(v) != 1 || v[0] == "" {
			return nil, fmt.Errorf("ambiguous PostgreSQL URI")
		}
		switch k {
		case "sslmode", "connect_timeout":
			clean[k] = v
		default:
			return nil, fmt.Errorf("PostgreSQL endpoint or credential override refused")
		}
	}
	if clean.Get("sslmode") == "" {
		return nil, fmt.Errorf("explicit PostgreSQL TLS mode required")
	}
	u.User = nil
	u.RawQuery = clean.Encode()
	return u, nil
}

func standUpstreamDirectory(path string) (*os.Root, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return nil, fmt.Errorf("absolute private handoff directory required")
	}
	info, e := os.Lstat(path)
	if e != nil || !info.IsDir() || info.Mode().Perm() != 0700 {
		return nil, fmt.Errorf("private0700handoff directory required")
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || st.Uid != uint32(os.Getuid()) {
		return nil, fmt.Errorf("operator-owned handoff directory required")
	}
	root, e := os.OpenRoot(path)
	if e != nil {
		return nil, fmt.Errorf("private handoff unavailable")
	}
	opened, e := root.Stat(".")
	if e != nil || !os.SameFile(info, opened) {
		root.Close()
		return nil, fmt.Errorf("private handoff directory changed")
	}
	return root, nil
}
func standUpstreamRead(root *os.Root, name string) ([]byte, error) {
	info, e := root.Lstat(name)
	if e != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 {
		return nil, fmt.Errorf("private regular0600handoff file required")
	}
	f, e := root.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if e != nil {
		return nil, fmt.Errorf("private handoff read failed")
	}
	defer f.Close()
	opened, e := f.Stat()
	if e != nil || !os.SameFile(info, opened) {
		return nil, fmt.Errorf("private handoff changed")
	}
	st, ok := opened.Sys().(*syscall.Stat_t)
	if !ok || st.Uid != uint32(os.Getuid()) || st.Nlink != 1 {
		return nil, fmt.Errorf("operator-owned private handoff required")
	}
	raw, e := io.ReadAll(io.LimitReader(f, 2*1024*1024+1))
	if e != nil || len(raw) > 2*1024*1024 {
		return nil, fmt.Errorf("bounded handoff file required")
	}
	return raw, nil
}
func standUpstreamWrite(root *os.Root, name string, raw []byte, replay bool) error {
	f, e := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if os.IsExist(e) && replay {
		prior, err := standUpstreamRead(root, name)
		if err == nil && bytes.Equal(prior, raw) {
			return nil
		}
		return fmt.Errorf("private handoff identity mismatch")
	}
	if e != nil {
		return fmt.Errorf("exclusive private handoff file required")
	}
	_, e = f.Write(raw)
	if e == nil {
		e = f.Sync()
	}
	closed := f.Close()
	if e != nil || closed != nil {
		return fmt.Errorf("private handoff write failed")
	}
	return nil
}

func standUpstreamBundle(opt StandSeedUpstreamOptions, b domain.StandSeedBinding) (standPrivateUpstreamBundle, error) {
	var out standPrivateUpstreamBundle
	endpoint, e := standUpstreamEndpoint(opt.DataEndpointURI)
	if e != nil {
		return out, e
	}
	root, e := standUpstreamDirectory(opt.HandoffDirectory)
	if e != nil {
		return out, e
	}
	defer root.Close()
	if _, e = root.Lstat("pending.json"); os.IsNotExist(e) {
		dir, e := root.Open(".")
		if e != nil {
			return out, fmt.Errorf("private directory unavailable")
		}
		entries, e := dir.Readdirnames(-1)
		dir.Close()
		if e != nil || len(entries) != 0 {
			return out, fmt.Errorf("fresh empty or complete original private handoff required")
		}
		out = standPrivateUpstreamBundle{StorageLayout: StandSeedStorageLayout, Binding: b}
		for _, entry := range []struct {
			name, prefix string
			credential   *postgres.StandSeedCredential
		}{{"reader.dsn", "stand_seed_ro_", &out.Reader}, {"writer.dsn", "stand_seed_rw_", &out.Writer}} {
			secret := make([]byte, 32)
			if _, e = rand.Read(secret); e != nil {
				return out, fmt.Errorf("secure stand credential generation failed")
			}
			*entry.credential = postgres.StandSeedCredential{Role: entry.prefix + strings.ReplaceAll(uuid.NewString(), "-", ""), Password: hex.EncodeToString(secret)}
			uri := *endpoint
			uri.User = url.UserPassword(entry.credential.Role, entry.credential.Password)
			if e = standUpstreamWrite(root, entry.name, []byte(uri.String()+"\n"), false); e != nil {
				return out, e
			}
		}
		out.ReaderRole = out.Reader.Role
		out.WriterRole = out.Writer.Role
		raw, e := json.MarshalIndent(out, "", "  ")
		if e != nil {
			return out, e
		}
		if e = standUpstreamWrite(root, "pending.json", append(raw, '\n'), false); e != nil {
			return out, e
		}
		return out, nil
	}
	raw, e := standUpstreamRead(root, "pending.json")
	if e != nil {
		return out, e
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if uaOperatorUniqueJSON(raw) != nil {
		return out, fmt.Errorf("ambiguous private upstream preparation")
	}
	if e = decoder.Decode(&out); e != nil {
		return out, fmt.Errorf("invalid private upstream preparation")
	}
	if decoder.Decode(new(any)) != io.EOF {
		return out, fmt.Errorf("trailing private upstream preparation")
	}
	if out.StorageLayout != StandSeedStorageLayout || !reflect.DeepEqual(out.Binding, b) {
		return out, fmt.Errorf("private upstream binding changed")
	}
	for _, entry := range []struct {
		name, role string
		credential *postgres.StandSeedCredential
	}{{"reader.dsn", out.ReaderRole, &out.Reader}, {"writer.dsn", out.WriterRole, &out.Writer}} {
		raw, e := standUpstreamRead(root, entry.name)
		if e != nil {
			return out, e
		}
		uri, e := url.Parse(string(bytes.TrimSpace(raw)))
		if e != nil || uri.User == nil || uri.User.Username() != entry.role {
			return out, fmt.Errorf("private upstream credential identity changed")
		}
		password, ok := uri.User.Password()
		if !ok || !domain.ValidFileSHA256("sha256:"+password) {
			return out, fmt.Errorf("private upstream credential malformed")
		}
		uri.User = nil
		if uri.String() != endpoint.String() {
			return out, fmt.Errorf("private upstream endpoint changed")
		}
		*entry.credential = postgres.StandSeedCredential{Role: entry.role, Password: password}
	}
	return out, nil
}

// Retention requests remain explicit journal operations, not automatic policy activation.
func (s *StandSeedUpstream) RetentionPolicy() domain.StandSeedRetentionPolicy {
	return domain.StandSeedRetentionPolicy{TargetID: s.target, RecipeSHA256: s.options.RecipeSHA256, Policy: "stand-retention-v1"}
}

package bootstrap

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/service"
)

type standRecipeMember struct {
	Ordinal int    `json:"ordinal"`
	Number  string `json:"number"`
	File    string `json:"file"`
	SHA256  string `json:"sha256"`
}
type standRecipeManifest struct {
	SchemaVersion  int                 `json:"schema_version"`
	DatasetVersion string              `json:"dataset_version"`
	PhysicalRecipe string              `json:"physical_recipe"`
	Seed           int64               `json:"seed"`
	T0             time.Time           `json:"t0"`
	RecipeSHA256   string              `json:"recipe_sha256"`
	SourceFiles    map[string]string   `json:"source_files"`
	Members        []standRecipeMember `json:"members"`
}
type standRecipeDocument struct {
	SchemaVersion int                          `json:"schema_version"`
	Ordinal       int                          `json:"ordinal"`
	Number        string                       `json:"number"`
	RecipeSHA256  string                       `json:"recipe_sha256"`
	T0            time.Time                    `json:"t0"`
	Daily         []domain.DailyFlowSourceRow  `json:"daily"`
	Operating     []StandSeedOperatingInterval `json:"operating"`
}

// StandRecipeExport reads only exact immutable Data export bytes; no formulas/HTTP.
type StandRecipeExport struct {
	directory string
	target    string
	plan      domain.StandSeedPlan
	manifest  standRecipeManifest
}

func standBytesSHA(raw []byte) string { v := sha256.Sum256(raw); return hex.EncodeToString(v[:]) }
func standDigest(v string) bool {
	raw, e := hex.DecodeString(v)
	return e == nil && len(raw) == 32 && hex.EncodeToString(raw) == v
}
func readStandPrivate(path string, limit int64) ([]byte, error) {
	if !filepath.IsAbs(path) {
		return nil, fmt.Errorf("absolute private file required")
	}
	fd, e := syscall.Open(path, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if e != nil {
		return nil, fmt.Errorf("private file unavailable")
	}
	f := os.NewFile(uintptr(fd), path)
	defer f.Close()
	st, e := f.Stat()
	if e != nil || !st.Mode().IsRegular() || st.Mode().Perm() != 0600 {
		return nil, fmt.Errorf("regular private0600 file required")
	}
	raw, e := io.ReadAll(io.LimitReader(f, limit+1))
	if e != nil || int64(len(raw)) > limit {
		return nil, fmt.Errorf("private file exceeds bound")
	}
	return raw, nil
}
func decodeStandJSON(raw []byte, dst any) error {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if d.Decode(dst) != nil || d.Decode(new(any)) != io.EOF {
		return fmt.Errorf("invalid typed stand JSON")
	}
	return nil
}
func OpenStandRecipeExport(directory, manifestSHA string, p domain.StandSeedPlan) (*StandRecipeExport, error) {
	st, e := os.Lstat(directory)
	if e != nil || !filepath.IsAbs(directory) || !st.IsDir() || st.Mode()&os.ModeSymlink != 0 || st.Mode().Perm() != 0700 {
		return nil, fmt.Errorf("private recipe directory required")
	}
	raw, e := readStandPrivate(filepath.Join(directory, "manifest.json"), 1<<20)
	if e != nil {
		return nil, e
	}
	if !standDigest(manifestSHA) || standBytesSHA(raw) != manifestSHA {
		return nil, fmt.Errorf("recipe manifest exact bytes mismatch")
	}
	var m standRecipeManifest
	if e = decodeStandJSON(raw, &m); e != nil {
		return nil, e
	}
	if m.SchemaVersion != 1 || m.DatasetVersion != p.Config.DatasetVersion || m.PhysicalRecipe != p.Config.PhysicalRecipe || m.Seed != p.Config.Seed || !m.T0.Equal(p.Config.T0) || !standDigest(m.RecipeSHA256) || len(m.Members) != 1000 || len(m.SourceFiles) != 3 {
		return nil, fmt.Errorf("recipe manifest identity mismatch")
	}
	for _, name := range []string{"stand_seed.py", "dev_live.py", "stand_domain.py"} {
		if !standDigest(m.SourceFiles[name]) {
			return nil, fmt.Errorf("recipe source pin missing")
		}
	}
	for i, entry := range m.Members {
		if entry.Ordinal != i || entry.Number != p.Members[i].Number || entry.File != entry.Number+".json" || !standDigest(entry.SHA256) {
			return nil, fmt.Errorf("recipe member binding mismatch")
		}
	}
	return &StandRecipeExport{directory: directory, plan: p, manifest: m}, nil
}
func (r *StandRecipeExport) RecipeSHA256() string { return r.manifest.RecipeSHA256 }
func (r *StandRecipeExport) document(ctx context.Context, p domain.StandSeedPlan, m domain.StandSeedMember) (standRecipeDocument, string, error) {
	var out standRecipeDocument
	if e := ctx.Err(); e != nil {
		return out, "", e
	}
	if p.Fingerprint != r.plan.Fingerprint || m.Ordinal < 0 || m.Ordinal >= len(r.manifest.Members) || p.Members[m.Ordinal] != m {
		return out, "", fmt.Errorf("recipe plan/member mismatch")
	}
	entry := r.manifest.Members[m.Ordinal]
	raw, e := readStandPrivate(filepath.Join(r.directory, entry.File), 1<<20)
	if e != nil {
		return out, "", e
	}
	hash := standBytesSHA(raw)
	if hash != entry.SHA256 {
		return out, "", fmt.Errorf("recipe member exact bytes mismatch")
	}
	if e = decodeStandJSON(raw, &out); e != nil {
		return out, "", e
	}
	if out.SchemaVersion != 1 || out.Ordinal != m.Ordinal || out.Number != m.Number || out.RecipeSHA256 != r.manifest.RecipeSHA256 || !out.T0.Equal(p.Config.T0) {
		return out, "", fmt.Errorf("recipe document identity mismatch")
	}
	if e = validateStandOperating(p, out.Operating); e != nil {
		return out, "", e
	}
	return out, hash, nil
}
func (r *StandRecipeExport) Daily(ctx context.Context, p domain.StandSeedPlan, m domain.StandSeedMember, id int64) (service.StandSeedDailyCapture, error) {
	doc, hash, e := r.document(ctx, p, m)
	if e != nil {
		return service.StandSeedDailyCapture{}, e
	}
	capture := service.StandSeedDailyCapture{TargetID: r.target, PlanSHA256: p.Fingerprint, RecipeSHA256: r.manifest.RecipeSHA256, InputSHA256: hash, WellID: id, Number: m.Number, Rows: doc.Daily}
	// Target is bound by the operator constructor, not by Data.
	if e = service.ValidateStandSeedDailyCapture(p, capture); e != nil {
		return service.StandSeedDailyCapture{}, e
	}
	return capture, nil
}
func (r *StandRecipeExport) Operating(ctx context.Context, p domain.StandSeedPlan, m domain.StandSeedMember, id int64) ([]StandSeedOperatingInterval, error) {
	doc, _, e := r.document(ctx, p, m)
	return doc.Operating, e
}

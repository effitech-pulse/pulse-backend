package bootstrap

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestStandRecipeExportRejectsTamper(t *testing.T) {
	p := standBootstrapPlan(t)
	dir := t.TempDir()
	if e := os.Chmod(dir, 0700); e != nil {
		t.Fatal(e)
	}
	manifest := standRecipeManifest{SchemaVersion: 1, DatasetVersion: p.Config.DatasetVersion, PhysicalRecipe: p.Config.PhysicalRecipe, Seed: p.Config.Seed, T0: p.Config.T0, RecipeSHA256: stringHashForTest, SourceFiles: map[string]string{"stand_seed.py": stringHashForTest, "dev_live.py": stringHashForTest, "stand_domain.py": stringHashForTest}}
	for _, m := range p.Members {
		manifest.Members = append(manifest.Members, standRecipeMember{Ordinal: m.Ordinal, Number: m.Number, File: m.Number + ".json", SHA256: stringHashForTest})
	}
	raw, _ := json.Marshal(manifest)
	sum := sha256.Sum256(raw)
	path := filepath.Join(dir, "manifest.json")
	if e := os.WriteFile(path, raw, 0600); e != nil {
		t.Fatal(e)
	}
	if _, e := OpenStandRecipeExport(dir, hex.EncodeToString(sum[:]), p); e != nil {
		t.Fatal(e)
	}
	if _, e := OpenStandRecipeExport(dir, stringHashForTest, p); e == nil {
		t.Fatal("wrong exact manifest SHA accepted")
	}
	manifest.Members[1].File = "../outside"
	raw, _ = json.Marshal(manifest)
	sum = sha256.Sum256(raw)
	_ = os.WriteFile(path, raw, 0600)
	if _, e := OpenStandRecipeExport(dir, hex.EncodeToString(sum[:]), p); e == nil {
		t.Fatal("unsafe member path accepted")
	}
}

const stringHashForTest = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

// Optional operator artifact proof; ordinary standalone tests need no task files.
func TestStandRecipeExportActualArtifact(t *testing.T) {
	dir := os.Getenv("STAND_DOMAIN_EXPORT_TEST_DIRECTORY")
	hash := os.Getenv("STAND_DOMAIN_EXPORT_TEST_MANIFEST_SHA256")
	if dir == "" || hash == "" {
		t.Skip("explicit immutable synthetic domain export locator/hash required")
	}
	p := standBootstrapPlan(t)
	source, e := OpenStandRecipeExport(dir, hash, p)
	if e != nil {
		t.Fatal(e)
	}
	source.target = "265a3ee6-f68d-41b8-92f7-beac12dba324"
	total := 0
	for _, member := range p.Members {
		capture, e := source.Daily(context.Background(), p, member, int64(member.Ordinal+1))
		if e != nil {
			t.Fatal(member.Number, e)
		}
		if len(capture.Rows) != 90 || capture.TargetID != source.target || !standDigest(capture.InputSHA256) {
			t.Fatal("capture provenance mismatch")
		}
		intervals, e := source.Operating(context.Background(), p, member, int64(member.Ordinal+1))
		if e != nil {
			t.Fatal(e)
		}
		total += len(intervals)
	}
	t.Logf("exact1000 member files parsed;90000 closed-MSK daily facts,%d physical intervals", total)
}

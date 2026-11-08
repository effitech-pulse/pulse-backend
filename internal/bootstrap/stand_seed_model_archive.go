package bootstrap

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

const standCaptureMaxBytes = 8 << 20
const standCaptureArchiveMax = 512 << 20

type StandCaptureArchive struct{ directory string }

func OpenStandCaptureArchive(directory string) (*StandCaptureArchive, error) {
	if directory == "" {
		return nil, fmt.Errorf("private capture directory required")
	}
	created := false
	if e := os.Mkdir(directory, 0700); e != nil {
		if !os.IsExist(e) {
			return nil, e
		}
	} else {
		created = true
	}
	if created {
		if e := syncStandDirectory(filepath.Dir(directory)); e != nil {
			return nil, e
		}
	}
	info, e := os.Lstat(directory)
	if e != nil || !info.IsDir() || info.Mode().Perm() != 0700 || info.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("capture directory must be regular private0700")
	}
	return &StandCaptureArchive{directory: directory}, nil
}
func (a *StandCaptureArchive) path(hash string) string {
	return filepath.Join(a.directory, strings.TrimPrefix(hash, "sha256:")+".csv.gz")
}
func (a *StandCaptureArchive) size() (int64, error) {
	entries, e := os.ReadDir(a.directory)
	if e != nil {
		return 0, e
	}
	var total int64
	for _, entry := range entries {
		info, e := entry.Info()
		if e != nil {
			return 0, e
		}
		if !info.Mode().IsRegular() || info.Mode().Perm() != 0600 {
			return 0, fmt.Errorf("unexpected capture archive entry")
		}
		total += info.Size()
	}
	return total, nil
}

// Store fsyncs a content-addressed gzip then links without overwrite. A replay
// verifies both expanded bytes and gzip digest before trusting an existing file.
func (a *StandCaptureArchive) Store(content []byte) (string, error) {
	if len(content) == 0 || len(content) > standCaptureMaxBytes {
		return "", fmt.Errorf("stand input exceeds8MiB")
	}
	hash := domain.FileSHA256(content)
	if _, e := os.Lstat(a.path(hash)); e == nil {
		raw, digest, e := a.read(hash, 0)
		if e != nil {
			return "", e
		}
		if !bytes.Equal(raw, content) {
			return "", fmt.Errorf("capture collision")
		}
		return digest, nil
	} else if !os.IsNotExist(e) {
		return "", e
	}
	size, e := a.size()
	if e != nil {
		return "", e
	}
	temp, e := os.CreateTemp(a.directory, ".capture-")
	if e != nil {
		return "", e
	}
	defer os.Remove(temp.Name())
	defer temp.Close()
	if e = temp.Chmod(0600); e != nil {
		return "", e
	}
	digest := sha256.New()
	writer := gzip.NewWriter(io.MultiWriter(temp, digest))
	if _, e = writer.Write(content); e != nil {
		return "", e
	}
	if e = writer.Close(); e != nil {
		return "", e
	}
	info, e := temp.Stat()
	if e != nil {
		return "", e
	}
	if size+info.Size() > standCaptureArchiveMax {
		return "", fmt.Errorf("stand gzip archive exceeds512MiB")
	}
	if e = temp.Sync(); e != nil {
		return "", e
	}
	if e = temp.Close(); e != nil {
		return "", e
	}
	if e = os.Link(temp.Name(), a.path(hash)); e != nil {
		return "", e
	}
	if e = syncStandDirectory(a.directory); e != nil {
		return "", e
	}
	return hex.EncodeToString(digest.Sum(nil)), nil
}
func syncStandDirectory(path string) error {
	directory, e := os.Open(path)
	if e != nil {
		return e
	}
	defer directory.Close()
	return directory.Sync()
}
func (a *StandCaptureArchive) read(hash string, expectedBytes int64) ([]byte, string, error) {
	if !domain.ValidFileSHA256(hash) || expectedBytes > standCaptureMaxBytes {
		return nil, "", fmt.Errorf("invalid capture artifact identity")
	}
	path := a.path(hash)
	info, e := os.Lstat(path)
	if e != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || info.Size() > standCaptureMaxBytes {
		return nil, "", fmt.Errorf("private capture artifact unavailable")
	}
	file, e := os.Open(path)
	if e != nil {
		return nil, "", e
	}
	defer file.Close()
	current, e := file.Stat()
	if e != nil || !os.SameFile(info, current) {
		return nil, "", fmt.Errorf("capture artifact changed")
	}
	compressed, e := io.ReadAll(io.LimitReader(file, standCaptureMaxBytes+1))
	if e != nil || len(compressed) > standCaptureMaxBytes {
		return nil, "", fmt.Errorf("capture compressed limit")
	}
	sum := sha256.Sum256(compressed)
	reader, e := gzip.NewReader(bytes.NewReader(compressed))
	if e != nil {
		return nil, "", e
	}
	defer reader.Close()
	raw, e := io.ReadAll(io.LimitReader(reader, standCaptureMaxBytes+1))
	if e != nil || len(raw) > standCaptureMaxBytes || domain.FileSHA256(raw) != hash || (expectedBytes > 0 && int64(len(raw)) != expectedBytes) {
		return nil, "", fmt.Errorf("capture artifact digest/length mismatch")
	}
	return raw, hex.EncodeToString(sum[:]), nil
}
func (a *StandCaptureArchive) LoadStandSeedModelInput(ctx context.Context, entry domain.StandSeedModelMember) (domain.CohortFrozenInput, error) {
	if e := ctx.Err(); e != nil {
		return domain.CohortFrozenInput{}, e
	}
	raw, digest, e := a.read(entry.Input.CanonicalSHA256, entry.Input.CanonicalBytes)
	if e != nil {
		return domain.CohortFrozenInput{}, e
	}
	if digest != entry.GzipSHA256 {
		return domain.CohortFrozenInput{}, fmt.Errorf("capture gzip digest mismatch")
	}
	return domain.CohortFrozenInput{Canonical: raw, Identity: entry.Input, Rows: entry.Rows, Resolution: entry.Resolution, Bounds: entry.Bounds, Watermark: entry.Watermark}, nil
}

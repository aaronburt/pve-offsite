package offsite

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aaronburt/pve-offsite/internal/backup"
	"github.com/aaronburt/pve-offsite/internal/config"
	"github.com/aaronburt/pve-offsite/internal/localrclone"
)

const (
	header = 32
	block  = 64<<10 + 16
)

type place struct {
	settings *config.Config
	stored   string
}

func newPlace(t *testing.T) *place {
	t.Helper()
	localrclone.Program(t)
	stored := t.TempDir()
	settings := &config.Config{StatePath: t.TempDir()}
	settings.Destination = config.Destination{Remote: "encrypted:home", RcloneConfig: localrclone.Config(t, stored, localrclone.Password)}
	settings.Limits = config.Limits{Upload: 1 << 30, UploadConcurrency: 4}
	return &place{settings, stored}
}

func (p *place) open(t *testing.T) *Store {
	t.Helper()
	store, err := Open(p.settings)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	return store
}

func (p *place) file(t *testing.T) string {
	t.Helper()
	files := localrclone.Files(t, p.stored)
	if len(files) != 1 {
		t.Fatalf("found the stored files %q", files)
	}
	return files[0]
}

func example(t *testing.T, seed uint64) *backup.Archive {
	t.Helper()
	content := make([]byte, 5<<20+123)
	source := rand.New(rand.NewPCG(seed, 0))
	for index := range content {
		content[index] = byte(source.Uint32())
	}
	path := filepath.Join(t.TempDir(), "vzdump-qemu-101-2026_12_22-02_00_00.vma.zst")
	if err := os.WriteFile(path, content, 0o600); err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(content)
	return &backup.Archive{Guest: 101, Path: path, Size: int64(len(content)), SHA256: hex.EncodeToString(digest[:]), Created: time.Unix(1798000000, 0)}
}

func upload(t *testing.T, store *Store, archive *backup.Archive) *Copy {
	t.Helper()
	record, err := store.Upload(t.Context(), archive)
	if err != nil {
		t.Fatal(err)
	}
	return record
}

func saved(t *testing.T, store *Store) *Copy {
	t.Helper()
	copies, err := store.Copies(101)
	if err != nil || len(copies) != 1 {
		t.Fatalf("found the records %v: %v", copies, err)
	}
	return copies[0]
}

func expect(t *testing.T, err error, text string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), text) {
		t.Errorf("got the error %v, want one containing %q", err, text)
	}
	if err != nil && (strings.Contains(err.Error(), localrclone.Password) || strings.Contains(err.Error(), localrclone.OtherPassword)) {
		t.Errorf("the error shows a password: %s", err)
	}
}

func TestUploadIsNotVerification(t *testing.T) {
	place := newPlace(t)
	store := place.open(t)
	archive := example(t, 1)
	upload(t, store, archive)
	record := saved(t, store)
	if record.Uploaded.IsZero() || !record.Verified.IsZero() || record.Damaged {
		t.Errorf("recorded %+v", record)
	}
	if record.Location != "encrypted:home/101/"+filepath.Base(archive.Path) || record.SHA256 != archive.SHA256 || record.Size != archive.Size || !record.Created.Equal(archive.Created) {
		t.Errorf("recorded %+v", record)
	}
	path := place.file(t)
	stored, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	original, err := os.ReadFile(archive.Path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(path, "vzdump") || strings.Contains(path, "101") || bytes.Contains(stored, original[:64]) {
		t.Errorf("%s is not encrypted", path)
	}
	if err := os.Remove(archive.Path); err != nil {
		t.Fatal(err)
	}
	if err := store.Verify(t.Context(), record); err != nil {
		t.Fatal(err)
	}
	if saved(t, store).Verified.IsZero() {
		t.Error("the verification was not recorded")
	}
}

func TestDownloadAfterUpload(t *testing.T) {
	place := newPlace(t)
	place.settings.FileIntegrity.DownloadAfterUpload = true
	store := place.open(t)
	archive := example(t, 1)
	upload(t, store, archive)
	if saved(t, store).Verified.IsZero() {
		t.Error("the upload was not verified")
	}

	archive = example(t, 2)
	archive.Path = rename(t, archive.Path, "02_00_00", "03_00_00")
	archive.SHA256 = strings.Repeat("0", 64)
	record, err := store.Upload(t.Context(), archive)
	expect(t, err, "is damaged")
	if record == nil || !record.Verified.IsZero() || !record.Damaged {
		t.Errorf("returned %+v", record)
	}
}

func rename(t *testing.T, path, old, new string) string {
	t.Helper()
	changed := strings.Replace(path, old, new, 1)
	if err := os.Rename(path, changed); err != nil {
		t.Fatal(err)
	}
	return changed
}

func TestVerifyFindsDamage(t *testing.T) {
	for name, test := range map[string]struct {
		damage func(t *testing.T, place *place, path string)
		want   string
	}{
		"flipped bit": {func(t *testing.T, _ *place, path string) {
			change(t, path, func(data []byte) []byte { data[len(data)/2] ^= 1; return data })
		}, "is damaged, or the encryption passwords changed"},
		"cut between blocks": {func(t *testing.T, _ *place, path string) {
			change(t, path, func(data []byte) []byte { return data[:header+10*block] })
		}, "is damaged: 655360 bytes with SHA-256"},
		"cut inside a block": {func(t *testing.T, _ *place, path string) {
			change(t, path, func(data []byte) []byte { return data[:header+10*block+100] })
		}, "is damaged, or the encryption passwords changed"},
		"emptied": {func(t *testing.T, _ *place, path string) {
			change(t, path, func([]byte) []byte { return nil })
		}, "is damaged, or the encryption passwords changed"},
		"deleted": {func(t *testing.T, _ *place, path string) {
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
		}, "is missing"},
		"replaced by another backup": {func(t *testing.T, place *place, path string) {
			other := newPlace(t)
			upload(t, other.open(t), example(t, 2))
			data, err := os.ReadFile(other.file(t))
			if err != nil {
				t.Fatal(err)
			}
			change(t, path, func([]byte) []byte { return data })
		}, "is damaged: 5243003 bytes with SHA-256"},
	} {
		t.Run(name, func(t *testing.T) {
			place := newPlace(t)
			store := place.open(t)
			record := upload(t, store, example(t, 1))
			if err := store.Verify(t.Context(), record); err != nil {
				t.Fatal(err)
			}
			test.damage(t, place, place.file(t))
			expect(t, store.Verify(t.Context(), record), test.want)
			if record := saved(t, store); !record.Damaged || !record.Verified.IsZero() {
				t.Errorf("recorded %+v", record)
			}
		})
	}
}

func change(t *testing.T, path string, edit func([]byte) []byte) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, edit(data), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestVerifyThatCannotRunChangesNothing(t *testing.T) {
	place := newPlace(t)
	store := place.open(t)
	record := upload(t, store, example(t, 1))
	if err := store.Verify(t.Context(), record); err != nil {
		t.Fatal(err)
	}
	before := *saved(t, store)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	expect(t, store.Verify(ctx, record), "could not be checked")
	if err := os.WriteFile(store.config, []byte("[encrypted]\ntype = crypt\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	expect(t, store.Verify(t.Context(), record), "could not be checked")
	if after := *saved(t, store); after != before {
		t.Errorf("recorded %+v, was %+v", after, before)
	}
}

func TestUploadNeverReplacesACopy(t *testing.T) {
	place := newPlace(t)
	store := place.open(t)
	upload(t, store, example(t, 1))
	before, err := os.ReadFile(place.file(t))
	if err != nil {
		t.Fatal(err)
	}
	record, err := store.Upload(t.Context(), example(t, 2))
	expect(t, err, "immutable file modified")
	if record != nil {
		t.Errorf("returned %+v", record)
	}
	after, err := os.ReadFile(place.file(t))
	if err != nil || !bytes.Equal(before, after) {
		t.Errorf("the stored copy changed: %v", err)
	}
}

func TestFailedUploadIsNotRecordedAsUploaded(t *testing.T) {
	place := newPlace(t)
	store := place.open(t)
	bin := t.TempDir()
	script := "#!/bin/sh\ncase \"$*\" in *cryptcheck*) echo '2026/12/22 02:00:00 ERROR : example: hashes differ' >&2; exit 1; esac\n"
	if err := os.WriteFile(filepath.Join(bin, "rclone"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	_, err := store.Upload(t.Context(), example(t, 1))
	expect(t, err, "the quick check after the upload failed: rclone cryptcheck failed: example: hashes differ")
	if copies, err := store.Copies(101); err != nil || len(copies) != 0 {
		t.Errorf("found the records %v: %v", copies, err)
	}

	place.settings.StatePath = filepath.Join(place.settings.StatePath, "absent\x00")
	_, err = place.open(t).Upload(t.Context(), example(t, 1))
	expect(t, err, "nothing was uploaded")
}

func TestCopiesAreNewestFirst(t *testing.T) {
	store := newPlace(t).open(t)
	now := time.Now()
	for name, age := range map[string]time.Duration{"old": 48 * time.Hour, "new": time.Hour, "middle": 24 * time.Hour} {
		if err := store.save(&Copy{Guest: 101, Name: name, Created: now.Add(-age), Uploaded: now}); err != nil {
			t.Fatal(err)
		}
	}
	for _, other := range []*Copy{{Guest: 102, Name: "other guest", Uploaded: now}, {Guest: 101, Name: "never uploaded", Created: now}} {
		if err := store.save(other); err != nil {
			t.Fatal(err)
		}
	}
	copies, err := store.Copies(101)
	if err != nil || len(copies) != 3 || copies[0].Name != "new" || copies[1].Name != "middle" || copies[2].Name != "old" {
		t.Errorf("found %v: %v", copies, err)
	}
	if err := os.WriteFile(filepath.Join(store.records, "broken.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = store.Copies(101)
	expect(t, err, "broken.json is damaged")
}

func TestCheck(t *testing.T) {
	place := newPlace(t)
	for range 2 {
		if err := place.open(t).Check(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	place.file(t)

	place.settings.Destination.RcloneConfig = localrclone.Config(t, place.stored, localrclone.OtherPassword)
	expect(t, place.open(t).Check(t.Context()), "holds files that its passwords can't open")

	blocked := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocked, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	place.settings.Destination.RcloneConfig = localrclone.Config(t, blocked, localrclone.Password)
	if err := place.open(t).Check(t.Context()); err == nil {
		t.Error("a storage that can't be written to passed")
	}
}

func TestRcloneIsIsolated(t *testing.T) {
	place := newPlace(t)
	t.Setenv("RCLONE_DRY_RUN", "true")
	t.Setenv("RCLONE_CRYPT_NO_DATA_ENCRYPTION", "true")
	store := place.open(t)
	details, err := os.Stat(store.config)
	if err != nil || details.Mode().Perm() != 0o600 || store.config == place.settings.Destination.RcloneConfig {
		t.Errorf("rclone uses %s: %v", store.config, err)
	}
	if err := store.Check(t.Context()); err != nil {
		t.Error(err)
	}
	stored, err := os.ReadFile(place.file(t))
	if err != nil || !bytes.HasPrefix(stored, []byte("RCLONE\x00\x00")) {
		t.Errorf("the test file is not encrypted: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Dir(store.config)); !os.IsNotExist(err) {
		t.Errorf("the private copy was left behind: %v", err)
	}
}

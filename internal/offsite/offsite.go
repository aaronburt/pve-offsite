package offsite

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/aaronburt/pve-offsite/internal/backup"
	"github.com/aaronburt/pve-offsite/internal/config"
)

const (
	markerName    = "pve-offsite-check"
	checkPatience = 5 * time.Minute
)

var undecryptable = regexp.MustCompile(`failed to authenticate decrypted block|truncated block header|not an encrypted file|too short to be encrypted`)

type Store struct {
	remote  string
	config  string
	records string
	options []string
	always  bool
}

type meter struct {
	hash.Hash
	size int64
}

func (m *meter) Write(data []byte) (int, error) {
	m.size += int64(len(data))
	return m.Hash.Write(data)
}

func Open(settings *config.Config) (*Store, error) {
	private, err := privateCopy(settings.Destination.RcloneConfig)
	if err != nil {
		return nil, err
	}
	options := []string{"--s3-upload-concurrency", strconv.Itoa(settings.Limits.UploadConcurrency)}
	if limit := settings.Limits.Upload; limit > 0 {
		options = append(options, "--bwlimit", fmt.Sprintf("%dB:off", limit))
	}
	return &Store{
		remote:  settings.Destination.Remote,
		config:  private,
		records: filepath.Join(settings.StatePath, "copies"),
		options: options,
		always:  settings.FileIntegrity.DownloadAfterUpload,
	}, nil
}

func (s *Store) Close() error {
	return os.RemoveAll(filepath.Dir(s.config))
}

func (s *Store) Check(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, checkPatience)
	defer cancel()
	name, _, _ := strings.Cut(s.remote, ":")
	root := name + ":"
	err := s.rclone(ctx, io.Discard, "lsf", "--crypt-strict-names", "--low-level-retries", "2", "--retries", "1", root)
	if err != nil && !errors.Is(err, errMissing) {
		return fmt.Errorf("%s can't be listed, or holds files that its passwords can't open: %w", root, err)
	}
	marker := filepath.Join(filepath.Dir(s.config), markerName)
	text := "pve-offsite wrote this test file at " + time.Now().UTC().Format(time.RFC3339Nano) + "\n"
	if err := os.WriteFile(marker, []byte(text), 0o600); err != nil {
		return err
	}
	if err := s.send(ctx, marker, root, "--ignore-times"); err != nil {
		return fmt.Errorf("a small test file can't be uploaded to %s: %w", root, err)
	}
	size, digest, err := s.download(ctx, root+markerName)
	if err != nil {
		return fmt.Errorf("a small test file can't be downloaded from %s: %w", root, err)
	}
	if expected := sha256.Sum256([]byte(text)); size != int64(len(text)) || digest != hex.EncodeToString(expected[:]) {
		return fmt.Errorf("a small test file came back from %s changed", root)
	}
	return nil
}

func (s *Store) Upload(ctx context.Context, archive *backup.Archive) (*Copy, error) {
	folder := s.remote
	if !strings.HasSuffix(folder, ":") {
		folder = strings.TrimRight(folder, "/") + "/"
	}
	folder += strconv.Itoa(archive.Guest)
	name := filepath.Base(archive.Path)
	record := &Copy{
		Guest:    archive.Guest,
		Name:     name,
		Location: folder + "/" + name,
		Size:     archive.Size,
		SHA256:   archive.SHA256,
		Created:  archive.Created.UTC(),
	}
	if err := s.save(record); err != nil {
		return nil, fmt.Errorf("the SHA-256 can't be saved, so nothing was uploaded: %w", err)
	}
	if err := s.send(ctx, archive.Path, folder, "--immutable"); err != nil {
		return nil, err
	}
	record.Uploaded = time.Now().UTC()
	if err := s.save(record); err != nil {
		return nil, fmt.Errorf("the upload finished, but can't be recorded: %w", err)
	}
	if s.always {
		return record, s.Verify(ctx, record)
	}
	return record, nil
}

func (s *Store) Verify(ctx context.Context, record *Copy) error {
	size, digest, err := s.download(ctx, record.Location)
	switch {
	case errors.Is(err, errMissing):
		err = fmt.Errorf("the offsite copy %s is missing", record.Location)
	case err != nil && undecryptable.MatchString(err.Error()):
		err = fmt.Errorf("the offsite copy %s is damaged, or the encryption passwords changed: %w", record.Location, err)
	case err != nil:
		return fmt.Errorf("the offsite copy %s could not be checked: %w", record.Location, err)
	case size != record.Size || digest != record.SHA256:
		err = fmt.Errorf("the offsite copy %s is damaged: %d bytes with SHA-256 %s, instead of %d bytes with %s", record.Location, size, digest, record.Size, record.SHA256)
	}
	record.Damaged = err != nil
	record.Verified = time.Time{}
	if err == nil {
		record.Verified = time.Now().UTC()
	}
	if saving := s.save(record); saving != nil {
		return errors.Join(err, fmt.Errorf("the result of the check can't be saved: %w", saving))
	}
	return err
}

func (s *Store) send(ctx context.Context, source, folder, existing string) error {
	if err := s.rclone(ctx, io.Discard, slices.Concat([]string{"copy", existing, source, folder}, s.options)...); err != nil {
		return err
	}
	if err := s.rclone(ctx, io.Discard, "cryptcheck", source, folder); err != nil {
		return fmt.Errorf("the quick check after the upload failed: %w", err)
	}
	return nil
}

func (s *Store) download(ctx context.Context, location string) (int64, string, error) {
	content := &meter{Hash: sha256.New()}
	err := s.rclone(ctx, content, "cat", location)
	return content.size, hex.EncodeToString(content.Sum(nil)), err
}

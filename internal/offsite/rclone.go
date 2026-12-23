package offsite

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"
)

const (
	memoryFolder = "/dev/shm"
	noFolder     = 3
	noFile       = 4
)

var (
	errMissing = errors.New("it is not there")
	failure    = regexp.MustCompile(`(?m)^\S+ \S+ (?:ERROR|CRITICAL) *: (.+)$`)
	summary    = regexp.MustCompile(`^(?:Attempt \S+ failed with \d+ errors and: |Can't retry)`)
)

func privateCopy(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	folder, err := os.MkdirTemp(memoryFolder, "pve-offsite-*")
	if err != nil {
		folder, err = os.MkdirTemp("", "pve-offsite-*")
	}
	if err != nil {
		return "", fmt.Errorf("there is no writable %s for a private copy of rclone.conf: %w", memoryFolder, err)
	}
	private := filepath.Join(folder, "rclone.conf")
	if err := os.WriteFile(private, data, 0o600); err != nil {
		return "", errors.Join(err, os.RemoveAll(folder))
	}
	return private, nil
}

func (s *Store) rclone(ctx context.Context, output io.Writer, args ...string) error {
	command := exec.CommandContext(ctx, "rclone", append([]string{"--config", s.config, "--log-level", "NOTICE", "--s3-no-check-bucket"}, args...)...)
	command.Env = slices.DeleteFunc(os.Environ(), func(entry string) bool { return strings.HasPrefix(entry, "RCLONE_") })
	command.Cancel = func() error { return command.Process.Signal(syscall.SIGTERM) }
	command.WaitDelay = time.Minute
	command.Stdout = output
	var log bytes.Buffer
	command.Stderr = &log
	err := command.Run()
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return fmt.Errorf("rclone was stopped: %w", ctx.Err())
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) && (exit.ExitCode() == noFolder || exit.ExitCode() == noFile) {
		return errMissing
	}
	return fmt.Errorf("rclone %s failed: %s", args[0], reason(log.String(), err))
}

func reason(log string, err error) string {
	found := failure.FindAllStringSubmatch(log, -1)
	for _, line := range slices.Backward(found) {
		if !summary.MatchString(line[1]) {
			return line[1]
		}
	}
	if len(found) > 0 {
		return summary.ReplaceAllString(found[len(found)-1][1], "")
	}
	return err.Error()
}

package localrclone

import (
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

const (
	Password      = "Sw7ttL0iLqJIKIAFGZp9OQeCgJ2Pn0_5B9Y"
	OtherPassword = "iUUxNwMeT19jp6bd4GjLIXUHBtUk-oOa6aQ"
)

func Program(t *testing.T) string {
	t.Helper()
	program, err := exec.LookPath("rclone")
	if err != nil && os.Getenv("CI") == "" {
		t.Skip("rclone is not installed")
	}
	if err != nil {
		t.Fatal(err)
	}
	return program
}

func Config(t *testing.T, folder, password string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "rclone.conf")
	text := fmt.Sprintf("[storage]\ntype = alias\nremote = %s\n\n[encrypted]\ntype = crypt\nremote = storage:backups\npassword = %s\npassword2 = %s\n", folder, password, OtherPassword)
	if err := os.WriteFile(path, []byte(text), 0o400); err != nil {
		t.Fatal(err)
	}
	return path
}

func Files(t *testing.T, folder string) []string {
	t.Helper()
	var files []string
	err := filepath.WalkDir(folder, func(path string, entry fs.DirEntry, err error) error {
		if err == nil && !entry.IsDir() {
			files = append(files, path)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

package setup

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aaronburt/pve-offsite/internal/config"
)

const fakeRclone = `#!/bin/sh
if [ "$1" = obscure ]; then
  cat > /dev/null
  echo AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
  exit
fi
[ -z "$FAKE_RCLONE_FAILS" ] || exit 1
name=$3
type=$4
while [ "$1" != --config ]; do shift; done
printf '[%s]\ntype = %s\naccess_key_id = key\nsecret_access_key = marker\n' "$name" "$type" > "$2"
`

var fingerprint = strings.TrimSuffix(strings.Repeat("AB:", 32), ":")

func run(t *testing.T, folder string, typed, hidden []string) (string, error) {
	t.Helper()
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "rclone"), []byte(fakeRclone), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	t.Setenv("TMPDIR", t.TempDir())
	var output strings.Builder
	err := Run(folder, Terminal{
		In:  strings.NewReader(strings.Join(typed, "\n") + "\n"),
		Out: &output,
		ReadHidden: func() (string, error) {
			if len(hidden) == 0 {
				return "", io.EOF
			}
			next := hidden[0]
			hidden = hidden[1:]
			return next, nil
		},
	})
	if strings.Contains(output.String(), "marker") {
		t.Errorf("the output shows a secret:\n%s", &output)
	}
	left, readErr := os.ReadDir(os.Getenv("TMPDIR"))
	if readErr != nil || len(left) != 0 {
		t.Errorf("drafts were left behind: %v %v", left, readErr)
	}
	return output.String(), err
}

func read(t *testing.T, parts ...string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(parts...))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func files(t *testing.T, folder string) string {
	t.Helper()
	var names []string
	err := filepath.WalkDir(folder, func(path string, entry os.DirEntry, err error) error {
		if err == nil && !entry.IsDir() {
			names = append(names, strings.TrimPrefix(path, folder+"/"))
			info, statErr := entry.Info()
			if statErr != nil || info.Mode().Perm() != 0o600 {
				t.Errorf("%s has mode %v", path, info.Mode())
			}
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return strings.Join(names, " ")
}

func TestSetupWritesAValidConfig(t *testing.T) {
	folder := t.TempDir()
	output, err := run(t, folder, []string{
		"http://192.0.2.10", "https://192.0.2.10:8006", "offsite@pve!backup", fingerprint,
		"", "offsite-dump", "", "Europe/London",
		"s3", "my-bucket/proxmox",
	}, []string{"marker with spaces", "marker-token", "https://example.com/marker", "Bearer marker"})
	if err != nil {
		t.Fatalf("%s\n%s", err, output)
	}
	want := `[proxmox]
url = "https://192.0.2.10:8006"
token_id = "offsite@pve!backup"
token_secret_file = "DIR/secrets/pve_token"
fingerprint = "` + fingerprint + `"

[backup]
storage = "offsite-dump"
schedule = "0 2 * * *"
timezone = "Europe/London"

[webhook]
url_file = "DIR/secrets/webhook_url"

[webhook.header_files]
Authorization = "DIR/secrets/webhook_authorization"

[destination]
remote = "encrypted:"
rclone_config = "DIR/rclone.conf"
`
	if got := strings.ReplaceAll(read(t, folder, "config.toml"), folder, "DIR"); got != want {
		t.Errorf("config.toml is\n%s", got)
	}
	if got := files(t, folder); got != "config.toml rclone.conf secrets/pve_token secrets/webhook_authorization secrets/webhook_url" {
		t.Errorf("wrote %s", got)
	}
	if got := read(t, folder, "secrets/pve_token"); got != "marker-token\n" {
		t.Errorf("token is %q", got)
	}
	if got := read(t, folder, "rclone.conf"); !strings.Contains(got, "remote = storage:my-bucket/proxmox\n") {
		t.Errorf("rclone.conf is\n%s", got)
	}
	for _, message := range []string{"must be an https address", "must hold only the token secret", "This one needs an answer", "Keep a copy of"} {
		if !strings.Contains(output, message) {
			t.Errorf("the output does not say %q:\n%s", message, output)
		}
	}
	placed := strings.Replace(read(t, folder, "config.toml"), "[webhook]", "path = \""+folder+"\"\n[webhook]", 1)
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte(placed+"[state]\npath = \""+folder+"\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := config.Load(path); err != nil {
		t.Error(err)
	}
}

func TestSetupKeepsAnExistingRcloneConfig(t *testing.T) {
	folder := t.TempDir()
	existing := read(t, "../config/testdata/rclone.conf")
	for name, text := range map[string]string{"rclone.conf": existing, "config.toml": "old"} {
		if err := os.WriteFile(filepath.Join(folder, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	output, err := run(t, folder, []string{
		"yes", "https://192.0.2.10:8006", "offsite@pve!backup", "", "offsite-dump", "", "", "s3:", "",
	}, []string{"marker", ""})
	if err != nil {
		t.Fatalf("%s\n%s", err, output)
	}
	if read(t, folder, "rclone.conf") != existing {
		t.Error("rclone.conf changed")
	}
	if got := read(t, folder, "config.toml"); !strings.Contains(got, `remote = "encrypted:"`) || strings.Contains(got, "webhook") || strings.Contains(got, "fingerprint") {
		t.Errorf("config.toml is\n%s", got)
	}
	if !strings.Contains(output, "[s3] is not encrypted") {
		t.Errorf("the output does not explain why s3: was refused:\n%s", output)
	}
}

func TestSetupChangesNothingUnlessFinished(t *testing.T) {
	answers := []string{"https://192.0.2.10:8006", "offsite@pve!backup", "", "offsite-dump", "", ""}
	for name, test := range map[string]struct {
		existing string
		typed    []string
		fails    string
		want     string
	}{
		"kept":           {"config.toml", []string{""}, "", "nothing was saved"},
		"secret kept":    {"secrets/pve_token", []string{"no"}, "", "nothing was saved"},
		"stopped":        {"config.toml", append([]string{"yes"}, answers[:3]...), "", "nothing was saved"},
		"rclone fails":   {"config.toml", append(append([]string{"yes"}, answers...), "s3", "no"), "yes", "nothing was saved"},
		"stopped at end": {"config.toml", append(append([]string{"yes"}, answers...), "s3"), "", "nothing was saved"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("FAKE_RCLONE_FAILS", test.fails)
			folder := t.TempDir()
			path := filepath.Join(folder, test.existing)
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte("old"), 0o600); err != nil {
				t.Fatal(err)
			}
			output, err := run(t, folder, test.typed, []string{"marker"})
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Errorf("got %v, want %q\n%s", err, test.want, output)
			}
			if files(t, folder) != test.existing || read(t, path) != "old" {
				t.Errorf("the folder now holds %s", files(t, folder))
			}
		})
	}
}

func TestSetupAddsOnlyTheRcloneConfig(t *testing.T) {
	folder := t.TempDir()
	path := filepath.Join(folder, "config.toml")
	if err := os.WriteFile(path, []byte("edited by hand"), 0o600); err != nil {
		t.Fatal(err)
	}
	if output, err := run(t, folder, []string{"no", "s3", "bucket"}, nil); err != nil {
		t.Fatalf("%s\n%s", err, output)
	}
	if files(t, folder) != "config.toml rclone.conf" || read(t, path) != "edited by hand" {
		t.Errorf("the folder holds %s and config.toml is %q", files(t, folder), read(t, path))
	}
	_, err := run(t, folder, []string{"no"}, nil)
	if err == nil || !strings.Contains(err.Error(), "nothing was changed") {
		t.Errorf("got %v", err)
	}
}

func TestSetupNeedsAWritableFolder(t *testing.T) {
	_, err := run(t, filepath.Join(t.TempDir(), "absent"), nil, nil)
	if err == nil || !strings.Contains(err.Error(), "can't be written to") {
		t.Errorf("got %v", err)
	}
}

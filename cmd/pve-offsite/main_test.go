package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func example(t *testing.T) (string, string) {
	t.Helper()
	data, err := os.ReadFile("../../examples/config.toml")
	if err != nil {
		t.Fatal(err)
	}
	rclone, err := filepath.Abs("../../internal/config/testdata/rclone.conf")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	token := filepath.Join(dir, "pve_token")
	if err := os.WriteFile(token, []byte("marker"), 0o600); err != nil {
		t.Fatal(err)
	}
	text := strings.Replace(string(data), "/config/secrets/pve_token", token, 1)
	text = strings.Replace(text, "[destination]", "path = \""+dir+"\"\n\n[destination]\nrclone_config = \""+rclone+"\"", 1)
	text += "\n[state]\npath = \"" + dir + "\"\n"
	return filepath.Join(dir, "config.toml"), text
}

func TestRun(t *testing.T) {
	path, text := example(t)
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	broken := path + ".broken"
	if err := os.WriteFile(broken, []byte(strings.Replace(text, "offsite-dump", "a b", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	stdin := os.Stdin
	t.Cleanup(func() { os.Stdin = stdin })
	var err error
	if os.Stdin, err = os.Open(os.DevNull); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		args           []string
		code           int
		stdout, stderr string
	}{
		{nil, 0, "pve-offsite dev\n", ""},
		{[]string{"check-config", "--config", path}, 0, path + " and its rclone.conf are valid.", ""},
		{[]string{"check-config", "--config", broken}, 1, "", "Problems found in " + broken + ": 1\n- line 8: backup.storage"},
		{[]string{"check-config", "--config", path + ".absent"}, 1, "", "the config file can't be read"},
		{[]string{"check-config", "--help"}, 0, "", "Usage:"},
		{[]string{"check-config", "--other"}, 2, "", "Usage:"},
		{[]string{"check-config", path}, 2, "", "Usage:"},
		{[]string{"backup"}, 2, "", "Usage:"},
		{[]string{"print-config"}, 0, "[proxmox]\nurl = ", ""},
		{[]string{"print-config", "extra"}, 2, "", "Usage:"},
		{[]string{"setup"}, 2, "", "add -it after docker run"},
		{[]string{"setup", "extra"}, 2, "", "Usage:"},
	} {
		var stdout, stderr strings.Builder
		code := run(test.args, &stdout, &stderr)
		if code != test.code || !strings.Contains(stdout.String(), test.stdout) || !strings.Contains(stderr.String(), test.stderr) {
			t.Errorf("%q returned %d\nstdout: %s\nstderr: %s", test.args, code, &stdout, &stderr)
		}
		if (stdout.Len() == 0) != (test.stdout == "") || (stderr.Len() == 0) != (test.stderr == "") {
			t.Errorf("%q used the wrong output\nstdout: %s\nstderr: %s", test.args, &stdout, &stderr)
		}
	}
}

func TestDocsShowTheExample(t *testing.T) {
	docs, err := os.ReadFile("../../docs/configuration.md")
	if err != nil {
		t.Fatal(err)
	}
	config, err := os.ReadFile("../../examples/config.toml")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(docs), "```toml\n"+string(config)+"```") {
		t.Error("docs/configuration.md does not contain examples/config.toml word for word")
	}
}

package main

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aaronburt/pve-offsite/internal/config"
	"github.com/aaronburt/pve-offsite/internal/fakeproxmox"
	"github.com/aaronburt/pve-offsite/internal/localrclone"
)

func storeLocally(t *testing.T) string {
	t.Helper()
	program := localrclone.Program(t)
	stored, bin := t.TempDir(), t.TempDir()
	script := fmt.Sprintf("#!/bin/sh\nexec '%s' \"$@\" --config '%s'\n", program, localrclone.Config(t, stored, localrclone.Password))
	if err := os.WriteFile(filepath.Join(bin, "rclone"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	return stored
}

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
	stored := storeLocally(t)
	path, text := example(t)
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	server := fakeproxmox.New(t)
	server.PollsLeft = 0
	digest := sha256.Sum256(server.Certificate().Raw)
	live := path + ".live"
	reachable := strings.NewReplacer(
		"https://192.0.2.10:8006", server.URL,
		"00:11:22:33:44:55:66:77:88:99:AA:BB:CC:DD:EE:FF:00:11:22:33:44:55:66:77:88:99:AA:BB:CC:DD:EE:FF", strings.ReplaceAll(fmt.Sprintf("% X", digest), " ", ":"),
		"path = \""+filepath.Dir(path)+"\"\n\n[destination]", "path = \""+server.Folder+"\"\n\n[destination]",
	).Replace(text)
	if err := os.WriteFile(live, []byte(reachable), 0o600); err != nil {
		t.Fatal(err)
	}
	always := path + ".always"
	if err := os.WriteFile(always, []byte(reachable+"\n[file_integrity]\ndownload_after_upload = true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	wrong := path + ".wrong"
	if err := os.WriteFile(wrong, []byte(strings.Replace(text, "192.0.2.10:8006", "127.0.0.1:1", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	answer := http.StatusOK
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(answer) }))
	defer receiver.Close()
	t.Setenv("TEST_WEBHOOK", receiver.URL)
	reporting := path + ".reporting"
	if err := os.WriteFile(reporting, []byte(reachable+"\n[webhook]\nurl = \"${TEST_WEBHOOK}\"\n"), 0o600); err != nil {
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
		{[]string{"check-config", "--offline", "--config", path}, 0, path + " and its rclone.conf are valid.", ""},
		{[]string{"check-config", "--config", live}, 0, "Proxmox is ready. Guests to back up on node pve: 3\nThe offsite storage is ready.", ""},
		{[]string{"check-config", "--config", reporting}, 0, "The webhook accepted a test report.", ""},
		{[]string{"run", "101"}, 2, "", "Usage:"},
		{[]string{"run", "--config", broken}, 1, "", "Problems found in " + broken},
		{[]string{"check-config", "--config", wrong}, 1, "are valid.", "Problems found in Proxmox: 1\n- Proxmox can't be reached"},
		{[]string{"check-config", "--config", broken}, 1, "", "Problems found in " + broken + ": 1\n- line 8: backup.storage"},
		{[]string{"check-config", "--config", path + ".absent"}, 1, "", "the config file can't be read"},
		{[]string{"check-config", "--help"}, 0, "", "Usage:"},
		{[]string{"check-config", "--other"}, 2, "", "Usage:"},
		{[]string{"check-config", path}, 2, "", "Usage:"},
		{[]string{"backup"}, 2, "", "Usage:"},
		{[]string{"backup", "all"}, 2, "", "Usage:"},
		{[]string{"backup", "--offline", "101"}, 2, "", "Usage:"},
		{[]string{"backup", "--config", broken, "101"}, 1, "", "Problems found in " + broken},
		{[]string{"backup", "--config", wrong, "101"}, 1, "", "Problems found in Proxmox: 1"},
		{[]string{"verify"}, 2, "", "Usage:"},
		{[]string{"verify", "--config", live, "101"}, 1, "", "Guest 101: nothing to verify: no upload is recorded"},
		{[]string{"backup", "--config", live, "101"}, 0, "Guest 101: uploaded, not verified yet: encrypted:101/vzdump-qemu-101-", ""},
		{[]string{"backup", "--config", always, "102"}, 0, "Guest 102: verified by a full download: encrypted:102/vzdump-lxc-102-", ""},
		{[]string{"verify", "--config", live, "101", "102"}, 0, "Guest 101: verified by a full download: encrypted:101/vzdump-qemu-101-", ""},
		{[]string{"backup", "--config", live, "103", "999"}, 1, "Guest 103: backing up", "Guest 103: no checked backup: skipped"},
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
	var checked strings.Builder
	answer = http.StatusForbidden
	if code := run([]string{"check-config", "--config", reporting}, io.Discard, &checked); code != 1 || !strings.Contains(checked.String(), "Problems found in the webhook: 1\n- the webhook answered 403 Forbidden") {
		t.Errorf("returned %d\nstderr: %s", code, &checked)
	}
	for _, file := range localrclone.Files(t, stored) {
		if err := os.Truncate(file, 100); err != nil {
			t.Fatal(err)
		}
	}
	var stdout, stderr strings.Builder
	if code := run([]string{"verify", "--config", live, "101"}, &stdout, &stderr); code != 1 || !strings.Contains(stderr.String(), "Guest 101: not verified: the offsite copy") {
		t.Errorf("returned %d\nstdout: %s\nstderr: %s", code, &stdout, &stderr)
	}
	if err := os.RemoveAll(stored); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stored, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, command := range [][]string{{"check-config", "--config", live}, {"backup", "--config", live, "101"}} {
		stdout.Reset()
		stderr.Reset()
		if code := run(command, &stdout, &stderr); code != 1 || !strings.Contains(stderr.String(), "Problems found in the offsite storage: 1") || strings.Contains(stdout.String(), "backing up") {
			t.Errorf("%q returned %d\nstdout: %s\nstderr: %s", command, code, &stdout, &stderr)
		}
	}
}

func TestRunStopsWhenAsked(t *testing.T) {
	path, text := example(t)
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	storeLocally(t)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	loaded, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	var stdout strings.Builder
	if code := runService(ctx, loaded, nil, &stdout, io.Discard); code != 0 || !strings.Contains(stdout.String(), "there is no [webhook] section") {
		t.Errorf("returned %d\n%s", code, &stdout)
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

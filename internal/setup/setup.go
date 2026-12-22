package setup

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/aaronburt/pve-offsite/internal/config"
)

const (
	configName        = "config.toml"
	rcloneName        = "rclone.conf"
	tokenName         = "secrets/pve_token"
	webhookName       = "secrets/webhook_url"
	authorizationName = "secrets/webhook_authorization"
)

type wizard struct {
	Terminal
	folder  string
	drafts  string
	written []string
}

func Run(folder string, terminal Terminal) error {
	if err := config.Check("state", map[string]any{"path": folder}); err != nil {
		return fmt.Errorf("the folder %s %w\nMount a folder there that user %d can write to", folder, err, os.Getuid())
	}
	drafts, err := os.MkdirTemp("", "setup-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(drafts)
	if err := os.Mkdir(filepath.Join(drafts, "secrets"), 0o700); err != nil {
		return err
	}
	w := &wizard{Terminal: terminal, folder: folder, drafts: drafts}
	w.say("This writes the config files. Nothing is saved until every question is answered.")
	w.say("Press Enter to accept a default shown in [brackets]. Press Ctrl-C to stop.")
	keep, err := w.keepExisting()
	if err != nil {
		return err
	}
	if keep && exists(w.path(rcloneName)) {
		return errors.New("kept the existing files, so nothing was changed")
	}
	if keep {
		w.say("Keeping them. Only %s is still needed.", rcloneName)
		_, err = w.askDestination()
	} else {
		err = w.askEverything()
	}
	if err != nil {
		return err
	}
	return w.save()
}

func (w *wizard) keepExisting() (bool, error) {
	var found []string
	for _, name := range []string{configName, tokenName, webhookName, authorizationName} {
		if exists(w.path(name)) {
			found = append(found, name)
		}
	}
	if len(found) == 0 {
		return false, nil
	}
	w.say("\nAlready there: %s.", strings.Join(found, ", "))
	replace, err := w.confirm("Replace with new answers?")
	return !replace, err
}

func (w *wizard) askEverything() error {
	var text strings.Builder
	for _, part := range []func() (string, error){w.askProxmox, w.askBackup, w.askWebhook, w.askDestination} {
		table, err := part()
		if err != nil {
			return err
		}
		text.WriteString(table)
	}
	w.written = append(w.written, configName)
	return os.WriteFile(filepath.Join(w.drafts, configName), []byte(strings.TrimPrefix(text.String(), "\n")), 0o600)
}

func (w *wizard) askProxmox() (string, error) {
	w.say("\nProxmox")
	address, err := w.ask(question{prompt: "Address, such as https://192.0.2.10:8006", check: setting("proxmox", "url")})
	if err != nil {
		return "", err
	}
	tokenID, err := w.ask(question{prompt: "API token ID, such as offsite@pve!backup", check: setting("proxmox", "token_id")})
	if err != nil {
		return "", err
	}
	_, err = w.askSecret(question{prompt: "API token secret (hidden as you type)"}, tokenName, func(path string) error {
		return config.Check("proxmox", map[string]any{"token_secret_file": path})
	})
	if err != nil {
		return "", err
	}
	w.say("The certificate fingerprint is in Proxmox under the node's System > Certificates.")
	fingerprint, err := w.ask(question{
		prompt:   "SHA-256 fingerprint, or Enter if the certificate is publicly trusted",
		optional: true,
		check:    setting("proxmox", "fingerprint"),
	})
	if err != nil {
		return "", err
	}
	return table("proxmox", "url", address, "token_id", tokenID, "token_secret_file", w.path(tokenName), "fingerprint", fingerprint), nil
}

func (w *wizard) askBackup() (string, error) {
	w.say("\nBackups")
	storage, err := w.ask(question{prompt: "Proxmox storage used only for these backups, such as offsite-dump", check: setting("backup", "storage")})
	if err != nil {
		return "", err
	}
	schedule, err := w.ask(question{prompt: "When to back up every guest, as a cron line", fallback: "0 2 * * *", check: setting("backup", "schedule")})
	if err != nil {
		return "", err
	}
	timezone, err := w.ask(question{prompt: "Time zone, such as Europe/London", fallback: "UTC", check: setting("backup", "timezone")})
	if err != nil {
		return "", err
	}
	return table("backup", "storage", storage, "schedule", schedule, "timezone", timezone), nil
}

func (w *wizard) askWebhook() (string, error) {
	w.say("\nReports")
	w.say("Without a webhook, nothing tells you if backups fail or stop.")
	used, err := w.askSecret(question{prompt: "Webhook address, or Enter for none (hidden as you type)", optional: true}, webhookName, func(path string) error {
		return config.Check("webhook", map[string]any{"url_file": path})
	})
	if err != nil || !used {
		return "", err
	}
	authorized, err := w.askSecret(question{
		prompt:   "Authorization header to send, such as Bearer abc123, or Enter for none (hidden as you type)",
		optional: true,
	}, authorizationName, func(path string) error {
		return config.Check("webhook", map[string]any{"header_files": map[string]any{"Authorization": path}})
	})
	if err != nil {
		return "", err
	}
	text := table("webhook", "url_file", w.path(webhookName))
	if authorized {
		text += table("webhook.header_files", "Authorization", w.path(authorizationName))
	}
	return text, nil
}

func (w *wizard) askSecret(q question, name string, check func(string) error) (bool, error) {
	q.hidden = true
	q.check = func(answer string) error {
		if err := os.WriteFile(filepath.Join(w.drafts, name), []byte(answer+"\n"), 0o600); err != nil {
			return err
		}
		return check(filepath.Join(w.drafts, name))
	}
	answer, err := w.ask(q)
	if err != nil || answer == "" {
		return false, err
	}
	w.written = append(w.written, name)
	return true, nil
}

func (w *wizard) path(name string) string {
	return filepath.Join(w.folder, name)
}

func (w *wizard) save() error {
	if err := os.MkdirAll(w.path("secrets"), 0o700); err != nil {
		return err
	}
	w.say("")
	for _, name := range w.written {
		data, err := os.ReadFile(filepath.Join(w.drafts, name))
		if err != nil {
			return err
		}
		if name == rcloneName && exists(w.path(name)) {
			return fmt.Errorf("%s appeared during setup and was left alone; run setup again to use it", w.path(name))
		}
		partial := w.path(name) + ".partial"
		if err := os.WriteFile(partial, data, 0o600); err != nil {
			return err
		}
		if err := os.Rename(partial, w.path(name)); err != nil {
			return err
		}
		w.say("Saved %s", w.path(name))
	}
	w.say("\nKeep a copy of %s somewhere else. Without it, the offsite backups can't be read.\n", w.path(rcloneName))
	return nil
}

func setting(table, key string) func(string) error {
	return func(answer string) error {
		return config.Check(table, map[string]any{key: answer})
	}
}

func table(name string, settings ...string) string {
	text := fmt.Sprintf("\n[%s]\n", name)
	for i := 0; i < len(settings); i += 2 {
		if settings[i+1] != "" {
			text += fmt.Sprintf("%s = %q\n", settings[i], settings[i+1])
		}
	}
	return text
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

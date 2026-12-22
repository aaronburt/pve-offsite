package setup

import (
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/aaronburt/pve-offsite/internal/config"
)

const (
	storageRemote   = "storage"
	encryptedRemote = "encrypted"
)

var (
	location = regexp.MustCompile(`^[\p{L}\p{N}]([\p{L}\p{N}._/ -]*[\p{L}\p{N}])?$`)
	presets  = map[string][]string{
		"s3": {
			"config_fs_advanced=false", "env_auth=false", "location_constraint=", "acl=",
			"server_side_encryption=", "sse_kms_key_id=", "bucket_object_lock_enabled=false",
		},
		"drive": {
			"config_fs_advanced=false", "scope=drive.file", "service_account_file=",
			"config_is_local=false", "config_change_team_drive=false",
		},
	}
)

func (w *wizard) askDestination() (string, error) {
	w.say("\nOffsite storage")
	remote := encryptedRemote + ":"
	var err error
	if exists(w.path(rcloneName)) {
		remote, err = w.chooseRemote()
	} else {
		err = w.createRemotes()
	}
	return table("destination", "remote", remote, "rclone_config", w.path(rcloneName)), err
}

func (w *wizard) chooseRemote() (string, error) {
	path := w.path(rcloneName)
	w.say("Using the existing %s, because replacing it could lock you out of your backups.", path)
	names, err := config.EncryptedRemotes(path)
	if err != nil {
		return "", fmt.Errorf("%s %w", path, err)
	}
	if len(names) == 0 {
		return "", fmt.Errorf("%s has no encrypted remote; add one with rclone, or move the file away and run setup again", path)
	}
	return w.ask(question{prompt: "Encrypted remote to use", fallback: names[0] + ":", check: func(answer string) error {
		return checkRemote(answer, path)
	}})
}

func (w *wizard) createRemotes() error {
	for {
		problem := w.createRemotesOnce()
		if problem == nil || errors.Is(problem, errStopped) {
			return problem
		}
		w.say("\nThe storage isn't ready:\n%s", problem)
		again, err := w.confirm("Answer the storage questions again?")
		if err != nil {
			return err
		}
		if !again {
			return errStopped
		}
	}
}

func (w *wizard) createRemotesOnce() error {
	path := filepath.Join(w.drafts, rcloneName)
	if err := os.RemoveAll(path); err != nil {
		return err
	}
	kind, err := w.ask(question{prompt: "Type of storage, s3 or drive (Google Drive)", check: oneOf("s3", "drive")})
	if err != nil {
		return err
	}
	where := question{prompt: "Existing bucket, with an optional folder, such as my-bucket/proxmox"}
	if kind == "drive" {
		where = question{prompt: "Google Drive folder for the backups", fallback: "proxmox-backups"}
		w.say("You need your own Google client ID: https://rclone.org/drive/#making-your-own-client-id")
		w.say("You also need rclone on a computer with a web browser, to sign in.")
	}
	where.check = func(answer string) error {
		if !location.MatchString(answer) {
			return errors.New("must be made of letters, digits, spaces and . _ - / characters")
		}
		return nil
	}
	w.say("The next questions come from rclone.\n")
	create := append([]string{"config", "create", storageRemote, kind, "--all", "--no-output", "--config", path}, presets[kind]...)
	rclone := exec.Command("rclone", create...)
	rclone.Stdin, rclone.Stdout, rclone.Stderr = os.Stdin, w.Out, w.Out
	if err := rclone.Run(); err != nil {
		return fmt.Errorf("rclone stopped: %w", err)
	}
	folder, err := w.ask(where)
	if err != nil {
		return err
	}
	if err := w.addEncryption(path, folder); err != nil {
		return err
	}
	if err := checkRemote(encryptedRemote+":", path); err != nil {
		return err
	}
	w.written = append(w.written, rcloneName)
	return nil
}

func (w *wizard) addEncryption(path, folder string) error {
	password, err := obscuredPassword()
	if err != nil {
		return err
	}
	salt, err := obscuredPassword()
	if err != nil {
		return err
	}
	file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(file, "\n[%s]\ntype = crypt\nremote = %s:%s\npassword = %s\npassword2 = %s\n", encryptedRemote, storageRemote, folder, password, salt)
	return errors.Join(err, file.Close())
}

func obscuredPassword() (string, error) {
	rclone := exec.Command("rclone", "obscure", "-")
	rclone.Stdin = strings.NewReader(rand.Text())
	output, err := rclone.Output()
	if err != nil {
		return "", fmt.Errorf("rclone could not prepare a password: %w", err)
	}
	return strings.TrimSpace(string(output)), nil
}

func checkRemote(remote, path string) error {
	return config.Check("destination", map[string]any{"remote": remote, "rclone_config": path})
}

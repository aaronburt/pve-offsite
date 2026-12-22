package config

import (
	"bytes"
	"crypto/aes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/unknwon/goconfig"
)

type remotes struct {
	file *goconfig.ConfigFile
}

func loadRemotes(path string) (remotes, error) {
	data, err := readFile(path)
	if err != nil {
		return remotes{}, err
	}
	if bytes.Contains(data, []byte("RCLONE_ENCRYPT_V")) {
		return remotes{}, errors.New("points to an rclone.conf that is locked with its own password, which is not supported")
	}
	file, err := goconfig.LoadFromReader(bytes.NewReader(data))
	if err != nil {
		return remotes{}, errors.New("points to a file that is not a valid rclone.conf")
	}
	return remotes{file}, nil
}

func (r remotes) has(name string) bool {
	return slices.Contains(r.file.GetSectionList(), name)
}

func (r remotes) check(name string) []string {
	encrypted := remote{remotes: r, name: name}
	if encrypted.value("type") != "crypt" {
		encrypted.reject("is not encrypted; the destination must be a remote with type = crypt")
		return encrypted.problems
	}
	encrypted.checkPassword("password")
	encrypted.checkPassword("password2")
	if encrypted.flag("no_data_encryption") {
		encrypted.reject("has no_data_encryption on, so backups would not be encrypted")
	}
	if mode := encrypted.value("filename_encryption"); mode != "" && mode != "standard" {
		encrypted.reject("must use filename_encryption = standard, so file names are encrypted")
	}
	base, path, found := strings.Cut(encrypted.value("remote"), ":")
	if !found || !r.has(base) {
		encrypted.reject("has a remote setting that does not name another remote in rclone.conf")
		return encrypted.problems
	}
	storage := remote{remotes: r, name: base}
	switch storage.value("type") {
	case "s3":
		if strings.Trim(path, "/") == "" {
			encrypted.reject("has a remote setting with no bucket name after the colon")
		}
		storage.checkS3()
	case "drive":
		storage.checkDrive()
	default:
		storage.reject("must have type = s3 or type = drive")
	}
	return append(encrypted.problems, storage.problems...)
}

type remote struct {
	remotes
	name     string
	problems []string
}

func (r *remote) value(key string) string {
	value, err := r.file.GetValue(r.name, key)
	if err != nil {
		return ""
	}
	return value
}

func (r *remote) reject(text string) {
	r.problems = append(r.problems, fmt.Sprintf("[%s] %s", r.name, text))
}

func (r *remote) flag(key string) bool {
	text := r.value(key)
	if text == "" {
		return false
	}
	flag, err := strconv.ParseBool(text)
	if err != nil {
		r.reject(key + " must be true or false")
	}
	return flag
}

func (r *remote) checkPassword(key string) {
	text := r.value(key)
	if text == "" {
		r.reject(key + " is missing")
		return
	}
	hidden, err := base64.RawURLEncoding.DecodeString(text)
	if err != nil || len(hidden) <= aes.BlockSize {
		r.reject(key + " is not in rclone's obscured form; set it with rclone config")
	}
}

func (r *remote) checkS3() {
	if slices.Contains([]string{"GLACIER", "DEEP_ARCHIVE"}, strings.ToUpper(r.value("storage_class"))) {
		r.reject("uses an archive storage_class, which can't be downloaded for checking straight away")
	}
	if !r.flag("env_auth") && (r.value("access_key_id") == "" || r.value("secret_access_key") == "") {
		r.reject("needs access_key_id and secret_access_key, or env_auth = true")
	}
}

func (r *remote) checkDrive() {
	if r.value("service_account_credentials") != "" {
		return
	}
	if path := r.value("service_account_file"); path != "" {
		if _, err := readFile(path); err != nil {
			r.reject("service_account_file " + err.Error())
		}
		return
	}
	if r.value("client_id") == "" || r.value("client_secret") == "" {
		r.reject("needs its own client_id and client_secret, because rclone's shared one is being retired")
	}
	var token struct {
		RefreshToken string `json:"refresh_token"`
	}
	if json.Unmarshal([]byte(r.value("token")), &token) != nil || token.RefreshToken == "" {
		r.reject("has no lasting Google sign-in; run rclone config reconnect for this remote")
	}
}

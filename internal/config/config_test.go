package config

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"math/big"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

const fullConfig = `[proxmox]
url = "https://192.0.2.10:8006"
node = "pve"
token_id = "offsite@pve!backup"
token_secret_file = "DIR/token"
fingerprint = "FINGERPRINT"

[backup]
storage = "offsite-dump"
path = "DIR/backups"
schedule = "30 1 * * *"
timezone = "Europe/London"
guests = [101, 105]
exclude = [102]
allow_suspend = false

[destination]
remote = "encrypted:"
rclone_config = "DIR/rclone.conf"

[retention]
keep_local = 2
keep_last = 5
keep_daily = 7
keep_weekly = 4
keep_monthly = 6
prune_offsite = false

[file_integrity]
download_after_upload = true
full_download_schedule = "0 4 * * 0"
max_per_run = "50GiB"
max_age = "14d"

[limits]
upload = "20M"
upload_concurrency = 8

[webhook]
url_file = "DIR/webhook"
heartbeat = "30m"

[webhook.headers]
Authorization = "Bearer ${TEST_WEBHOOK_TOKEN}"

[webhook.header_files]
X-Api-Key = "DIR/api_key"

[state]
path = "DIR/state"

[log]
level = "debug"

[[guest]]
id = 105
schedule = "0 3 * * 0"
keep_last = 14
allow_suspend = true
`

const minimalConfig = `[proxmox]
url = "https://192.0.2.10:8006"
token_id = "offsite@pve!backup"
token_secret_file = "DIR/token"

[backup]
storage = "offsite-dump"
path = "DIR/backups"

[destination]
remote = "encrypted:"
rclone_config = "DIR/rclone.conf"

[state]
path = "DIR/state"
`

const driveRemote = `[s3]
type = drive
client_id = example.apps.googleusercontent.com
client_secret = marker-drive-secret
scope = drive.file
token = {"access_token":"marker-access","refresh_token":"marker-refresh"}
`

var (
	hexDigest = strings.TrimSuffix(strings.Repeat("AB:", 32), ":")
	markers   = []string{"marker", "EXAMPLEKEY", "Sw7ttL0iLqJIKIAFGZp9OQeCgJ2Pn0", "iUUxNwMeT19jp6bd4GjLIXUHBtUk"}
)

type edit struct {
	old, new string
}

func write(t *testing.T, path, text string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func setUp(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for _, name := range []string{"backups", "state"} {
		if err := os.Mkdir(filepath.Join(dir, name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	rclone, err := os.ReadFile("testdata/rclone.conf")
	if err != nil {
		t.Fatal(err)
	}
	write(t, dir+"/rclone.conf", string(rclone))
	write(t, dir+"/token", "marker-token\n")
	write(t, dir+"/webhook", "https://example.com/hook/marker-hook\n")
	write(t, dir+"/api_key", "marker-key\n")
	write(t, dir+"/empty", "\n")
	write(t, dir+"/two_lines", "marker-first\nmarker-second\n")
	t.Setenv("TEST_WEBHOOK_TOKEN", "marker-bearer")
	t.Setenv("TEST_TOKEN", "marker-env")
	t.Setenv("TEST_EMPTY", "")
	return dir
}

func load(t *testing.T, dir, text string) (*Config, error) {
	t.Helper()
	text = strings.NewReplacer("DIR", dir, "FINGERPRINT", hexDigest).Replace(text)
	write(t, dir+"/config.toml", text)
	return Load(dir + "/config.toml")
}

func apply(t *testing.T, text string, change edit) string {
	t.Helper()
	if strings.Count(text, change.old) != 1 {
		t.Fatalf("%q must appear once, found %d", change.old, strings.Count(text, change.old))
	}
	return strings.Replace(text, change.old, change.new, 1)
}

func expect(t *testing.T, err error, want ...string) {
	t.Helper()
	var problems Problems
	if !errors.As(err, &problems) {
		t.Fatalf("got %v, want problems %q", err, want)
	}
	if len(problems) != len(want) {
		t.Fatalf("got %d problems, want %d:\n%s", len(problems), len(want), err)
	}
	for i := range want {
		if !strings.Contains(problems[i], want[i]) {
			t.Errorf("problem %d is %q, want it to contain %q", i+1, problems[i], want[i])
		}
	}
	for _, marker := range markers {
		if strings.Contains(err.Error(), marker) {
			t.Errorf("the message shows %q:\n%s", marker, err)
		}
	}
}

func TestFullConfig(t *testing.T) {
	config, err := load(t, setUp(t), fullConfig)
	if err != nil {
		t.Fatal(err)
	}
	keep := Keep{Last: 5, Daily: 7, Weekly: 4, Monthly: 6}
	if config.Retention != (Retention{KeepLocal: 2, Keep: keep, PruneOffsite: false}) {
		t.Errorf("retention is %+v", config.Retention)
	}
	keep.Last = 14
	guest := config.Guests[0]
	if guest.ID != 105 || guest.Keep != keep || !guest.AllowSuspend {
		t.Errorf("guest is %+v", guest)
	}
	from := time.Date(2026, 7, 1, 12, 0, 0, 0, config.Backup.Location)
	if got := config.Backup.Schedule.Next(from).UTC(); !got.Equal(time.Date(2026, 7, 2, 0, 30, 0, 0, time.UTC)) {
		t.Errorf("next backup is %s", got)
	}
	if got := guest.Schedule.Next(from); got.Weekday() != time.Sunday || got.Hour() != 3 {
		t.Errorf("next backup of guest 105 is %s", got)
	}
	if config.Backup.AllGuests || !reflect.DeepEqual(config.Backup.Guests, []int{101, 105}) || !reflect.DeepEqual(config.Backup.Exclude, []int{102}) {
		t.Errorf("backup is %+v", config.Backup)
	}
	if !config.FileIntegrity.DownloadAfterUpload || config.FileIntegrity.MaxPerRun != 50<<30 || config.FileIntegrity.MaxAge != 14*24*time.Hour {
		t.Errorf("file integrity is %+v", config.FileIntegrity)
	}
	if config.Limits != (Limits{Upload: 20 << 20, UploadConcurrency: 8}) {
		t.Errorf("limits are %+v", config.Limits)
	}
	if config.LogLevel != slog.LevelDebug || config.Proxmox.Node != "pve" || len(config.Proxmox.Fingerprint) != 32 {
		t.Errorf("log level %s, proxmox %+v", config.LogLevel, config.Proxmox)
	}
	secrets := map[string]string{
		config.Proxmox.TokenSecret.Reveal():              "marker-token",
		config.Webhook.URL.Reveal():                      "https://example.com/hook/marker-hook",
		config.Webhook.Headers["Authorization"].Reveal(): "Bearer marker-bearer",
		config.Webhook.Headers["X-Api-Key"].Reveal():     "marker-key",
	}
	for got, want := range secrets {
		if got != want {
			t.Errorf("secret is %q, want %q", got, want)
		}
	}
	if config.Webhook.Heartbeat != 30*time.Minute || len(config.Warnings()) != 0 {
		t.Errorf("heartbeat %s, warnings %q", config.Webhook.Heartbeat, config.Warnings())
	}
}

func TestDefaults(t *testing.T) {
	config, err := load(t, setUp(t), minimalConfig)
	if err != nil {
		t.Fatal(err)
	}
	from := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	if got := config.Backup.Schedule.Next(from); !got.Equal(time.Date(2026, 12, 23, 2, 0, 0, 0, time.UTC)) {
		t.Errorf("next backup is %s", got)
	}
	if got := config.FileIntegrity.FullDownloadSchedule.Next(from); !got.Equal(time.Date(2026, 12, 27, 4, 0, 0, 0, time.UTC)) {
		t.Errorf("next full download is %s", got)
	}
	if config.Backup.Location != time.UTC || !config.Backup.AllGuests || config.Backup.AllowSuspend {
		t.Errorf("backup is %+v", config.Backup)
	}
	if config.Retention != (Retention{KeepLocal: 1, Keep: Keep{Last: 3}, PruneOffsite: true}) {
		t.Errorf("retention is %+v", config.Retention)
	}
	if config.FileIntegrity.DownloadAfterUpload || config.FileIntegrity.MaxPerRun != 100<<30 || config.FileIntegrity.MaxAge != 35*24*time.Hour {
		t.Errorf("file integrity is %+v", config.FileIntegrity)
	}
	if config.Limits != (Limits{UploadConcurrency: 4}) || config.LogLevel != slog.LevelInfo {
		t.Errorf("limits %+v, log level %s", config.Limits, config.LogLevel)
	}
	if config.Webhook != nil || len(config.Warnings()) != 1 {
		t.Errorf("webhook %v, warnings %q", config.Webhook, config.Warnings())
	}
}

func TestStarterShowsTheDefaults(t *testing.T) {
	dir := setUp(t)
	placed := strings.NewReplacer(
		"/config/secrets/pve_token", dir+"/token",
		"/config/secrets/webhook_url", dir+"/webhook",
		"/config/rclone.conf", dir+"/rclone.conf",
		`"/backups"`, `"`+dir+`/backups"`,
		`"/state"`, `"`+dir+`/state"`,
	)
	starter, err := load(t, dir, placed.Replace(Starter))
	if err != nil {
		t.Fatal(err)
	}
	defaults, err := load(t, dir, minimalConfig+"\n[webhook]\nurl_file = \"DIR/webhook\"\n")
	if err != nil {
		t.Fatal(err)
	}
	defaults.Proxmox = starter.Proxmox
	if !reflect.DeepEqual(starter, defaults) {
		t.Errorf("the starter gives\n%+v\nbut the defaults are\n%+v", *starter, *defaults)
	}
}

func TestCheckLooksOnlyAtTheGivenSettings(t *testing.T) {
	dir := setUp(t)
	for _, test := range []struct {
		table    string
		settings map[string]any
		want     string
	}{
		{"proxmox", map[string]any{"url": "https://192.0.2.10:8006"}, ""},
		{"proxmox", map[string]any{"url": "marker"}, "must be an https address"},
		{"proxmox", map[string]any{"token_secret_file": dir + "/two_lines"}, "must hold only the token secret"},
		{"webhook", map[string]any{"header_files": map[string]any{"X-Key": dir + "/two_lines"}}, "must hold a single line"},
		{"destination", map[string]any{"remote": "encrypted:", "rclone_config": dir + "/rclone.conf"}, ""},
		{"destination", map[string]any{"remote": "s3:", "rclone_config": dir + "/rclone.conf"}, "rclone.conf: [s3] is not encrypted"},
	} {
		err := Check(test.table, test.settings)
		if test.want != "" {
			expect(t, err, test.want)
		} else if err != nil {
			t.Errorf("%s %v: %s", test.table, test.settings, err)
		}
	}
}

func TestEmptyConfigNamesEverythingRequired(t *testing.T) {
	_, err := load(t, setUp(t), "")
	expect(t, err,
		"proxmox.url is missing",
		"proxmox.token_secret is missing; set proxmox.token_secret_file",
		"proxmox.token_id is missing",
		"backup.storage is missing",
		"backup.path is not set, and its default /backups can't be read",
		"state.path is not set, and its default /state can't be written to",
		"destination.remote is missing",
		"destination.rclone_config is not set, and its default /config/rclone.conf can't be read",
	)
}

func TestAcceptedValues(t *testing.T) {
	dir := setUp(t)
	write(t, dir+"/ca.pem", certificate(t))
	for _, change := range []edit{
		{`token_secret_file = "DIR/token"`, `token_secret = "${TEST_TOKEN}"`},
		{`fingerprint = "FINGERPRINT"`, `ca_file = "DIR/ca.pem"`},
		{`"FINGERPRINT"`, `"` + strings.ToLower(hexDigest) + `"`},
		{`"https://192.0.2.10:8006"`, `"https://[2001:db8::1]:8006/"`},
		{`guests = [101, 105]`, `guests = "all"`},
		{`exclude = [102]`, `exclude = []`},
		{`"30 1 * * *"`, `"*/15 1-3 * JAN,jul mon-fri"`},
		{`"50GiB"`, `"0"`},
		{`"20M"`, `"512K"`},
		{`"30m"`, `"0"`},
		{`url_file = "DIR/webhook"`, `url = "http://192.0.2.20:8123/api/webhook/${TEST_TOKEN}"`},
		{`remote = "encrypted:"`, `remote = "encrypted:pve/home"`},
		{`"offsite-dump"`, `"${TEST_STORAGE}"`},
		{`"14d"`, `"168h"`},
	} {
		t.Run(change.new, func(t *testing.T) {
			t.Setenv("TEST_STORAGE", "offsite-dump")
			if _, err := load(t, dir, apply(t, fullConfig, change)); err != nil {
				t.Error(err)
			}
		})
	}
}

func TestVariablesAreFilledInOnce(t *testing.T) {
	t.Setenv("TEST_NESTED", `${TEST_TOKEN}"$x`)
	config, err := load(t, setUp(t), apply(t, fullConfig, edit{"Bearer ${TEST_WEBHOOK_TOKEN}", "$5 ${TEST_NESTED}"}))
	if err != nil {
		t.Fatal(err)
	}
	if got := config.Webhook.Headers["Authorization"].Reveal(); got != `$5 ${TEST_TOKEN}"$x` {
		t.Errorf("header is %q", got)
	}
}

func TestRejectedSettings(t *testing.T) {
	dir := setUp(t)
	for _, test := range []struct {
		edit
		want string
	}{
		{edit{`node = "pve"`, `node = marker`}, "line 3, column 8: this is not valid TOML"},
		{edit{`node = "pve"`, "node = \"pve\"\nnode = \"marker\""}, "line 4, column 1: this is not valid TOML"},
		{edit{`node = "pve"`, `nodes = "marker"`}, "line 3: proxmox.nodes is not a known setting"},
		{edit{"[log]", "[logs]\nlevel = \"marker\"\n[log]"}, "line 52: logs is not a known setting"},
		{edit{`"https://192.0.2.10:8006"`, `8006`}, "line 2: proxmox.url must be text in quotes"},
		{edit{`"https://192.0.2.10:8006"`, `""`}, "line 2: proxmox.url must be an https address"},
		{edit{`"https://192.0.2.10:8006"`, `"http://192.0.2.10:8006"`}, "line 2: proxmox.url must be an https address"},
		{edit{`"https://192.0.2.10:8006"`, `"https://192.0.2.10"`}, "line 2: proxmox.url must be an https address"},
		{edit{`"https://192.0.2.10:8006"`, `"https://192.0.2.10:80060"`}, "line 2: proxmox.url must be an https address"},
		{edit{`"https://192.0.2.10:8006"`, `"https://me:marker@192.0.2.10:8006"`}, "line 2: proxmox.url must be an https address"},
		{edit{`"https://192.0.2.10:8006"`, `"https://192.0.2.10:8006/api2"`}, "line 2: proxmox.url must be an https address"},
		{edit{`"https://192.0.2.10:8006"`, `"${TEST_EMPTY}"`}, "line 2: proxmox.url uses ${TEST_EMPTY}, but that variable is missing or empty"},
		{edit{`"https://192.0.2.10:8006"`, `"${TEST_ABSENT}"`}, "line 2: proxmox.url uses ${TEST_ABSENT}, but that variable is missing or empty"},
		{edit{`"https://192.0.2.10:8006"`, `"${TEST_TOKEN}"`}, "line 2: proxmox.url must be an https address"},
		{edit{`"pve"`, `"marker pve"`}, "line 3: proxmox.node must be a node name"},
		{edit{`"offsite@pve!backup"`, `"offsite@pve"`}, "line 4: proxmox.token_id must look like user@realm!name"},
		{edit{`"offsite@pve!backup"`, `"offsite@pve!backup=marker"`}, "line 4: proxmox.token_id must look like user@realm!name"},
		{edit{"token_secret_file = \"DIR/token\"\n", ""}, "line 1: proxmox.token_secret is missing"},
		{edit{`token_secret_file = "DIR/token"`, `token_secret = "marker"`}, "line 5: proxmox.token_secret is a secret, so it can't be typed here"},
		{edit{`token_secret_file = "DIR/token"`, `token_secret = 5`}, "line 5: proxmox.token_secret must be text in quotes"},
		{edit{`token_secret_file = "DIR/token"`, `token_secret = "${TEST_ABSENT}"`}, "line 5: proxmox.token_secret uses ${TEST_ABSENT}"},
		{edit{`token_secret_file`, "token_secret = \"${TEST_TOKEN}\"\ntoken_secret_file"}, "line 5: proxmox.token_secret and proxmox.token_secret_file are both set"},
		{edit{`"DIR/token"`, `"marker"`}, "line 5: proxmox.token_secret_file must be a full path"},
		{edit{`"DIR/token"`, `"DIR/marker"`}, "line 5: proxmox.token_secret_file can't be read: no such file"},
		{edit{`"DIR/token"`, `"DIR/state"`}, "line 5: proxmox.token_secret_file can't be read: is a directory"},
		{edit{`"DIR/token"`, `"DIR/empty"`}, "line 5: proxmox.token_secret_file points to an empty file"},
		{edit{`"DIR/token"`, `"DIR/two_lines"`}, "line 5: proxmox.token_secret_file must hold only the token secret"},
		{edit{`"FINGERPRINT"`, `"AB:CD"`}, "line 6: proxmox.fingerprint must be a SHA-256 fingerprint"},
		{edit{`"FINGERPRINT"`, `"` + strings.Repeat("ab", 32) + `"`}, "line 6: proxmox.fingerprint must be a SHA-256 fingerprint"},
		{edit{`fingerprint = "FINGERPRINT"`, `ca_file = "DIR/marker"`}, "line 6: proxmox.ca_file can't be read"},
		{edit{`fingerprint = "FINGERPRINT"`, `ca_file = "DIR/token"`}, "line 6: proxmox.ca_file points to a file with no PEM certificate"},
		{edit{`"offsite-dump"`, `"marker/dump"`}, "line 9: backup.storage must be a Proxmox storage name"},
		{edit{`"DIR/backups"`, `"backups"`}, "line 10: backup.path must be a full path"},
		{edit{`"DIR/backups"`, `"DIR/marker"`}, "line 10: backup.path can't be read: no such file"},
		{edit{`"DIR/backups"`, `"DIR/token"`}, "line 10: backup.path can't be read as a folder"},
		{edit{`"30 1 * * *"`, `"30 1 * *"`}, "line 11: backup.schedule must be a five-field cron line"},
		{edit{`"30 1 * * *"`, `"60 1 * * *"`}, "line 11: backup.schedule must be a five-field cron line"},
		{edit{`"30 1 * * *"`, `"@daily"`}, "line 11: backup.schedule must be a five-field cron line"},
		{edit{`"30 1 * * *"`, `"TZ=UTC 1 * * *"`}, "line 11: backup.schedule must be a five-field cron line"},
		{edit{`"30 1 * * *"`, `"0 0 31 2 *"`}, "line 11: backup.schedule is a schedule that never comes round"},
		{edit{`"Europe/London"`, `"Europe/Marker"`}, "line 12: backup.timezone must be a time zone name"},
		{edit{`"Europe/London"`, `"Local"`}, "line 12: backup.timezone must be a time zone name"},
		{edit{`"Europe/London"`, `""`}, "line 12: backup.timezone must be a time zone name"},
		{edit{`[101, 105]`, `"some"`}, `line 13: backup.guests must be "all" or a list of guest IDs`},
		{edit{`[101, 105]`, `101`}, "line 13: backup.guests must be a list of guest IDs"},
		{edit{`[101, 105]`, `[]`}, "line 13: backup.guests is empty"},
		{edit{`[101, 105]`, `[101, 101]`}, "line 13: backup.guests lists guest 101 twice"},
		{edit{`[101, 105]`, `["101"]`}, "line 13: backup.guests must contain only guest IDs"},
		{edit{`[101, 105]`, `[99]`}, "line 13: backup.guests must contain only guest IDs"},
		{edit{`[102]`, `[1000000000]`}, "line 14: backup.exclude must contain only guest IDs"},
		{edit{`[102]`, `[101]`}, "line 14: backup.exclude contains guest 101, which is also in backup.guests"},
		{edit{`allow_suspend = false`, `allow_suspend = "false"`}, "line 15: backup.allow_suspend must be true or false"},
		{edit{`"encrypted:"`, `"encrypted"`}, "line 18: destination.remote must be the name of a remote"},
		{edit{`"encrypted:"`, `"encrypted,no_data_encryption=true:"`}, "line 18: destination.remote must be the name of a remote"},
		{edit{`"encrypted:"`, `"marker:"`}, "line 18: destination.remote names a remote that is not in rclone.conf"},
		{edit{`"DIR/rclone.conf"`, `"DIR/marker"`}, "line 19: destination.rclone_config can't be read"},
		{edit{`keep_local = 2`, `keep_local = 0`}, "line 22: retention.keep_local must be a whole number from 1"},
		{edit{`keep_last = 5`, `keep_last = 0`}, "line 23: retention.keep_last must be a whole number from 1"},
		{edit{`keep_daily = 7`, `keep_daily = -1`}, "line 24: retention.keep_daily must be a whole number from 0"},
		{edit{`keep_weekly = 4`, `keep_weekly = 1.5`}, "line 25: retention.keep_weekly must be a whole number from 0"},
		{edit{`keep_monthly = 6`, `keep_monthly = "6"`}, "line 26: retention.keep_monthly must be a whole number from 0"},
		{edit{`prune_offsite = false`, `prune_offsite = 0`}, "line 27: retention.prune_offsite must be true or false"},
		{edit{`download_after_upload = true`, `download_after_upload = "yes"`}, "line 30: file_integrity.download_after_upload must be true or false"},
		{edit{`"0 4 * * 0"`, `"weekly"`}, "line 31: file_integrity.full_download_schedule must be a five-field cron line"},
		{edit{`"50GiB"`, `"50GB"`}, "line 32: file_integrity.max_per_run must be a whole number followed by K, M, G or T"},
		{edit{`"50GiB"`, `"9999999999T"`}, "line 32: file_integrity.max_per_run must be a whole number followed by K, M, G or T"},
		{edit{`"14d"`, `"2 weeks"`}, "line 33: file_integrity.max_age must be a whole number followed by m, h or d"},
		{edit{`"14d"`, `"6d"`}, "line 33: file_integrity.max_age is shorter than the longest wait between runs"},
		{edit{`"0 4 * * 0"`, `"0 4 1 1 *"`}, "line 33: file_integrity.max_age is shorter than the longest wait between runs"},
		{edit{`"0 4 * * 0"`, `"0 4 1-7 * *"`}, "line 33: file_integrity.max_age is shorter than the longest wait between runs"},
		{edit{`"20M"`, `"fast"`}, "line 36: limits.upload must be a whole number followed by K, M, G or T"},
		{edit{`upload_concurrency = 8`, `upload_concurrency = 33`}, "line 37: limits.upload_concurrency must be a whole number from 1 to 32"},
		{edit{`url_file = "DIR/webhook"`, `url = "https://example.com/marker"`}, "line 40: webhook.url is a secret, so it can't be typed here"},
		{edit{`url_file = "DIR/webhook"`, `url_file = "DIR/token"`}, "line 40: webhook.url_file must hold a full http or https address"},
		{edit{`url_file = "DIR/webhook"`, `url = "ftp://${TEST_TOKEN}"`}, "line 40: webhook.url must hold a full http or https address"},
		{edit{"url_file = \"DIR/webhook\"\n", ""}, "line 39: webhook.url is missing"},
		{edit{`url_file =`, "url = \"${TEST_TOKEN}\"\nurl_file ="}, "line 40: webhook.url and webhook.url_file are both set"},
		{edit{`"30m"`, `"0m"`}, `line 41: webhook.heartbeat must be from "1m" to "24h"`},
		{edit{`"30m"`, `"2d"`}, `line 41: webhook.heartbeat must be from "1m" to "24h"`},
		{edit{`"Bearer ${TEST_WEBHOOK_TOKEN}"`, `"Bearer marker"`}, "line 44: webhook.headers.Authorization is a secret, so it can't be typed here"},
		{edit{`Authorization =`, `"Bad Name" =`}, "line 44: webhook.headers.Bad Name is not a valid header name"},
		{edit{`Authorization =`, `content-type =`}, "line 44: webhook.headers.content-type is set by the service"},
		{edit{`Authorization =`, `x-api-key =`}, "line 47: webhook.header_files.X-Api-Key sets a header that is already set"},
		{edit{`"DIR/api_key"`, `"DIR/two_lines"`}, "line 47: webhook.header_files.X-Api-Key must hold a single line of text"},
		{edit{"[webhook.header_files]\nX-Api-Key = \"DIR/api_key\"", "[webhook.headers.extra]\nmarks = \"${TEST_TOKEN}\""}, "line 46: webhook.headers.extra must be text in quotes"},
		{edit{`"DIR/state"`, `"state"`}, "line 50: state.path must be a full path"},
		{edit{`"DIR/state"`, `"DIR/marker"`}, "line 50: state.path can't be written to: no such file"},
		{edit{`"debug"`, `"loud"`}, "line 53: log.level must be debug, info, warn or error"},
		{edit{"[[guest]]", "[guest]"}, "line 55: guest must be written as [[guest]]"},
		{edit{"id = 105\n", ""}, "line 55: guest[1].id is missing"},
		{edit{"id = 105\n", "id = 5\n"}, "line 56: guest[1].id must be a whole number from 100"},
		{edit{`"0 3 * * 0"`, `"0 3 * * 7"`}, "line 57: guest[1].schedule must be a five-field cron line"},
		{edit{`keep_last = 14`, `keep_local = 14`}, "line 58: guest[1].keep_local is not a known setting"},
		{edit{"allow_suspend = true\n", "[[guest]]\nid = 105\n"}, "line 60: guest[2].id repeats guest 105"},
		{edit{"[proxmox]\n", "limits = 5\n[proxmox]\n"}, "line 36, column 2: this is not valid TOML"},
		{edit{"[limits]\nupload = \"20M\"\nupload_concurrency = 8\n", "[[limits]]\n"}, "line 35: limits must be a section, written as [limits]"},
	} {
		t.Run(test.want+" "+test.new, func(t *testing.T) {
			_, err := load(t, dir, apply(t, fullConfig, test.edit))
			expect(t, err, test.want)
		})
	}
}

func TestFingerprintAndAuthorityTogether(t *testing.T) {
	dir := setUp(t)
	write(t, dir+"/ca.pem", certificate(t))
	_, err := load(t, dir, apply(t, fullConfig, edit{"[backup]", "ca_file = \"DIR/ca.pem\"\n[backup]"}))
	expect(t, err, "line 6: proxmox.fingerprint and proxmox.ca_file are both set")
}

func TestEveryProblemIsListedInOrder(t *testing.T) {
	text := fullConfig
	for _, change := range []edit{
		{`"debug"`, `"loud"`},
		{`"pve"`, `5`},
		{`remote = "encrypted:"`, `remote = "s3:"`},
		{`"20M"`, `"fast"`},
		{`"DIR/token"`, `"DIR/empty"`},
	} {
		text = apply(t, text, change)
	}
	_, err := load(t, setUp(t), text)
	expect(t, err, "line 3: proxmox.node", "line 5: proxmox.token_secret_file", "line 36: limits.upload", "line 53: log.level", "rclone.conf: [s3] is not encrypted")
}

func TestUnreadableFiles(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root can read and write everything")
	}
	dir := setUp(t)
	for name, mode := range map[string]os.FileMode{"token": 0, "backups": 0, "state": 0o500, "rclone.conf": 0} {
		if err := os.Chmod(filepath.Join(dir, name), mode); err != nil {
			t.Fatal(err)
		}
	}
	_, err := load(t, dir, minimalConfig)
	expect(t, err,
		"line 4: proxmox.token_secret_file can't be read: permission denied",
		"line 8: backup.path can't be read: permission denied",
		"line 12: destination.rclone_config can't be read: permission denied",
		"line 15: state.path can't be written to: permission denied",
	)
}

func TestRcloneConfig(t *testing.T) {
	dir := setUp(t)
	data, err := os.ReadFile("testdata/rclone.conf")
	if err != nil {
		t.Fatal(err)
	}
	valid := string(data)
	storage := valid[:strings.Index(valid, "[encrypted]")]
	settings := map[string]string{}
	for line := range strings.Lines(valid) {
		key, _, _ := strings.Cut(line, " = ")
		settings[key] = line
	}
	for _, test := range []struct {
		name string
		edit
		want []string
	}{
		{"S3", edit{"[s3]", "[s3]"}, nil},
		{"S3 with credentials from the environment", edit{settings["access_key_id"] + settings["secret_access_key"], "env_auth = true\n"}, nil},
		{"instant archive class", edit{"[encrypted]", "storage_class = GLACIER_IR\n[encrypted]"}, nil},
		{"Drive", edit{storage, driveRemote}, nil},
		{"Drive with a service account", edit{storage, "[s3]\ntype = drive\nservice_account_file = " + dir + "/token\n"}, nil},
		{"not an rclone file", edit{valid, "marker\n"}, []string{"line 12: destination.rclone_config points to a file that is not a valid rclone.conf"}},
		{"locked file", edit{valid, "RCLONE_ENCRYPT_V0:\nmarker\n"}, []string{"line 12: destination.rclone_config points to an rclone.conf that is locked"}},
		{"not encrypted", edit{"type = crypt", "type = alias"}, []string{"rclone.conf: [encrypted] is not encrypted"}},
		{"no password", edit{settings["password"], ""}, []string{"rclone.conf: [encrypted] password is missing"}},
		{"no second password", edit{settings["password2"], ""}, []string{"rclone.conf: [encrypted] password2 is missing"}},
		{"plain password", edit{settings["password"], "password = marker one\n"}, []string{"rclone.conf: [encrypted] password is not in rclone's obscured form"}},
		{"data encryption off", edit{"type = crypt", "type = crypt\nno_data_encryption = true"}, []string{"rclone.conf: [encrypted] has no_data_encryption on"}},
		{"unclear data encryption", edit{"type = crypt", "type = crypt\nno_data_encryption = marker"}, []string{"rclone.conf: [encrypted] no_data_encryption must be true or false"}},
		{"file names in the clear", edit{"type = crypt", "type = crypt\nfilename_encryption = off"}, []string{"rclone.conf: [encrypted] must use filename_encryption = standard"}},
		{"file names only shuffled", edit{"type = crypt", "type = crypt\nfilename_encryption = obfuscate"}, []string{"rclone.conf: [encrypted] must use filename_encryption = standard"}},
		{"wraps nothing", edit{"remote = s3:my-bucket/proxmox", "remote = marker:x"}, []string{"rclone.conf: [encrypted] has a remote setting that does not name another remote"}},
		{"wraps a folder", edit{"remote = s3:my-bucket/proxmox", "remote = /marker"}, []string{"rclone.conf: [encrypted] has a remote setting that does not name another remote"}},
		{"no bucket", edit{"remote = s3:my-bucket/proxmox", "remote = s3:"}, []string{"rclone.conf: [encrypted] has a remote setting with no bucket name"}},
		{"other storage", edit{"type = s3", "type = sftp"}, []string{"rclone.conf: [s3] must have type = s3 or type = drive"}},
		{"archive class", edit{"[encrypted]", "storage_class = DEEP_ARCHIVE\n[encrypted]"}, []string{"rclone.conf: [s3] uses an archive storage_class"}},
		{"no S3 key", edit{settings["secret_access_key"], ""}, []string{"rclone.conf: [s3] needs access_key_id and secret_access_key"}},
		{"Drive without its own client", edit{storage, strings.Replace(driveRemote, "client_id", "other", 1)}, []string{"rclone.conf: [s3] needs its own client_id and client_secret"}},
		{"Drive without a sign-in", edit{storage, driveRemote[:strings.Index(driveRemote, "token")]}, []string{"rclone.conf: [s3] has no lasting Google sign-in"}},
		{"Drive with a short sign-in", edit{storage, strings.Replace(driveRemote, "refresh_token", "other", 1)}, []string{"rclone.conf: [s3] has no lasting Google sign-in"}},
		{"Drive with a missing service account", edit{storage, "[s3]\ntype = drive\nservice_account_file = /marker\n"}, []string{"rclone.conf: [s3] service_account_file can't be read"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			write(t, dir+"/rclone.conf", apply(t, valid, test.edit))
			_, err := load(t, dir, minimalConfig)
			if test.want != nil {
				expect(t, err, test.want...)
			} else if err != nil {
				t.Error(err)
			}
		})
	}
}

func TestMisplacedSecretIsNeverShown(t *testing.T) {
	dir := setUp(t)
	table := ""
	for number, line := range strings.Split(fullConfig, "\n") {
		if strings.HasPrefix(line, "[") {
			table = line
		}
		key, _, isSetting := strings.Cut(line, " = ")
		if !isSetting {
			continue
		}
		for _, value := range []string{`"marker"`, `"marker:"`, `"/marker"`, `"${TEST_TOKEN}"`, `"${marker"`, `["marker"]`, `{ url = "marker" }`, `marker`, `"marker`} {
			t.Run(fmt.Sprintf("%s %s = %s", table, key, value), func(t *testing.T) {
				lines := strings.Split(fullConfig, "\n")
				lines[number] = key + " = " + value
				_, err := load(t, dir, strings.Join(lines, "\n"))
				if err != nil && strings.Contains(err.Error(), "marker") {
					t.Errorf("the message shows the value:\n%s", err)
				}
			})
		}
	}
}

func TestSecretsStayHiddenWhenPrinted(t *testing.T) {
	config, err := load(t, setUp(t), fullConfig)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(struct{ Webhook *Webhook }{config.Webhook})
	if err != nil {
		t.Fatal(err)
	}
	var log strings.Builder
	slog.New(slog.NewTextHandler(&log, nil)).Info("test", "proxmox", config.Proxmox, "webhook", *config.Webhook, "secret", config.Webhook.URL)
	slog.New(slog.NewJSONHandler(&log, nil)).Info("test", "webhook", *config.Webhook, "secret", config.Webhook.URL)
	for _, output := range []string{
		fmt.Sprintf("%v %+v %#v", *config, *config, *config),
		fmt.Sprintf("%v %+v %#v", *config.Webhook, *config.Webhook, *config.Webhook),
		fmt.Sprintf("%s %q %x %d", config.Proxmox.TokenSecret, config.Proxmox.TokenSecret, config.Proxmox.TokenSecret, config.Proxmox.TokenSecret),
		string(encoded),
		log.String(),
	} {
		if strings.Contains(output, "marker") || strings.Contains(output, fmt.Sprintf("%x", "marker")) {
			t.Errorf("a secret is shown in %s", output)
		}
	}
}

func certificate(t *testing.T) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, template, template, key.Public(), key)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
}

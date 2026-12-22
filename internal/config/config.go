package config

import (
	"crypto/x509"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/robfig/cron/v3"
)

const (
	lowestGuestID  = 100
	highestGuestID = 999999999
	mostCopies     = 9999
	rcloneProblem  = "rclone.conf:"
)

type Config struct {
	Proxmox       Proxmox
	Backup        Backup
	Destination   Destination
	Retention     Retention
	FileIntegrity FileIntegrity
	Limits        Limits
	Webhook       *Webhook
	StatePath     string
	LogLevel      slog.Level
	Guests        []Guest
}

type Proxmox struct {
	URL         string
	Node        string
	TokenID     string
	TokenSecret Secret
	Fingerprint []byte
	Authorities *x509.CertPool
}

type Backup struct {
	Storage      string
	Path         string
	Schedule     cron.Schedule
	Location     *time.Location
	AllGuests    bool
	Guests       []int
	Exclude      []int
	AllowSuspend bool
}

type Destination struct {
	Remote       string
	RcloneConfig string
}

type Retention struct {
	KeepLocal    int
	Keep         Keep
	PruneOffsite bool
}

type Keep struct {
	Last    int
	Daily   int
	Weekly  int
	Monthly int
}

type FileIntegrity struct {
	DownloadAfterUpload  bool
	FullDownloadSchedule cron.Schedule
	MaxPerRun            int64
	MaxAge               time.Duration
}

type Limits struct {
	Upload            int64
	UploadConcurrency int
}

type Webhook struct {
	URL       Secret
	Headers   map[string]Secret
	Heartbeat time.Duration
}

type Guest struct {
	ID           int
	Schedule     cron.Schedule
	Keep         Keep
	AllowSuspend bool
}

type Problems []string

func (p Problems) Error() string {
	return strings.Join(p, "\n")
}

func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, Problems{"the config file " + unusable("can't be read", err).Error()}
	}
	root, err := parse(data)
	if err != nil {
		return nil, Problems{err.Error()}
	}
	config := read(root)
	if len(root.problems) > 0 {
		return nil, Problems(root.sorted())
	}
	return config, nil
}

func Check(table string, settings map[string]any) error {
	root := newSection(&reader{}, "", map[string]any{table: settings})
	read(root)
	var found Problems
	for _, p := range root.problems {
		key, _, _ := strings.Cut(strings.TrimPrefix(p.path, table+"."), ".")
		_, given := settings[key]
		if p.path == rcloneProblem {
			found = append(found, p.path+" "+p.text)
		} else if given {
			found = append(found, p.text)
		}
	}
	if len(found) > 0 {
		return found
	}
	return nil
}

func EncryptedRemotes(rcloneConfig string) ([]string, error) {
	available, err := loadRemotes(rcloneConfig)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, name := range available.file.GetSectionList() {
		if (&remote{remotes: available, name: name}).value("type") == "crypt" {
			names = append(names, name)
		}
	}
	return names, nil
}

func read(root *section) *Config {
	config := &Config{
		Proxmox:       readProxmox(root),
		Backup:        readBackup(root),
		Retention:     readRetention(root),
		FileIntegrity: readFileIntegrity(root),
		Limits:        readLimits(root),
		Webhook:       readWebhook(root),
	}
	state, _ := root.child("state")
	config.StatePath = located(state, "path", "/state", writableFolder)
	state.finish()
	log, _ := root.child("log")
	config.LogLevel = optional(log, "level", slog.LevelInfo, logLevel)
	log.finish()
	config.Guests = readGuests(root, config)
	config.Destination = readDestination(root)
	root.finish()
	return config
}

func (c *Config) Warnings() []string {
	if c.Webhook == nil {
		return []string{"there is no [webhook] section, so nothing will tell you if backups fail or stop"}
	}
	return nil
}

func located(s *section, key, fallback string, check func(string) (string, error)) string {
	if _, found := s.values[key]; found {
		return required(s, key, check)
	}
	s.known[key] = true
	if _, err := check(fallback); err != nil {
		s.reject(s.path(key), "is not set, and its default %s %s", fallback, err)
	}
	return fallback
}

func readProxmox(root *section) Proxmox {
	s, _ := root.child("proxmox")
	defer s.finish()
	proxmox := Proxmox{
		URL:         required(s, "url", proxmoxURL),
		Node:        optional(s, "node", "", matching(`^[A-Za-z0-9]([A-Za-z0-9-]*[A-Za-z0-9])?$`, "must be a node name, made of letters, digits and hyphens")),
		TokenSecret: s.secret("token_secret", tokenSecret),
		TokenID:     required(s, "token_id", matching(`^[^\s:/]+@[A-Za-z][A-Za-z0-9._-]+![A-Za-z][A-Za-z0-9._-]+$`, "must look like user@realm!name, without the token secret")),
		Fingerprint: optional(s, "fingerprint", nil, fingerprint),
		Authorities: optional(s, "ca_file", nil, certificates),
	}
	if s.values["fingerprint"] != nil && s.values["ca_file"] != nil {
		s.reject(s.path("fingerprint"), "and proxmox.ca_file are both set; keep one")
	}
	return proxmox
}

func readBackup(root *section) Backup {
	s, _ := root.child("backup")
	defer s.finish()
	backup := Backup{
		Storage:      required(s, "storage", matching(`^[A-Za-z][A-Za-z0-9._-]*[A-Za-z0-9]$`, "must be a Proxmox storage name")),
		Path:         located(s, "path", "/backups", readableFolder),
		Schedule:     optional(s, "schedule", defaultSchedule("0 2 * * *"), schedule),
		Location:     optional(s, "timezone", time.UTC, timezone),
		AllowSuspend: s.flag("allow_suspend", false),
		Exclude:      s.guestIDs("exclude"),
	}
	guests, found := s.take("guests")
	if _, isText := guests.(string); isText {
		optional(s, "guests", "all", matching(`^all$`, `must be "all" or a list of guest IDs`))
		found = false
	}
	backup.AllGuests = !found
	if found {
		backup.Guests = s.guestIDs("guests")
		if list, isList := guests.([]any); isList && len(list) == 0 {
			s.reject(s.path("guests"), `is empty; use "all" or list at least one guest ID`)
		}
	}
	for _, id := range backup.Exclude {
		if slices.Contains(backup.Guests, id) {
			s.reject(s.path("exclude"), "contains guest %d, which is also in backup.guests", id)
		}
	}
	return backup
}

func defaultSchedule(line string) cron.Schedule {
	parsed, err := schedule(line)
	if err != nil {
		panic(err)
	}
	return parsed
}

func (s *section) guestIDs(key string) []int {
	value, found := s.take(key)
	if !found {
		return nil
	}
	list, isList := value.([]any)
	if !isList {
		s.reject(s.path(key), "must be a list of guest IDs, such as [101, 102]")
		return nil
	}
	var ids []int
	for _, item := range list {
		id, isNumber := item.(int64)
		switch {
		case !isNumber || id < lowestGuestID || id > highestGuestID:
			s.reject(s.path(key), "must contain only guest IDs: whole numbers from %d to %d, without quotes", lowestGuestID, highestGuestID)
			return nil
		case slices.Contains(ids, int(id)):
			s.reject(s.path(key), "lists guest %d twice", id)
		default:
			ids = append(ids, int(id))
		}
	}
	return ids
}

func readKeep(s *section, fallback Keep) Keep {
	return Keep{
		Last:    s.number("keep_last", fallback.Last, 1, mostCopies),
		Daily:   s.number("keep_daily", fallback.Daily, 0, mostCopies),
		Weekly:  s.number("keep_weekly", fallback.Weekly, 0, mostCopies),
		Monthly: s.number("keep_monthly", fallback.Monthly, 0, mostCopies),
	}
}

func readRetention(root *section) Retention {
	s, _ := root.child("retention")
	defer s.finish()
	return Retention{
		KeepLocal:    s.number("keep_local", 1, 1, mostCopies),
		Keep:         readKeep(s, Keep{Last: 3}),
		PruneOffsite: s.flag("prune_offsite", true),
	}
}

func readFileIntegrity(root *section) FileIntegrity {
	s, _ := root.child("file_integrity")
	defer s.finish()
	before := len(s.problems)
	integrity := FileIntegrity{
		DownloadAfterUpload:  s.flag("download_after_upload", false),
		FullDownloadSchedule: optional(s, "full_download_schedule", defaultSchedule("0 4 * * 0"), schedule),
		MaxPerRun:            optional(s, "max_per_run", 100<<30, size),
		MaxAge:               optional(s, "max_age", 35*24*time.Hour, duration),
	}
	if len(s.problems) == before && !everyGapWithin(integrity.FullDownloadSchedule, integrity.MaxAge) {
		s.reject(s.path("max_age"), "is shorter than the longest wait between runs of file_integrity.full_download_schedule")
	}
	return integrity
}

func readLimits(root *section) Limits {
	s, _ := root.child("limits")
	defer s.finish()
	return Limits{
		Upload:            optional(s, "upload", 0, size),
		UploadConcurrency: s.number("upload_concurrency", 4, 1, 32),
	}
}

func readWebhook(root *section) *Webhook {
	s, found := root.child("webhook")
	if !found {
		return nil
	}
	defer s.finish()
	webhook := &Webhook{
		URL:       s.secret("url", webhookURL),
		Headers:   map[string]Secret{},
		Heartbeat: optional(s, "heartbeat", time.Hour, heartbeat),
	}
	headers, _ := s.child("headers")
	webhook.readHeaders(headers, headers.secretFromVariable)
	files, _ := s.child("header_files")
	webhook.readHeaders(files, files.secretFromFile)
	return webhook
}

func (w *Webhook) readHeaders(s *section, read func(string, func(string) error) Secret) {
	for name := range s.values {
		s.take(name)
		canonical := http.CanonicalHeaderKey(name)
		_, repeated := w.Headers[canonical]
		switch {
		case !headerName.MatchString(name):
			s.reject(s.path(name), "is not a valid header name")
			continue
		case slices.Contains([]string{"Host", "Content-Length", "Content-Type", "Transfer-Encoding"}, canonical):
			s.reject(s.path(name), "is set by the service and can't be changed")
			continue
		case repeated:
			s.reject(s.path(name), "sets a header that is already set")
			continue
		}
		w.Headers[canonical] = read(name, headerValue)
	}
}

func readGuests(root *section, config *Config) []Guest {
	value, found := root.take("guest")
	if !found {
		return nil
	}
	list, isList := value.([]any)
	if !isList {
		root.reject("guest", "must be written as [[guest]], with two brackets on each side")
		return nil
	}
	var guests []Guest
	for index, item := range list {
		name := numbered("guest", index+1)
		values, isTable := item.(map[string]any)
		if !isTable {
			root.reject(name, "must be a [[guest]] section")
			continue
		}
		s := newSection(root.reader, name, values)
		if _, found := values["id"]; !found {
			s.reject(name+".id", "is missing")
		}
		guest := Guest{
			ID:           s.number("id", 0, lowestGuestID, highestGuestID),
			Schedule:     optional(s, "schedule", config.Backup.Schedule, schedule),
			Keep:         readKeep(s, config.Retention.Keep),
			AllowSuspend: s.flag("allow_suspend", config.Backup.AllowSuspend),
		}
		repeated := slices.ContainsFunc(guests, func(other Guest) bool { return other.ID == guest.ID })
		if repeated && guest.ID != 0 {
			s.reject(name+".id", "repeats guest %d, which already has a section", guest.ID)
		}
		s.finish()
		guests = append(guests, guest)
	}
	return guests
}

func readDestination(root *section) Destination {
	s, _ := root.child("destination")
	defer s.finish()
	var available remotes
	load := func(path string) (string, error) {
		var err error
		available, err = loadRemotes(path)
		return path, err
	}
	destination := Destination{
		Remote:       required(s, "remote", remoteText),
		RcloneConfig: located(s, "rclone_config", "/config/rclone.conf", load),
	}
	if destination.Remote == "" || available.file == nil {
		return destination
	}
	name, _, _ := strings.Cut(destination.Remote, ":")
	if !available.has(name) {
		s.reject(s.path("remote"), "names a remote that is not in rclone.conf")
		return destination
	}
	for _, text := range available.check(name) {
		s.problems = append(s.problems, problem{path: rcloneProblem, text: text})
	}
	return destination
}

func remoteText(text string) (string, error) {
	name, _, found := strings.Cut(text, ":")
	if !found || name == "" || strings.ContainsAny(name, ",/") {
		return "", errors.New(`must be the name of a remote in rclone.conf followed by a colon, such as "encrypted:"`)
	}
	return text, nil
}

package service

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aaronburt/pve-offsite/internal/config"
	"github.com/aaronburt/pve-offsite/internal/fakeproxmox"
	"github.com/aaronburt/pve-offsite/internal/localrclone"
	"github.com/aaronburt/pve-offsite/internal/offsite"
	"github.com/aaronburt/pve-offsite/internal/webhook"
)

type world struct {
	server   *fakeproxmox.Server
	stored   string
	config   string
	rclone   string
	clock    time.Time
	settings *config.Config

	mutex   sync.Mutex
	reports []webhook.Report
	headers http.Header
	refuse  bool
}

func newWorld(t *testing.T, extra string) *world {
	t.Helper()
	localrclone.Program(t)
	w := &world{server: fakeproxmox.New(t), stored: t.TempDir(), clock: time.Now().UTC().Truncate(24 * time.Hour).Add(12 * time.Hour)}
	w.server.PollsLeft = 0
	w.rclone = localrclone.Config(t, w.stored, localrclone.Password)
	receiver := httptest.NewServer(http.HandlerFunc(w.receive))
	t.Cleanup(receiver.Close)
	valid, err := filepath.Abs("../config/testdata/rclone.conf")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	secret := func(name, text string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	digest := sha256.Sum256(w.server.Certificate().Raw)
	w.config = secret("config.toml", `[proxmox]
url = "`+w.server.URL+`"
token_id = "offsite@pve!backup"
token_secret_file = "`+secret("token", "marker")+`"
fingerprint = "`+strings.ReplaceAll(fmt.Sprintf("% X", digest), " ", ":")+`"

[destination]
remote = "encrypted:"
rclone_config = "`+valid+`"

[state]
path = "`+t.TempDir()+`"

[webhook]
url_file = "`+secret("url", receiver.URL)+`"

[webhook.header_files]
Authorization = "`+secret("header", "Bearer example")+`"

[backup]
storage = "offsite-dump"
path = "`+w.server.Folder+`"
`+extra)
	if w.settings, err = load(w.config, w.rclone); err != nil {
		t.Fatal(err)
	}
	return w
}

func load(path, rclone string) (*config.Config, error) {
	settings, err := config.Load(path)
	if err == nil {
		settings.Destination.RcloneConfig = rclone
	}
	return settings, err
}

func (w *world) receive(response http.ResponseWriter, request *http.Request) {
	w.mutex.Lock()
	defer w.mutex.Unlock()
	if w.refuse {
		response.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	var report webhook.Report
	if err := json.NewDecoder(request.Body).Decode(&report); err != nil {
		panic(err)
	}
	w.reports, w.headers = append(w.reports, report), request.Header
}

func (w *world) take() string {
	w.mutex.Lock()
	defer w.mutex.Unlock()
	var lines []string
	for _, report := range w.reports {
		lines = append(lines, report.Event+": "+report.Message)
	}
	w.reports = nil
	return strings.Join(lines, "\n")
}

func (w *world) open(t *testing.T) *Service {
	t.Helper()
	store, err := offsite.Open(w.settings)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	s := New(w.settings, store, "test", slog.New(slog.NewTextHandler(io.Discard, nil)))
	store.Now, s.delays = func() time.Time { return w.clock }, nil
	return s
}

func (w *world) begin(t *testing.T) *Service {
	t.Helper()
	s := w.open(t)
	if err := s.start(t.Context()); err != nil {
		t.Fatal(err)
	}
	return s
}

func (w *world) at(t *testing.T, s *Service, days int, clock string) {
	t.Helper()
	at, err := time.Parse("15:04", clock)
	if err != nil {
		t.Fatal(err)
	}
	day := w.clock.Truncate(24*time.Hour).AddDate(0, 0, days)
	w.clock = day.Add(time.Duration(at.Hour())*time.Hour + time.Duration(at.Minute())*time.Minute)
	settle(t.Context(), s)
}

func settle(ctx context.Context, s *Service) {
	for range 100 {
		if ctx.Err() != nil || !s.turn(ctx) {
			return
		}
	}
	panic("the service never comes to rest")
}

func (w *world) locals(guest int) []string {
	var names []string
	for _, archive := range w.server.Archives() {
		if archive["vmid"] == guest {
			names = append(names, filepath.Base(archive["volid"].(string)))
		}
	}
	return names
}

func (w *world) copies(t *testing.T, guest int) []*offsite.Copy {
	t.Helper()
	records, err := offsite.Records(offsite.RecordsFolder(w.settings))
	if err != nil {
		t.Fatal(err)
	}
	return slices.DeleteFunc(records, func(c *offsite.Copy) bool { return c.Guest != guest })
}

func (w *world) counts(t *testing.T, guest, locals, copies int) {
	t.Helper()
	if got := len(w.locals(guest)); got != locals {
		t.Errorf("guest %d has %d local copies, want %d", guest, got, locals)
	}
	if got := len(w.copies(t, guest)); got != copies {
		t.Errorf("guest %d has %d records, want %d", guest, got, copies)
	}
}

func (w *world) expect(t *testing.T, want ...string) {
	t.Helper()
	got := w.take()
	if len(want) == 0 && got != "" {
		t.Errorf("got unexpected reports:\n%s", got)
	}
	rest := got
	for _, text := range want {
		_, after, found := strings.Cut(rest, text)
		if !found {
			t.Fatalf("got the reports\n%s\nwant %q", got, text)
		}
		rest = after
	}
	if lines := strings.Count(got, "\n") + 1; len(want) > 0 && lines != len(want) {
		t.Errorf("got %d reports, want %d:\n%s", lines, len(want), got)
	}
}

const two = "guests = [101, 102]\n"

func TestSchedule(t *testing.T) {
	t.Parallel()
	w := newWorld(t, two+"schedule = \"0 2 * * *\"\ntimezone = \"UTC\"\n\n[[guest]]\nid = 102\nschedule = \"30 14 * * *\"\nkeep_last = 1\n\n[file_integrity]\nfull_download_schedule = \"0 4 * * *\"\n")
	s := w.begin(t)
	w.expect(t, "warning: offsite-dump has no backups yet")
	settle(t.Context(), s)
	w.expect(t)
	w.at(t, s, 0, "14:29")
	w.expect(t)
	w.at(t, s, 0, "14:30")
	w.expect(t, "uploaded: Guest 102: uploaded, not verified yet")
	w.at(t, s, 0, "14:31")
	w.at(t, s, 1, "01:59")
	w.expect(t)
	w.at(t, s, 0, "02:00")
	w.expect(t, "uploaded: Guest 101: uploaded, not verified yet")
	w.at(t, s, 0, "04:00")
	w.expect(t, "verified: Guest 101", "verified: Guest 102")
	for range 3 {
		w.at(t, s, 0, "14:30")
		w.at(t, s, 1, "02:00")
		w.at(t, s, 0, "04:00")
	}
	w.expect(t, slices.Repeat([]string{"uploaded: Guest 102", "uploaded: Guest 101", "verified: Guest 101", "verified: Guest 102"}, 3)...)
	w.counts(t, 101, 1, 3)
	w.counts(t, 102, 1, 1)
	if got := w.server.Backups(); len(got) != 8 {
		t.Errorf("started %d backups", len(got))
	}
	if w.headers.Get("Authorization") != "Bearer example" || w.headers.Get("Content-Type") != "application/json" {
		t.Errorf("sent the headers %v", w.headers)
	}
}

func TestOneFailureDoesNotStopTheOthers(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "")
	w.server.OnBackup(func(server *fakeproxmox.Server, guest int) {
		content := fakeproxmox.Content(guest)
		if guest == 101 {
			content = []byte("not a backup")
		}
		server.Write(guest, content)
	})
	s := w.begin(t)
	w.expect(t, "warning: offsite-dump has no backups yet, so it can't be confirmed that "+w.server.Folder+" is its folder; the first backup will show it; guest 103 will be skipped")
	w.at(t, s, 1, "02:00")
	w.expect(t, "failed: Guest 101: no checked backup: the archive", "uploaded: Guest 102", "failed: Guest 103: no checked backup: skipped")
	w.at(t, s, 0, "02:01")
	w.expect(t)
	status := s.heartbeat()
	if status.Message != "Running. Problems: 2" || len(status.Status.Warnings) != 2 || status.Status.LastUploaded.IsZero() || !status.Status.LastVerified.IsZero() || !status.Status.NextBackup.Equal(w.clock.Truncate(24*time.Hour).Add(26*time.Hour)) {
		t.Errorf("the heartbeat is %+v %+v", status, status.Status)
	}
	w.at(t, s, 1, "02:00")
	w.expect(t, "warning: guest 103 will be skipped", "failed: Guest 101", "uploaded: Guest 102", "failed: Guest 103")
	w.counts(t, 101, 2, 0)
	w.counts(t, 102, 1, 2)

	w.server.OnBackup(func(server *fakeproxmox.Server, guest int) { server.Write(guest, fakeproxmox.Content(guest)) })
	w.at(t, s, 1, "02:00")
	w.expect(t, "uploaded: Guest 101", "uploaded: Guest 102", "failed: Guest 103")
	w.counts(t, 101, 1, 1)
	if problems := s.heartbeat().Status.Problems; len(problems) != 1 {
		t.Errorf("the heartbeat lists %q", problems)
	}
}

func (w *world) breakStorage(t *testing.T) func() {
	t.Helper()
	aside := w.stored + ".aside"
	if err := os.Rename(w.stored, aside); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(w.stored, w.stored); err != nil {
		t.Fatal(err)
	}
	return func() {
		if err := os.Remove(w.stored); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(aside, w.stored); err != nil {
			t.Fatal(err)
		}
	}
}

func TestStorageOutage(t *testing.T) {
	t.Parallel()
	w := newWorld(t, two)
	s := w.begin(t)
	w.at(t, s, 1, "02:00")
	w.take()
	repair := w.breakStorage(t)
	w.at(t, s, 1, "02:00")
	w.expect(t, "failed: Guest 101: not offsite: ", "failed: Guest 102: not offsite: ")
	w.counts(t, 101, 2, 2)
	w.at(t, s, 0, "02:59")
	w.at(t, s, 0, "03:00")
	w.expect(t)
	w.at(t, s, 1, "02:00")
	w.expect(t, "failed: Guest 101: not offsite: ", "failed: Guest 102: not offsite: ")
	w.counts(t, 101, 3, 3)
	w.server.OnBackup(func(server *fakeproxmox.Server, guest int) { server.Write(guest, nil) })
	w.at(t, s, 1, "02:00")
	w.expect(t, "failed: Guest 101: no checked backup", "failed: Guest 102: no checked backup")
	repair()
	w.at(t, s, 0, "03:00")
	w.expect(t, "uploaded: Guest 102", "uploaded: Guest 101")
	if problems := s.heartbeat().Status.Problems; len(problems) != 2 || !strings.Contains(problems[0], "no checked backup") {
		t.Errorf("the heartbeat lists %q", problems)
	}
	w.server.OnBackup(func(server *fakeproxmox.Server, guest int) { server.Write(guest, fakeproxmox.Content(guest)) })
	w.at(t, s, 1, "02:00")
	w.expect(t, "uploaded: Guest 101", "uploaded: Guest 102")
	w.counts(t, 101, 1, 3)
	w.counts(t, 102, 1, 3)
	if files := localrclone.Files(t, w.stored); len(files) != 7 {
		t.Errorf("the storage holds %d files", len(files))
	}
	if problems := s.heartbeat().Status.Problems; len(problems) != 0 {
		t.Errorf("the heartbeat lists %q", problems)
	}
}

func TestChangedLocalCopyIsNotUploaded(t *testing.T) {
	t.Parallel()
	w := newWorld(t, two)
	s := w.begin(t)
	w.take()
	repair := w.breakStorage(t)
	w.at(t, s, 1, "02:00")
	w.take()
	repair()
	path := filepath.Join(w.server.Folder, w.locals(101)[0])
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	data[len(data)/2] ^= 1
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	w.at(t, s, 0, "03:00")
	w.expect(t, "uploaded: Guest 102")
	if record := w.copies(t, 101)[0]; !record.Damaged || !record.Uploaded.IsZero() {
		t.Errorf("recorded %+v", record)
	}
	w.at(t, s, 0, "05:00")
	w.expect(t)
	w.at(t, s, 1, "02:00")
	w.expect(t, "uploaded: Guest 101", "uploaded: Guest 102")
	w.counts(t, 101, 1, 1)
}

func TestProxmoxOutage(t *testing.T) {
	t.Parallel()
	w := newWorld(t, two)
	s := w.begin(t)
	w.take()
	w.server.Fail("/nodes", 500, 500)
	w.at(t, s, 1, "02:00")
	w.expect(t, "failed: Backups are on hold, because a check of Proxmox failed")
	w.at(t, s, 0, "02:14")
	w.at(t, s, 0, "02:15")
	w.expect(t)
	if sent := w.server.Backups(); len(sent) != 0 {
		t.Errorf("started %v", sent)
	}
	w.at(t, s, 0, "02:30")
	w.expect(t, "uploaded: Guest 101", "uploaded: Guest 102")
}

func TestGuestsComeAndGo(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "\n[[guest]]\nid = 103\nallow_suspend = true\n")
	s := w.begin(t)
	w.at(t, s, 1, "02:00")
	w.take()
	w.server.Answer("/nodes/pve/lxc", []fakeproxmox.Object{{"vmid": 102}, {"vmid": 104}})
	granted := fakeproxmox.Object{"VM.Audit": 1, "VM.Backup": 1}
	w.server.Answer("/access/permissions?path=/vms/104", fakeproxmox.Object{"/vms/104": granted})
	w.server.Answer("/nodes/pve/lxc/104/feature?feature=snapshot", fakeproxmox.Object{"hasFeature": 1})
	w.at(t, s, 1, "02:00")
	w.expect(t, "warning: Guest 103 is no longer backed up", "warning: a [[guest]] section names guest 103", "uploaded: Guest 101", "uploaded: Guest 102", "uploaded: Guest 104")
	w.counts(t, 103, 1, 1)
}

func TestReusedGuestID(t *testing.T) {
	t.Parallel()
	w := newWorld(t, two+"\n[retention]\nkeep_last = 1\n\n[file_integrity]\ndownload_after_upload = true\n")
	s := w.begin(t)
	w.at(t, s, 1, "02:00")
	w.expect(t, "warning: offsite-dump", "verified: Guest 101", "verified: Guest 102")
	w.server.Answer("/cluster/resources?type=vm", []fakeproxmox.Object{{"vmid": 101, "uid": "cccccccccccccccccccc"}, {"vmid": 102, "uid": "bbbbbbbbbbbbbbbbbbbb"}})
	w.at(t, s, 1, "02:00")
	w.expect(t, "warning: Guest 101 is now a different guest", "verified: Guest 101", "verified: Guest 102")
	w.at(t, s, 1, "02:00")
	w.expect(t, "verified: Guest 101", "verified: Guest 102")
	w.counts(t, 101, 2, 2)
	w.counts(t, 102, 1, 1)
}

func TestLocalCleanupLeavesOtherBackupsAlone(t *testing.T) {
	t.Parallel()
	w := newWorld(t, two+"\n[retention]\nkeep_local = 2\n")
	manual := w.server.Write(101, fakeproxmox.Content(101))
	s := w.begin(t)
	w.at(t, s, 1, "02:00")
	protected := w.locals(101)[1]
	w.server.Archives()[1]["protected"] = 1
	for range 4 {
		w.at(t, s, 1, "02:00")
	}
	if got := w.locals(101); len(got) != 4 || got[0] != manual || got[1] != protected {
		t.Errorf("kept %q", got)
	}
	w.counts(t, 102, 2, 5)
	for _, request := range w.server.Backups() {
		if request.Get("remove") != "0" || request.Has("prune-backups") {
			t.Errorf("asked Proxmox to prune: %v", request)
		}
	}
}

func TestVerificationRun(t *testing.T) {
	bin := t.TempDir()
	broken := filepath.Join(bin, "broken")
	script := "#!/bin/sh\n[ -e '" + broken + "' ] && echo '2026/12/22 02:00:00 ERROR : no internet' >&2 && exit 1\nexec '" + localrclone.Program(t) + "' \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, "rclone"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	w := newWorld(t, two+"\n[file_integrity]\nfull_download_schedule = \"0 4 * * *\"\nmax_age = \"2d\"\n")
	s := w.begin(t)
	w.at(t, s, 1, "02:00")
	size := w.copies(t, 101)[0].Size
	w.settings.FileIntegrity.MaxPerRun = size + size/2
	w.take()
	w.at(t, s, 0, "04:00")
	w.expect(t, "verified: Guest 1")
	w.at(t, s, 0, "04:01")
	w.expect(t)
	w.settings.FileIntegrity.MaxPerRun = 0
	if err := os.WriteFile(broken, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	w.at(t, s, 1, "04:00")
	w.expect(t, "failed: Guest 101: not offsite: rclone copy failed: no internet", "failed: Guest 102: not offsite", "failed: Guest 10")
	if err := os.Remove(broken); err != nil {
		t.Fatal(err)
	}
	w.at(t, s, 0, "05:00")
	w.expect(t, "uploaded: Guest 102", "uploaded: Guest 101", "verified: Guest", "verified: Guest", "verified: Guest")
	for _, file := range localrclone.Files(t, w.stored) {
		if err := os.Truncate(file, 40); err != nil {
			t.Fatal(err)
		}
	}
	w.at(t, s, 1, "04:00")
	w.at(t, s, 1, "04:00")
	if got := w.take(); strings.Count(got, "is damaged") < 2 {
		t.Errorf("got the reports\n%s", got)
	}
}

func TestStaleCopiesAreReported(t *testing.T) {
	t.Parallel()
	w := newWorld(t, two+"\n[file_integrity]\nfull_download_schedule = \"0 4 * * *\"\nmax_age = \"2d\"\nmax_per_run = \"1K\"\n")
	w.settings.FileIntegrity.MaxPerRun = 1
	s := w.begin(t)
	w.at(t, s, 1, "02:00")
	w.at(t, s, 1, "05:00")
	w.take()
	w.at(t, s, 1, "05:00")
	w.expect(t, "failed: 2 offsite copies have not been verified for longer than", "uploaded: Guest 101", "uploaded: Guest 102")
	w.at(t, s, 0, "06:00")
	w.expect(t)
}

func TestRestartCatchesUp(t *testing.T) {
	t.Parallel()
	w := newWorld(t, two)
	s := w.begin(t)
	w.take()
	w.at(t, s, 0, "13:00")
	w.clock = w.clock.AddDate(0, 0, 3)
	s = w.begin(t)
	settle(t.Context(), s)
	w.expect(t, "uploaded: Guest 101", "uploaded: Guest 102")
	settle(t.Context(), w.begin(t))
	w.expect(t)
}

func TestInterruptedBackup(t *testing.T) {
	t.Parallel()
	w := newWorld(t, two)
	s := w.begin(t)
	w.take()
	ctx, cancel := context.WithCancel(t.Context())
	w.server.OnBackup(func(server *fakeproxmox.Server, guest int) {
		cancel()
		server.Write(guest, fakeproxmox.Content(guest))
	})
	w.clock = w.clock.AddDate(0, 0, 1)
	settle(ctx, s)
	w.expect(t)
	w.server.OnBackup(func(server *fakeproxmox.Server, guest int) { server.Write(guest, fakeproxmox.Content(guest)) })
	s = w.begin(t)
	settle(t.Context(), s)
	w.expect(t, "failed: Guest 101: the service stopped during the last backup", "uploaded: Guest 102")
	w.at(t, s, 1, "02:00")
	w.expect(t, "uploaded: Guest 101", "uploaded: Guest 102")
	w.counts(t, 101, 1, 1)
}

func TestUnusableState(t *testing.T) {
	t.Parallel()
	w := newWorld(t, two)
	s := w.begin(t)
	w.at(t, s, 1, "02:00")
	w.take()
	broken := filepath.Join(offsite.RecordsFolder(w.settings), "broken.json")
	if err := os.WriteFile(broken, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	w.at(t, s, 1, "02:00")
	w.expect(t, "uploaded: Guest 101", "failed: Guest 101: old backups were not all cleaned up", "uploaded: Guest 102", "failed: Guest 102: old backups", "failed: Backups or checks are on hold")
	w.localCount(t, 101, 2)
	if problems := s.heartbeat().Status.Problems; len(problems) != 3 || !strings.Contains(problems[2], "broken.json is damaged") {
		t.Errorf("the heartbeat lists %q", problems)
	}
	if err := os.WriteFile(filepath.Join(w.settings.StatePath, "schedule.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	w.at(t, s, 1, "02:00")
	if sent := w.server.Backups(); len(sent) != 4 {
		t.Errorf("started %d backups", len(sent))
	}
}

func (w *world) localCount(t *testing.T, guest, locals int) {
	t.Helper()
	if got := len(w.locals(guest)); got != locals {
		t.Errorf("guest %d has %d local copies, want %d", guest, got, locals)
	}
}

func TestRunReportsAndStops(t *testing.T) {
	t.Parallel()
	w := newWorld(t, two)
	s := w.open(t)
	s.settings.Webhook.Heartbeat = 10 * time.Millisecond
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		s.Run(ctx)
		close(done)
	}()
	deadline := time.Now().Add(20 * time.Second)
	for !strings.Contains(w.peek(), "heartbeat: Running. Problems: 0") && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	<-done
	if got := w.take(); !strings.Contains(got, "started: Started. Guests to back up: 2\nheartbeat: Running. Problems: 0") {
		t.Errorf("got the reports\n%s", got)
	}
}

func (w *world) peek() string {
	w.mutex.Lock()
	reports := slices.Clone(w.reports)
	w.mutex.Unlock()
	text := w.take()
	w.mutex.Lock()
	defer w.mutex.Unlock()
	w.reports = append(reports, w.reports...)
	return text
}

func TestLockIsExclusive(t *testing.T) {
	folder := t.TempDir()
	unlock, err := Lock(t.Context(), folder, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	if _, err := Lock(ctx, folder, cancel); err == nil {
		t.Error("the lock was given twice")
	}
	unlock()
	if unlock, err = Lock(t.Context(), folder, nil); err != nil {
		t.Fatal(err)
	}
	unlock()
}

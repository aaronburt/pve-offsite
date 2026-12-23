package backup

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/aaronburt/pve-offsite/internal/config"
	"github.com/aaronburt/pve-offsite/internal/fakeproxmox"
)

type object = fakeproxmox.Object

func settings(t *testing.T, server *fakeproxmox.Server, extra string) *config.Config {
	t.Helper()
	rclone, err := filepath.Abs("../config/testdata/rclone.conf")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	fingerprint := sha256.Sum256(server.Certificate().Raw)
	text := `[proxmox]
url = "` + server.URL + `"
token_id = "offsite@pve!backup"
token_secret = "${TEST_PVE_TOKEN}"
fingerprint = "` + colons(fingerprint[:]) + `"

[destination]
remote = "encrypted:"
rclone_config = "` + rclone + `"

[state]
path = "` + dir + `"

[backup]
storage = "offsite-dump"
path = "` + server.Folder + `"
` + extra
	t.Setenv("TEST_PVE_TOKEN", "marker")
	path := filepath.Join(dir, "config.toml")
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	loaded, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	return loaded
}

func colons(digest []byte) string {
	var pairs []string
	for _, value := range digest {
		pairs = append(pairs, hex.EncodeToString([]byte{value}))
	}
	return strings.Join(pairs, ":")
}

func ready(t *testing.T, server *fakeproxmox.Server, extra string) *Runner {
	t.Helper()
	runner, err := Prepare(t.Context(), settings(t, server, extra))
	if err != nil {
		t.Fatal(err)
	}
	runner.interval, runner.patience, runner.arrival = time.Millisecond, 200*time.Millisecond, 50*time.Millisecond
	return runner
}

func (r *Runner) guest(id int) Guest {
	return r.Guests[slices.IndexFunc(r.Guests, func(guest Guest) bool { return guest.ID == id })]
}

func expect(t *testing.T, err error, text string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), text) {
		t.Errorf("got the error %v, want one containing %q", err, text)
	}
	if err != nil && strings.Contains(err.Error(), "marker") {
		t.Errorf("the error shows the token secret: %s", err)
	}
}

func TestPrepareChoosesGuests(t *testing.T) {
	for extra, want := range map[string][]int{
		"":                                       {101, 102, 103},
		"exclude = [102]":                        {101, 103},
		"guests = [103, 101]":                    {101, 103},
		"\n[[guest]]\nid = 103\nkeep_last = 2":   {101, 102, 103},
		"exclude = [101]\n[[guest]]\nid = 101\n": {102, 103},
		"allow_suspend = true\nguests = [102, 103]": {102, 103},
	} {
		runner := ready(t, fakeproxmox.New(t), extra)
		var ids []int
		for _, guest := range runner.Guests {
			ids = append(ids, guest.ID)
		}
		if !slices.Equal(ids, want) || runner.Node != "pve" {
			t.Errorf("%q chose %v on %s", extra, ids, runner.Node)
		}
	}
}

func TestPrepareWarns(t *testing.T) {
	server := fakeproxmox.New(t)
	runner := ready(t, server, "")
	if len(runner.Warnings) != 2 || !strings.Contains(runner.Warnings[0], "no backups yet") || !strings.Contains(runner.Warnings[1], "guest 103 will be skipped") {
		t.Errorf("got the warnings %q", runner.Warnings)
	}
	server.Write(101, fakeproxmox.Content(101))
	runner = ready(t, server, "allow_suspend = true\n[[guest]]\nid = 102\nallow_suspend = false")
	if len(runner.Warnings) != 0 {
		t.Errorf("got the warnings %q", runner.Warnings)
	}
}

func TestPrepareRejects(t *testing.T) {
	storage := func(changes object) []object {
		entry := object{"storage": "offsite-dump", "type": "dir", "content": "backup", "active": 1, "avail": 1 << 40}
		for key, value := range changes {
			entry[key] = value
		}
		return []object{entry}
	}
	for name, test := range map[string]struct {
		extra, path string
		answer      any
		want        string
	}{
		"several nodes":     {"", "/nodes", []object{{"node": "pve"}, {"node": "other"}}, "proxmox.node must be set"},
		"unknown guest":     {"guests = [101, 999]", "", nil, "backup.guests names guest 999"},
		"unknown exclusion": {"exclude = [999]", "", nil, "backup.exclude names guest 999"},
		"unknown override":  {"\n[[guest]]\nid = 999", "", nil, "a [[guest]] section names guest 999"},
		"nothing to do":     {"exclude = [101, 102, 103]", "", nil, "there are no guests to back up"},
		"hidden storage":    {"", "/nodes/pve/storage", []object{}, "is not on node pve, or the token does not have"},
		"offline storage":   {"", "/nodes/pve/storage", storage(object{"active": 0}), "is disabled or offline"},
		"backup server":     {"", "/nodes/pve/storage", storage(object{"type": "pbs"}), "must be a folder"},
		"no backup content": {"", "/nodes/pve/storage", storage(object{"content": "iso"}), "must be a folder"},
		"shared with disks": {"", "/nodes/pve/storage", storage(object{"content": "backup,images"}), "can also hold guest disks"},
		"retention rule":    {"", "/nodes/pve/vzdump/defaults?storage=offsite-dump", object{"prune-backups": "keep-last=3"}, "has the retention rule keep-last=3"},
		"no space right":    {"", "/access/permissions?path=/storage/offsite-dump", object{}, "the token needs Datastore.AllocateSpace on /storage/offsite-dump"},
		"no backup right":   {"", "/access/permissions?path=/vms/102", object{"/vms/102": object{"VM.Audit": 1}}, "the token needs VM.Backup on /vms/102"},
		"dangerous rights": {"", "/access/permissions", object{
			"/":    object{"Sys.Audit": 1, "Sys.Modify": 1, "VM.PowerMgmt": 1},
			"/vms": object{"Sys.Audit": 1, "Sys.Modify": 1, "VM.PowerMgmt": 1},
		}, "the token has rights it must not have on /, /vms: Sys.Modify, VM.PowerMgmt"},
		"space elsewhere": {"", "/access/permissions", object{"/storage": object{"Datastore.AllocateSpace": 1}}, "rights it must not have on /storage: Datastore.AllocateSpace"},
	} {
		t.Run(name, func(t *testing.T) {
			server := fakeproxmox.New(t)
			if test.path != "" {
				server.Answer(test.path, test.answer)
			}
			_, err := Prepare(t.Context(), settings(t, server, test.extra))
			expect(t, err, test.want)
		})
	}
}

func TestPrepareListsEveryProblem(t *testing.T) {
	server := fakeproxmox.New(t)
	server.Answer("/access/permissions?path=/vms/101", object{})
	_, err := Prepare(t.Context(), settings(t, server, "exclude = [998, 999]"))
	problems, isList := err.(config.Problems)
	if !isList || len(problems) != 4 {
		t.Errorf("got %v", err)
	}
}

func TestPrepareChecksTheNode(t *testing.T) {
	server := fakeproxmox.New(t)
	loaded := settings(t, server, "")
	loaded.Proxmox.Node = "other"
	_, err := Prepare(t.Context(), loaded)
	expect(t, err, "Proxmox has no node with that name")
}

func TestPrepareChecksTheFolder(t *testing.T) {
	server := fakeproxmox.New(t)
	name := server.Write(101, fakeproxmox.Content(101))
	if err := os.Truncate(filepath.Join(server.Folder, name), 5); err != nil {
		t.Fatal(err)
	}
	_, err := Prepare(t.Context(), settings(t, server, ""))
	expect(t, err, "backup.path does not match the storage offsite-dump")
	if err := os.Remove(filepath.Join(server.Folder, name)); err != nil {
		t.Fatal(err)
	}
	_, err = Prepare(t.Context(), settings(t, server, ""))
	expect(t, err, "backup.path does not match the storage offsite-dump")
}

func TestPrepareChecksTheConnection(t *testing.T) {
	server := fakeproxmox.New(t)
	loaded := settings(t, server, "")
	loaded.Proxmox.Fingerprint = bytes.Repeat([]byte{1}, sha256.Size)
	_, err := Prepare(t.Context(), loaded)
	expect(t, err, "does not match proxmox.fingerprint")

	loaded.Proxmox.Fingerprint = nil
	_, err = Prepare(t.Context(), loaded)
	expect(t, err, "certificate is not trusted")

	loaded = settings(t, server, "")
	loaded.Proxmox.TokenID = "offsite@pve!other"
	_, err = Prepare(t.Context(), loaded)
	expect(t, err, "the API token was refused")

	loaded = settings(t, server, "")
	server.Close()
	_, err = Prepare(t.Context(), loaded)
	expect(t, err, "Proxmox can't be reached")
}

func TestBackup(t *testing.T) {
	server := fakeproxmox.New(t)
	server.Write(101, fakeproxmox.Content(101))
	server.Log = []string{"INFO: exclude disk 'scsi1' (backup=no)", "INFO: status = running", "WARN: example"}
	runner := ready(t, server, "")
	for _, id := range []int{101, 102} {
		archive, err := runner.Backup(t.Context(), runner.guest(id))
		if err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(archive.Path)
		if err != nil {
			t.Fatal(err)
		}
		digest := sha256.Sum256(data)
		if archive.Guest != id || archive.SHA256 != hex.EncodeToString(digest[:]) || archive.Size != int64(len(data)) || archive.Created.IsZero() {
			t.Errorf("guest %d gave %+v", id, archive)
		}
		if !slices.Equal(archive.Notes, []string{"exclude disk 'scsi1' (backup=no)", "example"}) {
			t.Errorf("got the notes %q", archive.Notes)
		}
	}
	want := url.Values{"vmid": {"101"}, "storage": {"offsite-dump"}, "mode": {"snapshot"}, "compress": {"zstd"}, "remove": {"0"}, "notes-template": {"pve-offsite aaaaaaaaaaaaaaaaaaaa"}}
	if sent := server.Backups(); len(sent) != 2 || !reflect.DeepEqual(sent[0], want) {
		t.Errorf("sent %v", sent)
	}
}

func TestBackupNeverPausesWithoutPermission(t *testing.T) {
	server := fakeproxmox.New(t)
	runner := ready(t, server, "")
	_, err := runner.Backup(t.Context(), runner.guest(103))
	expect(t, err, "would pause it")

	server.Answer("/nodes/pve/lxc/102/feature?feature=snapshot", object{"hasFeature": 0})
	_, err = runner.Backup(t.Context(), runner.guest(102))
	expect(t, err, "would pause it")

	server.Fail("/nodes/pve/lxc/102/feature?feature=snapshot", http.StatusInternalServerError)
	_, err = runner.Backup(t.Context(), runner.guest(102))
	expect(t, err, "500 Internal Server Error; vmid: example reason")
	if sent := server.Backups(); len(sent) != 0 {
		t.Fatalf("started %v", sent)
	}

	runner = ready(t, server, "\n[[guest]]\nid = 103\nallow_suspend = true")
	if _, err := runner.Backup(t.Context(), runner.guest(103)); err != nil {
		t.Error(err)
	}
}

func TestBackupNeedsSpace(t *testing.T) {
	server := fakeproxmox.New(t)
	server.Write(101, fakeproxmox.Content(101))
	runner := ready(t, server, "")
	server.Answer("/nodes/pve/storage", []object{{"storage": "offsite-dump", "active": 1, "avail": 10}})
	_, err := runner.Backup(t.Context(), runner.guest(101))
	expect(t, err, "MiB free")
	server.Answer("/nodes/pve/storage", []object{})
	_, err = runner.Backup(t.Context(), runner.guest(101))
	expect(t, err, "disabled, offline")
	if sent := server.Backups(); len(sent) != 0 {
		t.Errorf("started %v", sent)
	}
}

func TestBackupSurvivesInterruptions(t *testing.T) {
	server := fakeproxmox.New(t)
	runner := ready(t, server, "")
	task := "/nodes/pve/tasks/UPID:pve:0000A1B2:00C3D4E5:6766F0A0:vzdump:101:offsite@pve!backup:"
	server.Fail(task+"/status", 0, 595, 401, 0, 500)
	server.Fail(task+"/log?limit=50000", 500)
	server.Fail("/nodes/pve/storage/offsite-dump/content?content=backup&vmid=101", 0, 500)
	if _, err := runner.Backup(t.Context(), runner.guest(101)); err != nil {
		t.Error(err)
	}
	if sent := server.Backups(); len(sent) != 1 {
		t.Errorf("started %d backups", len(sent))
	}
}

func TestBackupReportsFailure(t *testing.T) {
	damage := func(change func([]byte) []byte) func(*fakeproxmox.Server, int) {
		return func(s *fakeproxmox.Server, guest int) {
			s.WriteRaw(guest, change(fakeproxmox.Compress(fakeproxmox.Content(guest))))
		}
	}
	for name, test := range map[string]struct {
		change func(*fakeproxmox.Server)
		want   string
	}{
		"not started": {func(s *fakeproxmox.Server) { s.Answer("/nodes/pve/vzdump", "OK") }, "did not start a backup"},
		"refused":     {func(s *fakeproxmox.Server) { s.Fail("/nodes/pve/vzdump", 403) }, "Proxmox answered 403 Forbidden"},
		"failed task": {func(s *fakeproxmox.Server) {
			s.Result = "job errors"
			s.Log = []string{"ERROR: Backup of VM 101 failed - no space"}
		}, "(job errors): Backup of VM 101 failed - no space"},
		"no result":  {func(s *fakeproxmox.Server) { s.Result = "" }, "the backup failed in Proxmox"},
		"no archive": {func(s *fakeproxmox.Server) { s.OnBackup(func(*fakeproxmox.Server, int) {}) }, "0 new archives match"},
		"someone else's": {func(s *fakeproxmox.Server) {
			s.OnBackup(func(s *fakeproxmox.Server, guest int) { s.Write(guest, nil); s.Log = nil })
		}, "0 new archives match"},
		"not in folder": {func(s *fakeproxmox.Server) {
			s.OnBackup(func(s *fakeproxmox.Server, guest int) {
				os.Remove(filepath.Join(s.Folder, s.Write(guest, fakeproxmox.Content(guest))))
			})
		}, "a backup can't be read; check that backup.path"},
		"flipped bit": {func(s *fakeproxmox.Server) {
			s.OnBackup(damage(func(data []byte) []byte { data[len(data)-1] ^= 1; return data }))
		}, "failed its check: it can't be unpacked"},
		"cut short": {func(s *fakeproxmox.Server) {
			s.OnBackup(damage(func(data []byte) []byte { return data[:len(data)-8] }))
		}, "failed its check: it can't be unpacked"},
		"extra data": {func(s *fakeproxmox.Server) {
			s.OnBackup(damage(func(data []byte) []byte { return append(data, "extra data"...) }))
		}, "failed its check: it can't be unpacked"},
		"not compressed": {func(s *fakeproxmox.Server) {
			s.OnBackup(damage(func([]byte) []byte { return fakeproxmox.Content(101) }))
		}, "it is not a zstd file"},
		"no checksum": {func(s *fakeproxmox.Server) {
			s.OnBackup(damage(func([]byte) []byte {
				return fakeproxmox.Compress(fakeproxmox.Content(101), zstd.WithEncoderCRC(false))
			}))
		}, "it has no zstd checksum"},
		"wrong content": {func(s *fakeproxmox.Server) {
			s.OnBackup(func(s *fakeproxmox.Server, guest int) { s.Write(guest, fakeproxmox.Content(102)) })
		}, "it does not start like a Proxmox backup"},
		"empty": {func(s *fakeproxmox.Server) {
			s.OnBackup(func(s *fakeproxmox.Server, guest int) { s.Write(guest, nil) })
		}, "failed its check"},
	} {
		t.Run(name, func(t *testing.T) {
			server := fakeproxmox.New(t)
			runner := ready(t, server, "")
			test.change(server)
			archive, err := runner.Backup(t.Context(), runner.guest(101))
			expect(t, err, test.want)
			if archive != nil {
				t.Errorf("returned the archive %+v", archive)
			}
		})
	}
}

func TestBackupStopsWaiting(t *testing.T) {
	server := fakeproxmox.New(t)
	server.PollsLeft = 1 << 30
	runner := ready(t, server, "")
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	_, err := runner.Backup(ctx, runner.guest(101))
	if err == nil || ctx.Err() == nil {
		t.Errorf("got %v", err)
	}
}

func TestBackupReportsAnUncertainStart(t *testing.T) {
	server := fakeproxmox.New(t)
	runner := ready(t, server, "")
	server.Answer("/nodes/pve/vzdump", func() {})
	_, err := runner.Backup(t.Context(), runner.guest(101))
	expect(t, err, "it may be running anyway")
}

func TestDelete(t *testing.T) {
	server := fakeproxmox.New(t)
	manual := server.Write(101, fakeproxmox.Content(101))
	runner := ready(t, server, "")
	for range 3 {
		if _, err := runner.Backup(t.Context(), runner.guest(101)); err != nil {
			t.Fatal(err)
		}
	}
	server.Archives()[1]["protected"] = 1
	locals, err := runner.Locals(t.Context(), 101)
	if err != nil || len(locals) != 2 || locals[0].created < locals[1].created || locals[0].Identity != "aaaaaaaaaaaaaaaaaaaa" {
		t.Fatalf("found %+v: %v", locals, err)
	}
	if err := runner.Delete(t.Context(), locals[1]); err != nil {
		t.Fatal(err)
	}
	if got := server.Deletions(); !slices.Equal(got, []string{locals[1].Name}) || got[0] == manual {
		t.Errorf("deleted %q", got)
	}
	expect(t, runner.Delete(t.Context(), locals[1]), "Proxmox answered 500")

	task := "UPID:pve:0000A1B2:00C3D4E5:6766F0A0:imgdel:101:offsite@pve!backup:"
	server.Answer("/nodes/pve/storage/offsite-dump/content/"+locals[0].volume+"?delay=30", task)
	server.Answer("/nodes/pve/tasks/"+task+"/status", object{"status": "stopped", "exitstatus": "removing archive failed"})
	expect(t, runner.Delete(t.Context(), locals[0]), "deleting it failed in Proxmox: removing archive failed")
}

func TestRefreshToleratesMissingGuests(t *testing.T) {
	server := fakeproxmox.New(t)
	settings := settings(t, server, "guests = [101, 999]")
	runner, err := Refresh(t.Context(), settings)
	if err != nil || len(runner.Guests) != 1 || !strings.Contains(strings.Join(runner.Warnings, "\n"), "backup.guests names guest 999") {
		t.Errorf("got %+v: %v", runner, err)
	}
	server.Answer("/access/permissions?path=/vms/101", object{})
	_, err = Refresh(t.Context(), settings)
	expect(t, err, "the token needs VM.Audit on /vms/101")
}

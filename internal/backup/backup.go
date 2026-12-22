package backup

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/aaronburt/pve-offsite/internal/proxmox"
)

const (
	needsPause = "it can't be snapshotted, so a backup would pause it; set allow_suspend = true to permit that"
	label      = "pve-offsite"
)

var (
	failureLine = regexp.MustCompile(`^ERROR: (.+)`)
	noteLine    = regexp.MustCompile(`^(?:WARN\w*|INFO): (.*)`)
	noteworthy  = regexp.MustCompile(`^WARN|^INFO: (exclud|trying )`)
)

type Archive struct {
	Guest    int
	Identity string
	Volume   string
	Path     string
	Size     int64
	SHA256   string
	Created  time.Time
	Notes    []string
}

type Local struct {
	Name     string
	Identity string
	volume   string
	created  int64
}

func (r *Runner) Backup(ctx context.Context, guest Guest) (*Archive, error) {
	pausing, err := r.wouldPause(ctx, guest)
	if err != nil {
		return nil, err
	}
	if pausing {
		return nil, errors.New("skipped: " + needsPause)
	}
	earlier, err := r.client.Archives(ctx, r.Node, r.storage, guest.ID)
	if err != nil {
		return nil, err
	}
	if err := r.checkSpace(ctx, earlier); err != nil {
		return nil, err
	}
	identity, err := r.client.Identity(ctx, guest.ID)
	if err != nil {
		return nil, err
	}
	task, err := r.client.StartBackup(ctx, r.Node, r.storage, guest.ID, strings.TrimSpace(label+" "+identity))
	var refused *proxmox.Refusal
	if err != nil && !errors.As(err, &refused) {
		return nil, fmt.Errorf("Proxmox did not confirm the backup, so it may be running anyway: %w", err)
	}
	if err != nil {
		return nil, err
	}
	result, err := r.wait(ctx, task)
	if err != nil {
		return nil, err
	}
	var log []string
	err = r.keepTrying(ctx, r.patience, func() (err error) {
		log, err = r.client.TaskLog(ctx, r.Node, task)
		return err
	})
	if err != nil {
		return nil, err
	}
	if result != "OK" && !strings.HasPrefix(result, "WARNINGS") {
		return nil, fmt.Errorf("the backup failed in Proxmox (%s): %s", result, strings.Join(matches(failureLine, log), "; "))
	}
	created, err := r.find(ctx, guest.ID, earlier, log)
	if err != nil {
		return nil, err
	}
	archive := &Archive{
		Guest:    guest.ID,
		Identity: identity,
		Volume:   created.Volume,
		Path:     filepath.Join(r.folder, created.Name),
		Size:     created.Size,
		Created:  time.Unix(created.Created, 0),
	}
	for _, line := range log {
		if noteworthy.MatchString(line) {
			archive.Notes = append(archive.Notes, matches(noteLine, []string{line})...)
		}
	}
	if err := r.keepTrying(ctx, r.arrival, func() error { return arrived(archive) }); err != nil {
		return nil, err
	}
	archive.SHA256, err = examine(ctx, archive.Path, archive.Size, guest.Kind)
	if err != nil {
		return nil, fmt.Errorf("the archive %s failed its check: %w", archive.Path, err)
	}
	return archive, nil
}

func (r *Runner) Locals(ctx context.Context, guest int) ([]Local, error) {
	listed, err := r.client.Archives(ctx, r.Node, r.storage, guest)
	var locals []Local
	for _, archive := range listed {
		mark, identity, _ := strings.Cut(archive.Note, " ")
		if mark == label && !archive.Protected {
			locals = append(locals, Local{archive.Name, identity, archive.Volume, archive.Created})
		}
	}
	slices.SortFunc(locals, func(a, b Local) int {
		return cmp.Or(cmp.Compare(b.created, a.created), cmp.Compare(b.Name, a.Name))
	})
	return locals, err
}

func (r *Runner) Delete(ctx context.Context, local Local) error {
	task, err := r.client.DeleteArchive(ctx, r.Node, r.storage, local.volume)
	if err != nil || task == "" {
		return err
	}
	result, err := r.wait(ctx, task)
	if err == nil && result != "OK" && !strings.HasPrefix(result, "WARNINGS") {
		err = fmt.Errorf("deleting it failed in Proxmox: %s", result)
	}
	return err
}

func (r *Runner) wouldPause(ctx context.Context, guest Guest) (bool, error) {
	if guest.Kind != proxmox.Container || guest.Template || guest.AllowSuspend {
		return false, nil
	}
	possible, err := r.client.CanSnapshot(ctx, r.Node, guest.ID)
	return !possible, err
}

func (r *Runner) checkSpace(ctx context.Context, earlier []proxmox.Archive) error {
	storage, err := r.client.Storage(ctx, r.Node, r.storage)
	if err != nil {
		return err
	}
	if storage == nil || !storage.Active {
		return fmt.Errorf("the storage %s is disabled, offline or no longer visible to the token", r.storage)
	}
	var newest proxmox.Archive
	for _, archive := range earlier {
		if archive.Created >= newest.Created {
			newest = archive
		}
	}
	if storage.Available < newest.Size {
		return fmt.Errorf("the storage %s has %d MiB free, but this guest's last backup took %d MiB", r.storage, storage.Available>>20, newest.Size>>20)
	}
	return nil
}

func (r *Runner) wait(ctx context.Context, id string) (string, error) {
	for {
		var task proxmox.Task
		err := r.keepTrying(ctx, r.patience, func() (err error) {
			task, err = r.client.Task(ctx, r.Node, id)
			return err
		})
		if err != nil {
			return "", fmt.Errorf("lost track of the task, which Proxmox may still finish: %w", err)
		}
		if !task.Running {
			return task.Result, nil
		}
		if err := pause(ctx, r.interval); err != nil {
			return "", fmt.Errorf("stopped waiting for the task, which Proxmox will still finish: %w", err)
		}
	}
}

func (r *Runner) find(ctx context.Context, guest int, earlier []proxmox.Archive, log []string) (proxmox.Archive, error) {
	var created []proxmox.Archive
	err := r.keepTrying(ctx, r.patience, func() error {
		listed, err := r.client.Archives(ctx, r.Node, r.storage, guest)
		created = slices.DeleteFunc(listed, func(archive proxmox.Archive) bool {
			known := slices.ContainsFunc(earlier, func(old proxmox.Archive) bool { return old.Volume == archive.Volume })
			return known || !slices.ContainsFunc(log, func(line string) bool { return strings.Contains(line, archive.Name) })
		})
		return err
	})
	if err != nil {
		return proxmox.Archive{}, err
	}
	if len(created) != 1 {
		return proxmox.Archive{}, fmt.Errorf("Proxmox reported success, but %d new archives match its log instead of 1", len(created))
	}
	return created[0], nil
}

func arrived(archive *Archive) error {
	size, err := measure(archive.Path)
	if err != nil {
		return fmt.Errorf("a backup can't be read; check that backup.path is the folder of the backup storage: %w", err)
	}
	if size != archive.Size {
		return fmt.Errorf("%s is %d bytes, but Proxmox wrote %d", archive.Path, size, archive.Size)
	}
	return nil
}

func measure(path string) (int64, error) {
	file, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer file.Close()
	details, err := file.Stat()
	if err != nil {
		return 0, err
	}
	return details.Size(), nil
}

func (r *Runner) keepTrying(ctx context.Context, patience time.Duration, attempt func() error) error {
	deadline := time.Now().Add(patience)
	for {
		err := attempt()
		if err == nil || time.Now().After(deadline) {
			return err
		}
		if stopped := pause(ctx, r.interval); stopped != nil {
			return errors.Join(stopped, err)
		}
	}
}

func pause(ctx context.Context, interval time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(interval):
		return nil
	}
}

func matches(pattern *regexp.Regexp, lines []string) []string {
	var found []string
	for _, line := range lines {
		if parts := pattern.FindStringSubmatch(line); parts != nil {
			found = append(found, parts[1])
		}
	}
	return found
}

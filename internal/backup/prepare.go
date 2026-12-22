package backup

import (
	"context"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/aaronburt/pve-offsite/internal/config"
	"github.com/aaronburt/pve-offsite/internal/proxmox"
)

const (
	auditRight  = "VM.Audit"
	backupRight = "VM.Backup"
	spaceRight  = "Datastore.AllocateSpace"
)

type Guest struct {
	proxmox.Guest
	AllowSuspend bool
}

type Runner struct {
	Node     string
	Guests   []Guest
	Warnings []string

	client   *proxmox.Client
	storage  string
	folder   string
	interval time.Duration
	patience time.Duration
	arrival  time.Duration
}

type inspection struct {
	*Runner
	settings *config.Config
	problems config.Problems
	absent   func(string, ...any)
}

func Prepare(ctx context.Context, settings *config.Config) (*Runner, error) {
	i := inspect(settings)
	i.absent = i.reject
	return i.run(ctx)
}

func Refresh(ctx context.Context, settings *config.Config) (*Runner, error) {
	i := inspect(settings)
	i.absent = i.warn
	return i.run(ctx)
}

func inspect(settings *config.Config) *inspection {
	return &inspection{settings: settings, Runner: &Runner{
		client:   proxmox.New(settings.Proxmox),
		storage:  settings.Backup.Storage,
		folder:   settings.Backup.Path,
		interval: 5 * time.Second,
		patience: 30 * time.Minute,
		arrival:  2 * time.Minute,
	}}
}

func (i *inspection) run(ctx context.Context) (*Runner, error) {
	if err := i.chooseNode(ctx); err != nil {
		return nil, err
	}
	for _, check := range []func(context.Context) error{i.checkStorage, i.checkFolder, i.chooseGuests, i.checkRights, i.checkSnapshots} {
		if err := check(ctx); err != nil {
			return nil, append(i.problems, err.Error())
		}
	}
	if len(i.problems) > 0 {
		return nil, i.problems
	}
	return i.Runner, nil
}

func (i *inspection) reject(format string, args ...any) {
	i.problems = append(i.problems, fmt.Sprintf(format, args...))
}

func (i *inspection) chooseNode(ctx context.Context) error {
	nodes, err := i.client.Nodes(ctx)
	if err != nil {
		return config.Problems{err.Error()}
	}
	i.Node = i.settings.Proxmox.Node
	if i.Node == "" && len(nodes) == 1 {
		i.Node = nodes[0]
	}
	if i.Node == "" {
		return config.Problems{"proxmox.node must be set, because Proxmox did not list exactly one node"}
	}
	if !slices.Contains(nodes, i.Node) {
		return config.Problems{fmt.Sprintf("proxmox.node is %s, but Proxmox has no node with that name", i.Node)}
	}
	return nil
}

func (i *inspection) checkStorage(ctx context.Context) error {
	storage, err := i.client.Storage(ctx, i.Node, i.storage)
	if err != nil {
		return err
	}
	if storage == nil {
		i.reject("backup.storage %s is not on node %s, or the token does not have %s on /storage/%s", i.storage, i.Node, spaceRight, i.storage)
		return nil
	}
	if !storage.Active {
		i.reject("backup.storage %s is disabled or offline", i.storage)
		return nil
	}
	if storage.Type == "pbs" || !slices.Contains(storage.Content, "backup") {
		i.reject("backup.storage %s must be a folder that Proxmox can write backups to", i.storage)
	}
	if slices.Contains(storage.Content, "images") || slices.Contains(storage.Content, "rootdir") {
		i.reject("backup.storage %s can also hold guest disks, so the token could restore a backup over a guest; use a storage only for backups", i.storage)
	}
	rule, err := i.client.KeepRule(ctx, i.Node, i.storage)
	if err != nil {
		return err
	}
	if rule != "" && !slices.Contains(strings.Split(rule, ","), "keep-all=1") {
		i.reject("backup.storage %s has the retention rule %s; set it to keep all backups, or backups fail once the limit is reached", i.storage, rule)
	}
	return nil
}

func (i *inspection) checkFolder(ctx context.Context) error {
	if len(i.problems) > 0 {
		return nil
	}
	archives, err := i.client.Archives(ctx, i.Node, i.storage, 0)
	if err != nil {
		return err
	}
	for _, archive := range archives {
		if err := arrived(&Archive{Path: filepath.Join(i.folder, archive.Name), Size: archive.Size}); err != nil {
			i.reject("backup.path does not match the storage %s: %s", i.storage, err)
			return nil
		}
	}
	if len(archives) == 0 {
		i.warn("%s has no backups yet, so it can't be confirmed that %s is its folder; the first backup will show it", i.storage, i.folder)
	}
	return nil
}

func (i *inspection) warn(format string, args ...any) {
	i.Warnings = append(i.Warnings, fmt.Sprintf(format, args...))
}

func (i *inspection) chooseGuests(ctx context.Context) error {
	visible, err := i.client.Guests(ctx, i.Node)
	if err != nil {
		return err
	}
	slices.SortFunc(visible, func(a, b proxmox.Guest) int { return a.ID - b.ID })
	wanted := i.settings.Backup
	exists := func(id int) bool {
		return slices.ContainsFunc(visible, func(guest proxmox.Guest) bool { return guest.ID == id })
	}
	var overridden []int
	for _, override := range i.settings.Guests {
		overridden = append(overridden, override.ID)
	}
	for _, list := range []struct {
		name string
		ids  []int
	}{{"backup.guests", wanted.Guests}, {"backup.exclude", wanted.Exclude}, {"a [[guest]] section", overridden}} {
		for _, id := range list.ids {
			if !exists(id) {
				i.absent("%s names guest %d, which is not on node %s or needs %s on /vms/%d", list.name, id, i.Node, auditRight, id)
			}
		}
	}
	for _, guest := range visible {
		if slices.Contains(wanted.Exclude, guest.ID) || !wanted.AllGuests && !slices.Contains(wanted.Guests, guest.ID) {
			continue
		}
		allowSuspend := wanted.AllowSuspend
		for _, override := range i.settings.Guests {
			if override.ID == guest.ID {
				allowSuspend = override.AllowSuspend
			}
		}
		i.Guests = append(i.Guests, Guest{guest, allowSuspend})
	}
	if len(i.Guests) == 0 {
		i.reject("there are no guests to back up; the token only sees guests where it has %s", auditRight)
	}
	return nil
}

func (i *inspection) checkRights(ctx context.Context) error {
	needed := map[string][]string{"/storage/" + i.storage: {spaceRight}}
	for _, guest := range i.Guests {
		needed[fmt.Sprintf("/vms/%d", guest.ID)] = []string{auditRight, backupRight}
	}
	for _, place := range slices.Sorted(maps.Keys(needed)) {
		held, err := i.client.Rights(ctx, place)
		if err != nil {
			return err
		}
		for _, right := range needed[place] {
			if !slices.Contains(held[place], right) {
				i.reject("the token needs %s on %s", right, place)
			}
		}
	}
	held, err := i.client.Rights(ctx, "")
	if err != nil {
		return err
	}
	excess := map[string][]string{}
	for _, place := range slices.Sorted(maps.Keys(held)) {
		for _, right := range held[place] {
			if !harmless(right, place, i.storage) {
				excess[right] = append(excess[right], place)
			}
		}
	}
	grouped := map[string][]string{}
	for _, right := range slices.Sorted(maps.Keys(excess)) {
		places := strings.Join(excess[right], ", ")
		grouped[places] = append(grouped[places], right)
	}
	for _, places := range slices.Sorted(maps.Keys(grouped)) {
		i.reject("the token has rights it must not have on %s: %s", places, strings.Join(grouped[places], ", "))
	}
	return nil
}

func harmless(right, place, storage string) bool {
	return strings.HasSuffix(right, ".Audit") || right == backupRight || right == spaceRight && place == "/storage/"+storage
}

func (i *inspection) checkSnapshots(ctx context.Context) error {
	if len(i.problems) > 0 {
		return nil
	}
	for _, guest := range i.Guests {
		pausing, err := i.wouldPause(ctx, guest)
		if err != nil {
			return err
		}
		if pausing {
			i.warn("guest %d will be skipped: %s", guest.ID, needsPause)
		}
	}
	return nil
}

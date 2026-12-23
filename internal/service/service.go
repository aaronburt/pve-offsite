package service

import (
	"context"
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/robfig/cron/v3"

	"github.com/aaronburt/pve-offsite/internal/backup"
	"github.com/aaronburt/pve-offsite/internal/config"
	"github.com/aaronburt/pve-offsite/internal/offsite"
	"github.com/aaronburt/pve-offsite/internal/webhook"
)

const (
	idle          = time.Minute
	proxmoxDelay  = 15 * time.Minute
	offsiteDelay  = time.Hour
	longJob       = 12 * time.Hour
	proxmoxIssue  = "proxmox"
	downloadIssue = "download"
	ageIssue      = "age"
)

type job struct {
	name  string
	since time.Time
}

type Service struct {
	settings *config.Config
	store    *offsite.Store
	sender   *webhook.Sender
	log      *slog.Logger
	delays   []time.Duration

	runner       *backup.Runner
	job          atomic.Pointer[job]
	proxmoxAfter time.Time
	checkAfter   time.Time
	uploadAfter  map[string]time.Time
	tried        map[string]bool
	stateIssue   string
}

func New(settings *config.Config, store *offsite.Store, version string, log *slog.Logger) *Service {
	return &Service{
		settings:    settings,
		store:       store,
		sender:      webhook.New(settings.Webhook, version),
		log:         log,
		delays:      []time.Duration{5 * time.Second, 30 * time.Second},
		uploadAfter: map[string]time.Time{},
		tried:       map[string]bool{},
	}
}

func (s *Service) Run(ctx context.Context) {
	for _, warning := range s.settings.Warnings() {
		s.log.Warn(warning)
	}
	reported := false
	for {
		err := s.start(ctx)
		if err == nil || ctx.Err() != nil {
			break
		}
		if !reported {
			s.report(ctx, webhook.Report{Event: webhook.Failed, Message: "Backups are not running, because a check failed. Trying again every 15 minutes: " + err.Error()})
			reported = true
		} else {
			s.log.Error("backups are not running", "problem", err)
		}
		rest(ctx, proxmoxDelay)
	}
	if ctx.Err() != nil {
		return
	}
	s.report(ctx, webhook.Report{Event: webhook.Started, Message: fmt.Sprintf("Started. Guests to back up: %d", len(s.runner.Guests))})
	go s.beat(ctx)
	for ctx.Err() == nil {
		if !s.turn(ctx) {
			rest(ctx, idle)
		}
	}
	s.log.Info("stopped")
}

func rest(ctx context.Context, wait time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(wait):
	}
}

func (s *Service) start(ctx context.Context) error {
	if err := s.store.Check(ctx); err != nil {
		return err
	}
	unlock, err := Lock(ctx, s.settings.StatePath, nil)
	if err != nil {
		return err
	}
	defer unlock()
	current, err := loadState(s.settings.StatePath)
	if err != nil {
		return err
	}
	return s.list(ctx, current, backup.Prepare)
}

func (s *Service) turn(ctx context.Context) bool {
	unlock, err := Lock(ctx, s.settings.StatePath, nil)
	if err != nil {
		return s.troubled(ctx, err)
	}
	defer unlock()
	busy, err := s.step(ctx)
	if err != nil {
		return s.troubled(ctx, err)
	}
	s.stateIssue = ""
	return busy
}

func (s *Service) troubled(ctx context.Context, err error) bool {
	if ctx.Err() == nil && s.stateIssue == "" {
		s.stateIssue = err.Error()
		s.report(ctx, webhook.Report{Event: webhook.Failed, Message: "Backups or checks are on hold, because the state folder can't be used: " + err.Error()})
	}
	return false
}

func (s *Service) step(ctx context.Context) (bool, error) {
	now := s.store.Now()
	current, err := loadState(s.settings.StatePath)
	if err != nil {
		return false, err
	}
	if !s.nextRun(current).After(now) {
		if !now.Before(s.proxmoxAfter) {
			return true, s.refresh(ctx, current)
		}
	} else if guest, found := s.due(current, now); found {
		return true, s.backUp(ctx, current, guest)
	}
	records, err := s.store.Records()
	if err != nil {
		return false, err
	}
	for _, record := range records {
		if record.Pending() && !now.Before(s.uploadAfter[record.Name]) {
			return true, s.resume(ctx, current, record)
		}
	}
	return s.check(ctx, current, records)
}

func (s *Service) next(schedule cron.Schedule, after time.Time) time.Time {
	return schedule.Next(after.In(s.settings.Backup.Location))
}

func (s *Service) nextRun(current *state) time.Time {
	earliest := s.next(s.settings.Backup.Schedule, current.Listed)
	for _, guest := range s.settings.Guests {
		if run := s.next(guest.Schedule, current.Listed); run.Before(earliest) {
			earliest = run
		}
	}
	return earliest
}

func (s *Service) rules(id int) config.Guest {
	for _, guest := range s.settings.Guests {
		if guest.ID == id {
			return guest
		}
	}
	return config.Guest{ID: id, Schedule: s.settings.Backup.Schedule, Keep: s.settings.Retention.Keep}
}

func (s *Service) due(current *state, now time.Time) (backup.Guest, bool) {
	var chosen backup.Guest
	for _, guest := range s.runner.Guests {
		waiting := current.Guests[guest.ID]
		if waiting == nil || s.next(s.rules(guest.ID).Schedule, waiting.Attempted).After(now) {
			continue
		}
		if chosen.ID == 0 || waiting.Attempted.Before(current.Guests[chosen.ID].Attempted) {
			chosen = guest
		}
	}
	return chosen, chosen.ID != 0
}

func (s *Service) refresh(ctx context.Context, current *state) error {
	if records, err := s.store.Records(); err == nil {
		s.checkAge(ctx, current, records)
	}
	err := s.list(ctx, current, backup.Refresh)
	if err == nil || ctx.Err() != nil {
		return nil
	}
	s.proxmoxAfter = s.store.Now().Add(proxmoxDelay)
	s.failOnce(ctx, current, proxmoxIssue, webhook.Report{Message: "Backups are on hold, because a check of Proxmox failed. Trying again every 15 minutes: " + err.Error()})
	return current.save(s.settings.StatePath)
}

func (s *Service) list(ctx context.Context, current *state, prepare func(context.Context, *config.Config) (*backup.Runner, error)) error {
	now := s.store.Now()
	runner, err := prepare(ctx, s.settings)
	if err != nil {
		return err
	}
	if current.Listed.IsZero() {
		current.Listed, current.Checked = now, now
	}
	visible := map[int]bool{}
	for _, guest := range runner.Guests {
		visible[guest.ID] = true
		if current.Guests[guest.ID] == nil {
			current.Guests[guest.ID] = &progress{Attempted: current.Listed}
		}
	}
	for id, guest := range current.Guests {
		if guest.Running {
			guest.Running = false
			s.fail(ctx, current, guestIssue(id), webhook.Report{Guest: id, Message: fmt.Sprintf("Guest %d: the service stopped during the last backup, so that backup was not used", id)})
		}
		if !visible[id] {
			delete(current.Guests, id)
			delete(current.Problems, guestIssue(id))
			s.report(ctx, webhook.Report{Event: webhook.Warning, Guest: id, Message: fmt.Sprintf("Guest %d is no longer backed up, because Proxmox or the configuration no longer lists it. Its existing backups are kept", id)})
		}
	}
	if len(runner.Warnings) > 0 && !slices.Equal(runner.Warnings, current.Warnings) {
		s.report(ctx, webhook.Report{Event: webhook.Warning, Message: strings.Join(runner.Warnings, "; ")})
	}
	current.Listed, current.Warnings, s.runner = now, runner.Warnings, runner
	delete(current.Problems, proxmoxIssue)
	return current.save(s.settings.StatePath)
}

func guestIssue(id int) string {
	return fmt.Sprintf("guest %d", id)
}

func uploadIssue(id int) string {
	return fmt.Sprintf("upload of guest %d", id)
}

func (s *Service) backUp(ctx context.Context, current *state, guest backup.Guest) error {
	progress := current.Guests[guest.ID]
	progress.Attempted, progress.Running = s.store.Now(), true
	delete(current.Problems, guestIssue(guest.ID))
	if err := current.save(s.settings.StatePath); err != nil {
		return err
	}
	defer s.working(ctx, "backing up guest %d", guest.ID)()
	archive, err := s.runner.Backup(ctx, guest)
	if err != nil && ctx.Err() != nil {
		return nil
	}
	progress.Running = false
	if err != nil {
		s.fail(ctx, current, guestIssue(guest.ID), webhook.Report{Guest: guest.ID, Message: fmt.Sprintf("Guest %d: no checked backup: %s", guest.ID, err)})
		return current.save(s.settings.StatePath)
	}
	earlier, err := s.store.Copies(guest.ID)
	if err == nil && len(earlier) > 0 && !offsite.SameGuest(archive.Identity, earlier[0].Identity) {
		s.report(ctx, webhook.Report{Event: webhook.Warning, Guest: guest.ID, Message: fmt.Sprintf("Guest %d is now a different guest than before. The backups of the earlier one are kept until you delete them", guest.ID)})
	}
	record, err := s.store.Add(archive)
	if err != nil {
		return err
	}
	delete(current.Problems, uploadIssue(guest.ID))
	if err := current.save(s.settings.StatePath); err != nil {
		return err
	}
	return s.upload(ctx, current, record, archive.Notes, func() (*offsite.Copy, error) { return s.store.Send(ctx, record, archive.Path) })
}

func (s *Service) resume(ctx context.Context, current *state, record *offsite.Copy) error {
	defer s.working(ctx, "uploading %s", record.Name)()
	path := filepath.Join(s.settings.Backup.Path, record.Name)
	return s.upload(ctx, current, record, nil, func() (*offsite.Copy, error) { return s.store.Resume(ctx, record, path) })
}

func (s *Service) upload(ctx context.Context, current *state, record *offsite.Copy, notes []string, send func() (*offsite.Copy, error)) error {
	report := webhook.Report{Guest: record.Guest, Archive: record.Name, Size: record.Size, SHA256: record.SHA256, Notes: notes}
	uploaded, err := send()
	if uploaded == nil {
		if ctx.Err() != nil {
			return nil
		}
		s.uploadAfter[record.Name] = s.store.Now().Add(offsiteDelay)
		report.Message = fmt.Sprintf("Guest %d: not offsite: %s", record.Guest, err)
		if record.Pending() {
			report.Message += ". Trying again every hour"
		}
		s.failOnce(ctx, current, uploadIssue(record.Guest), report)
		return current.save(s.settings.StatePath)
	}
	delete(s.uploadAfter, record.Name)
	delete(current.Problems, uploadIssue(record.Guest))
	if uploaded.Verified.IsZero() && !uploaded.Damaged {
		report.Event, report.Message = webhook.Uploaded, fmt.Sprintf("Guest %d: uploaded, not verified yet", record.Guest)
		s.report(ctx, report)
	}
	if err != nil || !uploaded.Verified.IsZero() {
		s.checked(ctx, current, uploaded, err, report)
	}
	s.cleanUp(ctx, current, record.Guest)
	return current.save(s.settings.StatePath)
}

func (s *Service) checked(ctx context.Context, current *state, record *offsite.Copy, err error, report webhook.Report) {
	issue := fmt.Sprintf("verification of guest %d", record.Guest)
	switch {
	case err == nil:
		delete(current.Problems, issue)
		delete(current.Problems, downloadIssue)
		report.Event, report.Message = webhook.Verified, fmt.Sprintf("Guest %d: verified by a full download", record.Guest)
		s.report(ctx, report)
	case record.Damaged:
		report.Message = fmt.Sprintf("Guest %d: not verified: %s", record.Guest, err)
		s.fail(ctx, current, issue, report)
	case ctx.Err() == nil:
		report.Message = fmt.Sprintf("Guest %d: not verified: %s", record.Guest, err)
		s.failOnce(ctx, current, downloadIssue, report)
	}
}

func (s *Service) working(ctx context.Context, format string, args ...any) func() {
	started := &job{fmt.Sprintf(format, args...), s.store.Now()}
	s.job.Store(started)
	s.log.Info(started.name)
	alarm := time.AfterFunc(longJob, func() {
		s.report(ctx, webhook.Report{Event: webhook.Warning, Message: fmt.Sprintf("Still %s after %s", started.name, longJob)})
	})
	return func() {
		alarm.Stop()
		s.job.Store(nil)
	}
}

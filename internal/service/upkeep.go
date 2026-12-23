package service

import (
	"context"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/aaronburt/pve-offsite/internal/backup"
	"github.com/aaronburt/pve-offsite/internal/offsite"
	"github.com/aaronburt/pve-offsite/internal/webhook"
)

func (s *Service) cleanUp(ctx context.Context, current *state, guest int) {
	err := s.cleanLocal(ctx, guest)
	if err == nil {
		var removed []string
		removed, err = s.store.Clean(ctx, guest, s.rules(guest).Keep)
		for _, location := range removed {
			s.log.Info("deleted an old offsite copy", "copy", location)
		}
	}
	issue := fmt.Sprintf("cleanup of guest %d", guest)
	if err == nil {
		delete(current.Problems, issue)
	} else if ctx.Err() == nil {
		s.failOnce(ctx, current, issue, webhook.Report{Guest: guest, Message: fmt.Sprintf("Guest %d: old backups were not all cleaned up: %s", guest, err)})
	}
}

func (s *Service) cleanLocal(ctx context.Context, guest int) error {
	locals, err := s.runner.Locals(ctx, guest)
	if err != nil {
		return err
	}
	records, err := s.store.Records()
	if err != nil {
		return err
	}
	records = slices.DeleteFunc(records, func(c *offsite.Copy) bool { return c.Guest != guest })
	locals, abandoned := expendable(locals, records, s.settings.Retention.KeepLocal)
	for _, record := range abandoned {
		if err := s.store.Forget(ctx, record); err != nil {
			return fmt.Errorf("the unfinished upload %s can't be cleared: %w", record.Name, err)
		}
	}
	for _, local := range locals {
		if err := s.runner.Delete(ctx, local); err != nil {
			return fmt.Errorf("the old local copy %s can't be deleted: %w", local.Name, err)
		}
		s.log.Info("deleted an old local copy", "copy", local.Name)
	}
	return nil
}

func expendable(locals []backup.Local, records []*offsite.Copy, keep int) ([]backup.Local, []*offsite.Copy) {
	known := map[string]*offsite.Copy{}
	for _, record := range records {
		known[record.Name] = record
	}
	var safe *offsite.Copy
	var unwanted []backup.Local
	kept := map[string]bool{}
	counted := 0
	for _, local := range locals {
		record := known[local.Name]
		good := record != nil && record.Offsite() && !record.Damaged
		if safe == nil && good {
			safe = record
		}
		if safe != nil && counted >= keep && offsite.SameGuest(safe.Identity, local.Identity) {
			unwanted = append(unwanted, local)
			continue
		}
		kept[local.Name] = true
		if good || safe != nil && record == nil {
			counted++
		}
	}
	var abandoned []*offsite.Copy
	for _, record := range records {
		if safe != nil && record.Uploaded.IsZero() && !kept[record.Name] && record.Created.Before(safe.Created) && offsite.SameGuest(safe.Identity, record.Identity) {
			abandoned = append(abandoned, record)
		}
	}
	return unwanted, abandoned
}

func (s *Service) check(ctx context.Context, current *state, records []*offsite.Copy) (bool, error) {
	now := s.store.Now()
	integrity := s.settings.FileIntegrity
	if !s.next(integrity.FullDownloadSchedule, current.Checked).After(now) {
		current.Checked, current.Checking, current.DownloadLeft = now, true, integrity.MaxPerRun
		if integrity.MaxPerRun == 0 {
			current.DownloadLeft = math.MaxInt64
		}
		clear(s.tried)
		cleaned := map[int]bool{}
		for _, record := range records {
			if !s.settings.Retention.PruneOffsite && !cleaned[record.Guest] {
				cleaned[record.Guest] = true
				s.cleanUp(ctx, current, record.Guest)
			}
		}
		return true, current.save(s.settings.StatePath)
	}
	if !current.Checking || now.Before(s.checkAfter) {
		return false, nil
	}
	record := choose(records, now, integrity.MaxAge, func(c *offsite.Copy) bool {
		return !s.tried[c.Name] && c.Size <= current.DownloadLeft
	})
	if record == nil {
		current.Checking = false
		s.checkAge(ctx, current, records)
		return true, current.save(s.settings.StatePath)
	}
	s.tried[record.Name] = true
	current.DownloadLeft -= record.Size
	if err := current.save(s.settings.StatePath); err != nil {
		return false, err
	}
	defer s.working(ctx, "verifying %s", record.Name)()
	err := s.store.Verify(ctx, record)
	if err != nil && !record.Damaged {
		s.checkAfter = s.store.Now().Add(offsiteDelay)
	}
	s.checked(ctx, current, record, err, webhook.Report{Guest: record.Guest, Archive: record.Name, Size: record.Size, SHA256: record.SHA256})
	if err == nil {
		s.cleanUp(ctx, current, record.Guest)
	}
	return true, current.save(s.settings.StatePath)
}

func choose(records []*offsite.Copy, now time.Time, maxAge time.Duration, allowed func(*offsite.Copy) bool) *offsite.Copy {
	verified := map[int]time.Time{}
	for _, record := range records {
		if record.Offsite() {
			verified[record.Guest] = latest(verified[record.Guest], record.Verified)
		}
	}
	seen := map[int]bool{}
	var chosen *offsite.Copy
	var urgent bool
	var waiting time.Time
	for _, record := range records {
		if !record.Offsite() || record.Damaged {
			continue
		}
		newest := !seen[record.Guest] && record.Verified.IsZero()
		seen[record.Guest] = true
		if !allowed(record) || !record.Verified.IsZero() && now.Sub(record.Verified) < maxAge/2 {
			continue
		}
		since := record.Checked()
		if newest {
			since = verified[record.Guest]
		}
		if chosen == nil || newest && !urgent || newest == urgent && since.Before(waiting) {
			chosen, urgent, waiting = record, newest, since
		}
	}
	return chosen
}

func (s *Service) checkAge(ctx context.Context, current *state, records []*offsite.Copy) {
	var names []string
	for _, record := range records {
		if record.Offsite() && !record.Damaged && s.store.Now().Sub(record.Checked()) > s.settings.FileIntegrity.MaxAge {
			names = append(names, record.Name)
		}
	}
	if len(names) == 0 {
		delete(current.Problems, ageIssue)
		return
	}
	s.failOnce(ctx, current, ageIssue, webhook.Report{Message: fmt.Sprintf("%d offsite copies have not been verified for longer than file_integrity.max_age. If this stays, raise file_integrity.max_per_run: %s", len(names), strings.Join(names, ", "))})
}

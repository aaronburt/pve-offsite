package offsite

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"time"

	"github.com/aaronburt/pve-offsite/internal/config"
)

func SameGuest(newer, older string) bool {
	return older == newer || older == ""
}

func (s *Store) Clean(ctx context.Context, guest int, keep config.Keep) ([]string, error) {
	records, err := s.Records()
	if err != nil {
		return nil, err
	}
	records = slices.DeleteFunc(records, func(c *Copy) bool {
		return c.Guest != guest || c.Location != s.folder(guest)+"/"+c.Name
	})
	sizes, err := s.list(ctx, guest)
	if err != nil {
		return nil, fmt.Errorf("the offsite copies can't be listed: %w", err)
	}
	present := func(c *Copy) bool {
		size, found := sizes[c.Name]
		return found && size == c.Size
	}
	var unwanted []*Copy
	for _, record := range records {
		if record.Removing {
			unwanted = append(unwanted, record)
		}
	}
	unwanted = append(unwanted, s.expendable(records, present, keep)...)
	var removed []string
	for _, record := range unwanted {
		if err := s.Forget(ctx, record); err != nil {
			return removed, fmt.Errorf("the old copy %s can't be deleted: %w", record.Location, err)
		}
		removed = append(removed, record.Location)
	}
	return removed, nil
}

func (s *Store) expendable(records []*Copy, present func(*Copy) bool, keep config.Keep) []*Copy {
	copies := slices.DeleteFunc(slices.Clone(records), func(c *Copy) bool { return !c.Offsite() })
	if len(copies) == 0 {
		return nil
	}
	copies = slices.DeleteFunc(copies, func(c *Copy) bool { return !SameGuest(copies[0].Identity, c.Identity) })
	intact := slices.DeleteFunc(slices.Clone(copies), func(c *Copy) bool { return c.Damaged || !present(c) })
	if !s.prune {
		return slices.DeleteFunc(copies, func(c *Copy) bool {
			return present(c) || len(intact) == 0 || !c.Created.Before(intact[0].Created)
		})
	}
	newest := slices.IndexFunc(intact, func(c *Copy) bool { return !c.Verified.IsZero() })
	if newest < 0 {
		return nil
	}
	verified := intact[newest]
	kept := s.selection(intact, keep)
	return slices.DeleteFunc(copies, func(c *Copy) bool {
		if c.Damaged {
			return !c.Created.Before(verified.Created)
		}
		return c == verified || kept[c] || !present(c)
	})
}

func (s *Store) selection(copies []*Copy, keep config.Keep) map[*Copy]bool {
	kept := map[*Copy]bool{}
	for _, rule := range []struct {
		count  int
		period func(*Copy, time.Time) string
	}{
		{keep.Last, func(c *Copy, _ time.Time) string { return c.Name }},
		{keep.Daily, func(_ *Copy, at time.Time) string { return at.Format(time.DateOnly) }},
		{keep.Weekly, func(_ *Copy, at time.Time) string { return fmt.Sprint(at.ISOWeek()) }},
		{keep.Monthly, func(_ *Copy, at time.Time) string { return at.Format("2006-01") }},
	} {
		covered := map[string]bool{}
		for c := range kept {
			covered[rule.period(c, c.Created.In(s.zone))] = true
		}
		added := 0
		for _, c := range copies {
			period := rule.period(c, c.Created.In(s.zone))
			if added < rule.count && !covered[period] {
				covered[period], kept[c] = true, true
				added++
			}
		}
	}
	return kept
}

func (s *Store) Forget(ctx context.Context, record *Copy) error {
	record.Removing = true
	if err := s.save(record); err != nil {
		return err
	}
	if s.prune {
		if err := s.rclone(ctx, io.Discard, "deletefile", record.Location); err != nil && !errors.Is(err, errMissing) {
			return err
		}
	}
	return os.Remove(s.recordPath(record))
}

func (s *Store) list(ctx context.Context, guest int) (map[string]int64, error) {
	var output bytes.Buffer
	err := s.rclone(ctx, &output, "lsjson", "--files-only", "--no-modtime", "--no-mimetype", s.folder(guest))
	if errors.Is(err, errMissing) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var files []struct {
		Name string
		Size int64
	}
	if err := json.Unmarshal(output.Bytes(), &files); err != nil {
		return nil, err
	}
	sizes := map[string]int64{}
	for _, file := range files {
		sizes[file.Name] = file.Size
	}
	return sizes, nil
}

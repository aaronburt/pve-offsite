package service

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"testing"
	"time"

	"github.com/aaronburt/pve-offsite/internal/backup"
	"github.com/aaronburt/pve-offsite/internal/offsite"
)

func TestExpendableLocalsFollowAnUpload(t *testing.T) {
	source := rand.New(rand.NewPCG(3, 4))
	now := time.Now()
	deleted := 0
	for range 20000 {
		var locals []backup.Local
		var records []*offsite.Copy
		good := map[string]bool{}
		for age := range source.IntN(8) {
			name, identity := fmt.Sprint(age), []string{"", "a", "b"}[source.IntN(3)]
			if source.IntN(6) > 0 {
				locals = append(locals, backup.Local{Name: name, Identity: identity})
			}
			if source.IntN(4) == 0 {
				continue
			}
			record := &offsite.Copy{Name: name, Identity: identity, Created: now.AddDate(0, 0, -age), Uploaded: now, Damaged: source.IntN(4) == 0, Removing: source.IntN(6) == 0}
			if source.IntN(3) == 0 {
				record.Uploaded = time.Time{}
			}
			records = append(records, record)
			good[name] = record.Offsite() && !record.Damaged
		}
		keep := 1 + source.IntN(3)
		unwanted, abandoned := expendable(locals, records, keep)
		deleted += len(unwanted)
		for _, local := range unwanted {
			position := slices.Index(locals, local)
			newer := locals[:position]
			remaining := slices.DeleteFunc(slices.Clone(newer), func(l backup.Local) bool { return slices.Contains(unwanted, l) })
			if len(remaining) < keep || !slices.ContainsFunc(remaining, func(l backup.Local) bool { return good[l.Name] }) {
				t.Fatalf("would delete %+v, keeping only %+v", local, remaining)
			}
			if unfinished := slices.IndexFunc(records, func(c *offsite.Copy) bool { return c.Name == local.Name && c.Uploaded.IsZero() }); unfinished >= 0 && !slices.Contains(abandoned, records[unfinished]) {
				t.Fatalf("would delete %+v while its upload is still waiting", local)
			}
		}
		for _, record := range abandoned {
			if !record.Uploaded.IsZero() || !slices.ContainsFunc(records, func(c *offsite.Copy) bool { return good[c.Name] && c.Created.After(record.Created) }) {
				t.Fatalf("would forget %+v", record)
			}
		}
	}
	if deleted == 0 {
		t.Error("nothing was ever deleted")
	}
}

func TestChooseWhatToVerify(t *testing.T) {
	now := time.Now()
	day := func(days int) time.Time { return now.AddDate(0, 0, -days) }
	copies := []*offsite.Copy{
		{Name: "damaged", Guest: 102, Uploaded: day(0), Damaged: true},
		{Name: "never", Guest: 103, Uploaded: day(1)},
		{Name: "new", Guest: 101, Uploaded: day(1)},
		{Name: "recent", Guest: 101, Uploaded: day(9), Verified: day(8)},
		{Name: "unverified", Guest: 101, Uploaded: day(10)},
		{Name: "old", Guest: 102, Uploaded: day(60), Verified: day(30)},
		{Name: "removing", Guest: 102, Uploaded: day(90), Removing: true},
		{Name: "pending", Guest: 102, Created: day(90)},
	}
	var order []string
	for {
		next := choose(copies, now, 35*24*time.Hour, func(c *offsite.Copy) bool { return !slices.Contains(order, c.Name) })
		if next == nil {
			break
		}
		order = append(order, next.Name)
	}
	if want := []string{"never", "new", "old", "unverified"}; !slices.Equal(order, want) {
		t.Errorf("chose %q, want %q", order, want)
	}
}

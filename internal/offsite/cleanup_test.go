package offsite

import (
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aaronburt/pve-offsite/internal/config"
	"github.com/aaronburt/pve-offsite/internal/localrclone"
)

var (
	last  = config.Keep{Last: 1}
	epoch = time.Date(2026, 12, 1, 2, 0, 0, 0, time.UTC)
)

func (p *place) tidy(t *testing.T) *Store {
	t.Helper()
	p.settings.Retention.PruneOffsite = true
	p.settings.Backup.Location = time.UTC
	return p.open(t)
}

func add(t *testing.T, store *Store, day int, identity string, verified bool) *Copy {
	t.Helper()
	archive := example(t, uint64(day))
	archive.Path = rename(t, archive.Path, "2026_12_22", fmt.Sprintf("2026_12_%02d", day))
	archive.Created = epoch.AddDate(0, 0, day)
	archive.Identity = identity
	record := upload(t, store, archive)
	if verified {
		if err := store.Verify(t.Context(), record); err != nil {
			t.Fatal(err)
		}
	}
	return record
}

func clean(t *testing.T, store *Store, keep config.Keep) {
	t.Helper()
	if _, err := store.Clean(t.Context(), 101, keep); err != nil {
		t.Fatal(err)
	}
}

func (p *place) holds(t *testing.T, store *Store, want ...int) {
	t.Helper()
	records, err := store.Records()
	if err != nil {
		t.Fatal(err)
	}
	var days []int
	for _, record := range records {
		days = append(days, int(record.Created.Sub(epoch).Hours()/24))
	}
	if !slices.Equal(days, want) {
		t.Errorf("kept the records of days %v, want %v", days, want)
	}
	if files := localrclone.Files(t, p.stored); len(files) != len(want) {
		t.Errorf("the storage holds %d files, want %d", len(files), len(want))
	}
}

func TestCleanKeepsTheNewestVerifiedCopy(t *testing.T) {
	t.Parallel()
	place := newPlace(t)
	store := place.tidy(t)
	add(t, store, 1, "a", false)
	add(t, store, 2, "a", false)
	add(t, store, 3, "a", false)
	clean(t, store, last)
	place.holds(t, store, 3, 2, 1)

	records, err := store.Records()
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Verify(t.Context(), records[1]); err != nil {
		t.Fatal(err)
	}
	clean(t, store, last)
	place.holds(t, store, 3, 2)
	add(t, store, 4, "a", false)
	clean(t, store, last)
	place.holds(t, store, 4, 2)
	add(t, store, 5, "a", true)
	clean(t, store, last)
	place.holds(t, store, 5)
}

func TestCleanIgnoresCopiesThatAreNotThere(t *testing.T) {
	t.Parallel()
	place := newPlace(t)
	store := place.tidy(t)
	add(t, store, 1, "a", true)
	before := localrclone.Files(t, place.stored)
	add(t, store, 2, "a", true)
	for _, file := range localrclone.Files(t, place.stored) {
		if !slices.Contains(before, file) {
			if err := os.Truncate(file, 1000); err != nil {
				t.Fatal(err)
			}
		}
	}
	clean(t, store, last)
	place.holds(t, store, 2, 1)
	records, _ := store.Records()
	expect(t, store.Verify(t.Context(), records[0]), "is damaged")
	clean(t, store, last)
	place.holds(t, store, 2, 1)
	add(t, store, 3, "a", true)
	clean(t, store, last)
	place.holds(t, store, 3)
}

func TestCleanLeavesOtherThingsAlone(t *testing.T) {
	t.Parallel()
	place := newPlace(t)
	store := place.tidy(t)
	add(t, store, 1, "", true)
	add(t, store, 2, "earlier guest", true)
	stranger := filepath.Join(t.TempDir(), "vzdump-qemu-101-2020_01_01-02_00_00.vma.zst")
	if err := os.WriteFile(stranger, []byte("no record"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := store.send(t.Context(), stranger, store.folder(101), "--immutable"); err != nil {
		t.Fatal(err)
	}
	add(t, store, 3, "a", true)
	add(t, store, 4, "a", true)
	clean(t, store, last)
	records, err := store.Records()
	if err != nil || len(records) != 2 || records[1].Identity != "earlier guest" {
		t.Errorf("kept %v: %v", records, err)
	}
	if files := localrclone.Files(t, place.stored); len(files) != 3 {
		t.Errorf("the storage holds %q", files)
	}

	place.settings.Destination.Remote = "encrypted:elsewhere"
	moved := place.open(t)
	add(t, moved, 5, "a", true)
	clean(t, moved, last)
	if files := localrclone.Files(t, place.stored); len(files) != 4 {
		t.Errorf("the storage holds %q", files)
	}
}

func TestCleanFinishesWhatWasInterrupted(t *testing.T) {
	place := newPlace(t)
	store := place.tidy(t)
	first := add(t, store, 1, "a", true)
	add(t, store, 2, "a", true)
	bin := t.TempDir()
	script := "#!/bin/sh\ncase \"$*\" in *deletefile*) echo '2026/12/22 02:00:00 ERROR : example: access denied' >&2; exit 1; esac\nexec '" + localrclone.Program(t) + "' \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, "rclone"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	path := os.Getenv("PATH")
	t.Setenv("PATH", bin+":"+path)
	_, err := store.Clean(t.Context(), 101, last)
	expect(t, err, "example: access denied")
	place.holds(t, store, 2, 1)
	if copies, err := store.Copies(101); err != nil || len(copies) != 1 {
		t.Errorf("a copy that is being deleted still counts: %v %v", copies, err)
	}
	expect(t, store.Check(t.Context()), "set retention.prune_offsite = false")
	t.Setenv("PATH", path)

	if err := store.rclone(t.Context(), nil, "deletefile", first.Location); err != nil {
		t.Fatal(err)
	}
	clean(t, store, config.Keep{Last: 5})
	place.holds(t, store, 2)
}

func TestCleanWithoutDeleting(t *testing.T) {
	t.Parallel()
	place := newPlace(t)
	store := place.tidy(t)
	store.prune = false
	first := add(t, store, 1, "a", true)
	add(t, store, 2, "a", true)
	clean(t, store, last)
	place.holds(t, store, 2, 1)
	if err := store.rclone(t.Context(), nil, "deletefile", first.Location); err != nil {
		t.Fatal(err)
	}
	clean(t, store, last)
	place.holds(t, store, 2)
	if err := os.RemoveAll(place.stored); err != nil {
		t.Fatal(err)
	}
	clean(t, store, last)
	if records, err := store.Records(); err != nil || len(records) != 1 {
		t.Errorf("forgot the last copy: %v %v", records, err)
	}
}

func TestCleanStopsWhenTheStorageIsUnclear(t *testing.T) {
	t.Parallel()
	place := newPlace(t)
	store := place.tidy(t)
	add(t, store, 1, "a", true)
	add(t, store, 2, "a", true)
	if err := os.WriteFile(store.config, []byte("[encrypted]\ntype = crypt\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := store.Clean(t.Context(), 101, last)
	expect(t, err, "can't be listed")
	place.holds(t, store, 2, 1)
}

func TestSelection(t *testing.T) {
	london, err := time.LoadLocation("Europe/London")
	if err != nil {
		t.Fatal(err)
	}
	var copies []*Copy
	for day := range 400 {
		copies = append(copies, &Copy{Name: fmt.Sprint(day), Created: time.Date(2026, 12, 31, 23, 30, 0, 0, time.UTC).AddDate(0, 0, -day)})
	}
	for name, test := range map[string]struct {
		keep config.Keep
		zone *time.Location
		want string
	}{
		"last":        {config.Keep{Last: 3}, time.UTC, "12-31 12-30 12-29"},
		"then daily":  {config.Keep{Last: 1, Daily: 2}, time.UTC, "12-31 12-30 12-29"},
		"then weekly": {config.Keep{Last: 1, Weekly: 2}, time.UTC, "12-31 12-27 12-20"},
		"then all":    {config.Keep{Last: 1, Daily: 1, Weekly: 1, Monthly: 2}, time.UTC, "12-31 12-30 12-27 11-30 10-31"},
		"time zone":   {config.Keep{Last: 1, Monthly: 6}, london, "12-31 11-30 10-31 09-29 08-30 07-30 06-29"},
	} {
		kept := (&Store{zone: test.zone}).selection(copies, test.keep)
		var days []string
		for _, c := range copies {
			if kept[c] {
				days = append(days, c.Created.Format("01-02"))
			}
		}
		if got := strings.Join(days, " "); got != test.want {
			t.Errorf("%s: kept %s, want %s", name, got, test.want)
		}
	}
}

func TestExpendableNeverIncludesTheLastGoodCopy(t *testing.T) {
	source := rand.New(rand.NewPCG(1, 2))
	flip := func() bool { return source.IntN(2) == 0 }
	for range 20000 {
		var records []*Copy
		absent := map[*Copy]bool{}
		for age := range source.IntN(8) {
			c := &Copy{Name: fmt.Sprint(age), Created: epoch.AddDate(0, 0, -age), Uploaded: epoch, Identity: []string{"", "a", "b"}[source.IntN(3)]}
			c.Damaged, c.Removing, absent[c] = source.IntN(4) == 0, source.IntN(6) == 0, source.IntN(4) == 0
			if source.IntN(6) == 0 {
				c.Uploaded = time.Time{}
			} else if flip() && !c.Damaged {
				c.Verified = epoch
			}
			records = append(records, c)
		}
		store := &Store{prune: flip(), zone: time.UTC}
		present := func(c *Copy) bool { return !absent[c] }
		unwanted := store.expendable(records, present, config.Keep{Last: 1 + source.IntN(3), Daily: source.IntN(3), Monthly: source.IntN(2)})
		if len(unwanted) == 0 {
			continue
		}
		survivor := slices.IndexFunc(records, func(c *Copy) bool {
			return c.Offsite() && !c.Damaged && present(c) && (!c.Verified.IsZero() || !store.prune) && !slices.Contains(unwanted, c)
		})
		if survivor < 0 {
			t.Fatalf("nothing good is left after deleting %d of %d copies", len(unwanted), len(records))
		}
		for _, c := range unwanted {
			good := !c.Damaged && present(c)
			if !c.Offsite() || good && !store.prune || !c.Created.Before(records[survivor].Created) && !c.Verified.IsZero() && good {
				t.Fatalf("would delete %+v", c)
			}
		}
	}
}

package offsite

import (
	"cmp"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/aaronburt/pve-offsite/internal/savefile"
)

type Copy struct {
	Guest    int       `json:"guest"`
	Identity string    `json:"identity,omitempty"`
	Name     string    `json:"name"`
	Location string    `json:"location"`
	Size     int64     `json:"size"`
	SHA256   string    `json:"sha256"`
	Created  time.Time `json:"created"`
	Uploaded time.Time `json:"uploaded,omitzero"`
	Verified time.Time `json:"verified,omitzero"`
	Damaged  bool      `json:"damaged,omitempty"`
	Removing bool      `json:"removing,omitempty"`
}

func (c *Copy) Offsite() bool {
	return !c.Uploaded.IsZero() && !c.Removing
}

func (c *Copy) Pending() bool {
	return c.Uploaded.IsZero() && !c.Damaged && !c.Removing
}

func (c *Copy) Checked() time.Time {
	if c.Verified.After(c.Uploaded) {
		return c.Verified
	}
	return c.Uploaded
}

func (s *Store) Copies(guest int) ([]*Copy, error) {
	records, err := s.Records()
	return slices.DeleteFunc(records, func(c *Copy) bool { return c.Guest != guest || !c.Offsite() }), err
}

func (s *Store) Records() ([]*Copy, error) {
	return Records(s.records)
}

func Records(folder string) ([]*Copy, error) {
	paths, err := filepath.Glob(filepath.Join(folder, "*.json"))
	if err != nil {
		return nil, err
	}
	var copies []*Copy
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		found := &Copy{}
		if err := json.Unmarshal(data, found); err != nil {
			return nil, fmt.Errorf("%s is damaged: %w", path, err)
		}
		copies = append(copies, found)
	}
	slices.SortFunc(copies, func(a, b *Copy) int {
		return cmp.Or(b.Created.Compare(a.Created), cmp.Compare(b.Name, a.Name))
	})
	return copies, nil
}

func (s *Store) save(record *Copy) error {
	if err := os.MkdirAll(s.records, 0o700); err != nil {
		return err
	}
	return savefile.Write(s.recordPath(record), record)
}

func (s *Store) recordPath(record *Copy) string {
	return filepath.Join(s.records, record.Name+".json")
}

package offsite

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"
)

type Copy struct {
	Guest    int       `json:"guest"`
	Name     string    `json:"name"`
	Location string    `json:"location"`
	Size     int64     `json:"size"`
	SHA256   string    `json:"sha256"`
	Created  time.Time `json:"created"`
	Uploaded time.Time `json:"uploaded,omitzero"`
	Verified time.Time `json:"verified,omitzero"`
	Damaged  bool      `json:"damaged,omitempty"`
}

func (s *Store) Copies(guest int) ([]*Copy, error) {
	paths, err := filepath.Glob(filepath.Join(s.records, "*.json"))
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
		if found.Guest == guest && !found.Uploaded.IsZero() {
			copies = append(copies, found)
		}
	}
	slices.SortFunc(copies, func(a, b *Copy) int {
		return cmp.Or(b.Created.Compare(a.Created), cmp.Compare(b.Name, a.Name))
	})
	return copies, nil
}

func (s *Store) save(record *Copy) error {
	data, err := json.MarshalIndent(record, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(s.records, 0o700); err != nil {
		return err
	}
	draft, err := os.CreateTemp(s.records, "*.partial")
	if err != nil {
		return err
	}
	_, err = draft.Write(append(data, '\n'))
	if err = errors.Join(err, draft.Sync(), draft.Close()); err == nil {
		err = os.Rename(draft.Name(), filepath.Join(s.records, record.Name+".json"))
	}
	if err != nil {
		return errors.Join(err, os.Remove(draft.Name()))
	}
	return nil
}

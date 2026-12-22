package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/aaronburt/pve-offsite/internal/savefile"
)

type progress struct {
	Attempted time.Time `json:"attempted"`
	Running   bool      `json:"running,omitempty"`
}

type state struct {
	Listed       time.Time         `json:"listed"`
	Guests       map[int]*progress `json:"guests"`
	Checked      time.Time         `json:"checked"`
	Checking     bool              `json:"checking,omitempty"`
	DownloadLeft int64             `json:"download_left,omitempty"`
	Problems     map[string]string `json:"problems"`
	Warnings     []string          `json:"warnings,omitempty"`
}

func loadState(folder string) (*state, error) {
	loaded := &state{Guests: map[int]*progress{}, Problems: map[string]string{}}
	path := filepath.Join(folder, "schedule.json")
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return loaded, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(data, loaded); err != nil {
		return nil, fmt.Errorf("%s is damaged: %w", path, err)
	}
	return loaded, nil
}

func (s *state) save(folder string) error {
	return savefile.Write(filepath.Join(folder, "schedule.json"), s)
}

func Lock(ctx context.Context, folder string, busy func()) (func(), error) {
	file, err := os.OpenFile(filepath.Join(folder, "lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	for {
		err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return func() { file.Close() }, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EINTR) {
			return nil, errors.Join(err, file.Close())
		}
		if busy != nil {
			busy()
			busy = nil
		}
		select {
		case <-ctx.Done():
			return nil, errors.Join(ctx.Err(), file.Close())
		case <-time.After(time.Second):
		}
	}
}

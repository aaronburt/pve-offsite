package service

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/aaronburt/pve-offsite/internal/backup"
	"github.com/aaronburt/pve-offsite/internal/localrclone"
	"github.com/aaronburt/pve-offsite/internal/offsite"
)

const interrupting = `#!/bin/sh
count=$(($(cat "$CRASH_COUNT") + 1))
echo $count > "$CRASH_COUNT"
if [ $count = "$CRASH_AT" ] && [ "$CRASH_WHEN" = before ]; then
	kill -9 $PPID
	exit 1
fi
"$CRASH_RCLONE" "$@"
code=$?
if [ $count = "$CRASH_AT" ]; then
	kill -9 $PPID
fi
exit $code
`

func TestMain(m *testing.M) {
	if path := os.Getenv("CRASH_CONFIG"); path != "" {
		serve(path)
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func serve(path string) {
	settings, err := load(path, os.Getenv("CRASH_RCLONE_CONFIG"))
	if err != nil {
		panic(err)
	}
	clock, err := time.Parse(time.RFC3339, os.Getenv("CRASH_CLOCK"))
	if err != nil {
		panic(err)
	}
	store, err := offsite.Open(settings)
	if err != nil {
		panic(err)
	}
	defer store.Close()
	s := New(settings, store, "test", slog.New(slog.NewTextHandler(io.Discard, nil)))
	store.Now, s.delays = func() time.Time { return clock }, nil
	current, err := loadState(settings.StatePath)
	if err != nil {
		panic(err)
	}
	if err := s.list(context.Background(), current, backup.Prepare); err != nil {
		panic(err)
	}
	settle(context.Background(), s)
}

type child struct {
	world *world
	count string
	bin   string
	real  string
}

func newChild(t *testing.T, w *world) *child {
	t.Helper()
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "rclone"), []byte(interrupting), 0o700); err != nil {
		t.Fatal(err)
	}
	return &child{w, filepath.Join(t.TempDir(), "count"), bin, localrclone.Program(t)}
}

func (c *child) command(t *testing.T, at int, when string) *exec.Cmd {
	t.Helper()
	if err := os.WriteFile(c.count, []byte("0"), 0o600); err != nil {
		t.Fatal(err)
	}
	command := exec.Command(os.Args[0])
	command.Env = append(os.Environ(), "PATH="+c.bin+":"+os.Getenv("PATH"), "CRASH_CONFIG="+c.world.config, "CRASH_RCLONE_CONFIG="+c.world.rclone,
		"CRASH_CLOCK="+c.world.clock.Format(time.RFC3339), "CRASH_COUNT="+c.count, "CRASH_RCLONE="+c.real, "CRASH_AT="+strconv.Itoa(at), "CRASH_WHEN="+when)
	command.Stderr = &bytes.Buffer{}
	return command
}

func (c *child) calls(t *testing.T) int {
	t.Helper()
	data, err := os.ReadFile(c.count)
	if err != nil {
		t.Fatal(err)
	}
	calls, err := strconv.Atoi(string(bytes.TrimSpace(data)))
	if err != nil {
		t.Fatal(err)
	}
	return calls
}

func (w *world) protects(t *testing.T, guest int, situation string) {
	t.Helper()
	store, err := offsite.Open(w.settings)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	good := false
	uploaded := map[string]bool{}
	for _, record := range w.copies(t, guest) {
		uploaded[record.Name] = record.Offsite()
		if record.Offsite() && !record.Verified.IsZero() && !good {
			good = store.Verify(t.Context(), record) == nil
		}
	}
	if !good {
		t.Fatalf("%s: guest %d has no good verified copy offsite", situation, guest)
	}
	if !slices.ContainsFunc(w.locals(guest), func(name string) bool { return uploaded[name] }) {
		t.Fatalf("%s: guest %d has no local copy that is also offsite", situation, guest)
	}
}

func TestCrashesNeverLoseTheLastGoodBackup(t *testing.T) {
	for _, when := range []string{"before", "after"} {
		t.Run(when, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t, "guests = [101]\n\n[retention]\nkeep_last = 1\n\n[file_integrity]\nfull_download_schedule = \"0 4 * * *\"\n")
			s := w.begin(t)
			w.at(t, s, 1, "05:00")
			w.at(t, s, 1, "05:00")
			w.counts(t, 101, 1, 1)
			c := newChild(t, w)
			crashed := 0
			for at := 1; ; at++ {
				situation := "killed " + when + " call " + strconv.Itoa(at)
				w.clock = w.clock.AddDate(0, 0, 1)
				err := c.command(t, at, when).Run()
				w.protects(t, 101, situation)
				if err == nil {
					if c.calls(t) >= at {
						t.Fatalf("%s: it survived", situation)
					}
					break
				}
				crashed++
				if err := c.command(t, 0, "").Run(); err != nil {
					t.Fatalf("%s: the restart failed: %s", situation, err)
				}
				w.protects(t, 101, situation+" and restarted")
			}
			if crashed < 5 {
				t.Errorf("crashed only %d times", crashed)
			}
			w.clock = w.clock.AddDate(0, 0, 1)
			if err := c.command(t, 0, "").Run(); err != nil {
				t.Fatal(err)
			}
			w.counts(t, 101, 1, 1)
			if files := localrclone.Files(t, w.stored); len(files) != 2 {
				t.Errorf("the storage holds %d files", len(files))
			}
		})
	}
}

func TestCrashWhileDeletingLocally(t *testing.T) {
	t.Parallel()
	w := newWorld(t, "guests = [101]\n\n[file_integrity]\ndownload_after_upload = true\n")
	s := w.begin(t)
	w.at(t, s, 1, "02:00")
	c := newChild(t, w)
	w.clock = w.clock.AddDate(0, 0, 1)
	command := c.command(t, 0, "")
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	w.server.OnDelete(func() { command.Process.Kill() })
	if err := command.Wait(); err == nil {
		t.Fatal("it was not killed")
	}
	w.protects(t, 101, "killed while deleting")
	w.server.OnDelete(nil)
	w.clock = w.clock.AddDate(0, 0, 1)
	if err := c.command(t, 0, "").Run(); err != nil {
		t.Fatal(err)
	}
	w.counts(t, 101, 1, 3)
}

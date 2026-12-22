package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"slices"
	"strconv"
	"syscall"

	"golang.org/x/term"

	"github.com/aaronburt/pve-offsite/internal/backup"
	"github.com/aaronburt/pve-offsite/internal/config"
	"github.com/aaronburt/pve-offsite/internal/offsite"
	"github.com/aaronburt/pve-offsite/internal/service"
	"github.com/aaronburt/pve-offsite/internal/setup"
	"github.com/aaronburt/pve-offsite/internal/webhook"
)

const usage = `Usage:
  pve-offsite                                 print the version
  pve-offsite setup                           answer questions to create the configuration
  pve-offsite print-config                    print a config.toml to edit, with every default
  pve-offsite check-config [--config <path>] [--offline]
                                              check the configuration, and unless offline,
                                              Proxmox and the offsite storage
  pve-offsite run [--config <path>]           back up, verify and clean up on schedule until
                                              stopped
  pve-offsite backup [--config <path>] <id>...
                                              back up these guests and upload the backups
  pve-offsite verify [--config <path>] <id>...
                                              download the newest offsite copy of these guests
                                              and compare it with the original
`

const configFolder = "/config"

var version = "dev"

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stdout, "pve-offsite "+version)
		return 0
	}
	if args[0] == "setup" && len(args) == 1 {
		return runSetup(stdout, stderr)
	}
	if args[0] == "print-config" && len(args) == 1 {
		fmt.Fprint(stdout, config.Starter)
		return 0
	}
	commands := map[string]func(context.Context, *config.Config, []int, io.Writer, io.Writer) int{"backup": runBackup, "verify": runVerify, "run": runService}
	command, found := commands[args[0]]
	takesGuests := found && args[0] != "run"
	if args[0] != "check-config" && !found {
		fmt.Fprint(stderr, usage)
		return 2
	}
	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() { fmt.Fprint(stderr, usage) }
	path := flags.String("config", configFolder+"/config.toml", "")
	offline := false
	if !found {
		flags.BoolVar(&offline, "offline", false, "")
	}
	if err := flags.Parse(args[1:]); errors.Is(err, flag.ErrHelp) {
		return 0
	} else if err != nil {
		return 2
	}
	ids, err := guestIDs(flags.Args())
	if err != nil || takesGuests != (len(ids) > 0) {
		fmt.Fprint(stderr, usage)
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if !found {
		return checkConfig(ctx, *path, offline, stdout, stderr)
	}
	loaded, err := config.Load(*path)
	if err != nil {
		return report(*path, err, stderr)
	}
	if takesGuests {
		unlock, err := service.Lock(ctx, loaded.StatePath, func() {
			fmt.Fprintln(stdout, "Waiting for another pve-offsite to finish what it is doing.")
		})
		if err != nil {
			return report("the state folder", err, stderr)
		}
		defer unlock()
	}
	return command(ctx, loaded, ids, stdout, stderr)
}

func runService(ctx context.Context, loaded *config.Config, _ []int, stdout, stderr io.Writer) int {
	store, err := offsite.Open(loaded)
	if err != nil {
		return report("the offsite storage", err, stderr)
	}
	defer store.Close()
	log := slog.New(slog.NewTextHandler(stdout, &slog.HandlerOptions{Level: loaded.LogLevel}))
	service.New(loaded, store, version, log).Run(ctx)
	return 0
}

func guestIDs(args []string) ([]int, error) {
	var ids []int
	for _, arg := range args {
		id, err := strconv.Atoi(arg)
		if err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, nil
}

func runSetup(stdout, stderr io.Writer) int {
	input := int(os.Stdin.Fd())
	if !term.IsTerminal(input) {
		fmt.Fprintln(stderr, "setup asks questions, so it needs a terminal. With Docker, add -it after docker run.")
		return 2
	}
	terminal := setup.Terminal{In: os.Stdin, Out: stdout, ReadHidden: func() (string, error) {
		text, err := term.ReadPassword(input)
		return string(text), err
	}}
	if err := setup.Run(configFolder, terminal); err != nil {
		fmt.Fprintf(stderr, "\n%s\n", err)
		return 1
	}
	return checkConfig(context.Background(), configFolder+"/config.toml", false, stdout, stderr)
}

func checkConfig(ctx context.Context, path string, offline bool, stdout, stderr io.Writer) int {
	loaded, err := config.Load(path)
	if err != nil {
		return report(path, err, stderr)
	}
	warn(loaded.Warnings(), stdout)
	fmt.Fprintln(stdout, path+" and its rclone.conf are valid.")
	if offline {
		fmt.Fprintln(stdout, "Proxmox, the offsite storage and the webhook were not contacted.")
		return 0
	}
	code := 0
	if runner, err := backup.Prepare(ctx, loaded); err != nil {
		code = report("Proxmox", err, stderr)
	} else {
		warn(runner.Warnings, stdout)
		fmt.Fprintf(stdout, "Proxmox is ready. Guests to back up on node %s: %d\n", runner.Node, len(runner.Guests))
	}
	if store, err := openStore(ctx, loaded); err != nil {
		code = report("the offsite storage", err, stderr)
	} else {
		defer store.Close()
		fmt.Fprintln(stdout, "The offsite storage is ready. A small encrypted test file was uploaded, downloaded and compared.")
	}
	test := webhook.Report{Event: webhook.Test, Message: "This is a test report from check-config."}
	if err := webhook.New(loaded.Webhook, version).Send(ctx, test); err != nil {
		code = report("the webhook", err, stderr)
	} else if loaded.Webhook != nil {
		fmt.Fprintln(stdout, "The webhook accepted a test report.")
	}
	return code
}

func openStore(ctx context.Context, loaded *config.Config) (*offsite.Store, error) {
	store, err := offsite.Open(loaded)
	if err != nil {
		return nil, err
	}
	if err := store.Check(ctx); err != nil {
		return nil, errors.Join(err, store.Close())
	}
	return store, nil
}

func runBackup(ctx context.Context, loaded *config.Config, ids []int, stdout, stderr io.Writer) int {
	runner, err := backup.Prepare(ctx, loaded)
	if err != nil {
		return report("Proxmox", err, stderr)
	}
	store, err := openStore(ctx, loaded)
	if err != nil {
		return report("the offsite storage", err, stderr)
	}
	defer store.Close()
	code := 0
	for _, id := range ids {
		position := slices.IndexFunc(runner.Guests, func(guest backup.Guest) bool { return guest.ID == id })
		if position < 0 {
			fmt.Fprintf(stderr, "Guest %d: not backed up, because the configuration does not include it\n", id)
			code = 1
			continue
		}
		fmt.Fprintf(stdout, "Guest %d: backing up\n", id)
		archive, err := runner.Backup(ctx, runner.Guests[position])
		if err != nil {
			fmt.Fprintf(stderr, "Guest %d: no checked backup: %s\n", id, err)
			code = 1
			continue
		}
		for _, note := range archive.Notes {
			fmt.Fprintf(stdout, "Guest %d: Proxmox noted: %s\n", id, note)
		}
		fmt.Fprintf(stdout, "Guest %d: local copy checked: %s (%d bytes, SHA-256 %s)\n", id, archive.Path, archive.Size, archive.SHA256)
		fmt.Fprintf(stdout, "Guest %d: uploading\n", id)
		uploaded, err := store.Upload(ctx, archive)
		if uploaded == nil {
			fmt.Fprintf(stderr, "Guest %d: not offsite: %s\n", id, err)
			code = 1
			continue
		}
		if err == nil && uploaded.Verified.IsZero() {
			fmt.Fprintf(stdout, "Guest %d: uploaded, not verified yet: %s\n", id, uploaded.Location)
			continue
		}
		code = max(code, reportVerified(uploaded, err, stdout, stderr))
	}
	return code
}

func runVerify(ctx context.Context, loaded *config.Config, ids []int, stdout, stderr io.Writer) int {
	store, err := offsite.Open(loaded)
	if err != nil {
		return report("the offsite storage", err, stderr)
	}
	defer store.Close()
	code := 0
	for _, id := range ids {
		copies, err := store.Copies(id)
		if err == nil && len(copies) == 0 {
			err = errors.New("no upload is recorded for this guest")
		}
		if err != nil {
			fmt.Fprintf(stderr, "Guest %d: nothing to verify: %s\n", id, err)
			code = 1
			continue
		}
		fmt.Fprintf(stdout, "Guest %d: downloading %s\n", id, copies[0].Location)
		code = max(code, reportVerified(copies[0], store.Verify(ctx, copies[0]), stdout, stderr))
	}
	return code
}

func reportVerified(record *offsite.Copy, err error, stdout, stderr io.Writer) int {
	if err != nil {
		fmt.Fprintf(stderr, "Guest %d: not verified: %s\n", record.Guest, err)
		return 1
	}
	fmt.Fprintf(stdout, "Guest %d: verified by a full download: %s\n", record.Guest, record.Location)
	return 0
}

func warn(warnings []string, stdout io.Writer) {
	for _, warning := range warnings {
		fmt.Fprintln(stdout, "Warning: "+warning)
	}
}

func report(subject string, err error, stderr io.Writer) int {
	var problems config.Problems
	if !errors.As(err, &problems) {
		problems = config.Problems{err.Error()}
	}
	fmt.Fprintf(stderr, "Problems found in %s: %d\n", subject, len(problems))
	for _, problem := range problems {
		fmt.Fprintln(stderr, "- "+problem)
	}
	return 1
}

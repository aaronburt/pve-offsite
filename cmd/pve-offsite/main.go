package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/aaronburt/pve-offsite/internal/config"
)

const usage = `Usage:
  pve-offsite                                 print the version
  pve-offsite check-config [--config <path>]  check the configuration
`

var version = "dev"

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stdout, "pve-offsite "+version)
		return 0
	}
	if args[0] != "check-config" {
		fmt.Fprint(stderr, usage)
		return 2
	}
	flags := flag.NewFlagSet("check-config", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() { fmt.Fprint(stderr, usage) }
	path := flags.String("config", "/config/config.toml", "")
	if err := flags.Parse(args[1:]); errors.Is(err, flag.ErrHelp) {
		return 0
	} else if err != nil {
		return 2
	}
	if flags.NArg() > 0 {
		fmt.Fprint(stderr, usage)
		return 2
	}
	return checkConfig(*path, stdout, stderr)
}

func checkConfig(path string, stdout, stderr io.Writer) int {
	loaded, err := config.Load(path)
	var problems config.Problems
	if errors.As(err, &problems) {
		fmt.Fprintf(stderr, "Problems found in %s: %d\n", path, len(problems))
		for _, problem := range problems {
			fmt.Fprintln(stderr, "- "+problem)
		}
		return 1
	}
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	for _, warning := range loaded.Warnings() {
		fmt.Fprintln(stdout, "Warning: "+warning)
	}
	fmt.Fprintln(stdout, path+" and its rclone.conf are valid.")
	fmt.Fprintln(stdout, "Proxmox, the offsite storage and the webhook were not contacted.")
	return 0
}

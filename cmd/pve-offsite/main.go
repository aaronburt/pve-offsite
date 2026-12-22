package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"golang.org/x/term"

	"github.com/aaronburt/pve-offsite/internal/config"
	"github.com/aaronburt/pve-offsite/internal/setup"
)

const usage = `Usage:
  pve-offsite                                 print the version
  pve-offsite setup                           answer questions to create the configuration
  pve-offsite print-config                    print a config.toml to edit, with every default
  pve-offsite check-config [--config <path>]  check the configuration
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
	if args[0] != "check-config" {
		fmt.Fprint(stderr, usage)
		return 2
	}
	flags := flag.NewFlagSet("check-config", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() { fmt.Fprint(stderr, usage) }
	path := flags.String("config", configFolder+"/config.toml", "")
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
	return checkConfig(configFolder+"/config.toml", stdout, stderr)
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

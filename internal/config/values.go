package config

import (
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"math"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/robfig/cron/v3"
)

var (
	cronLine        = cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow)
	sizeText        = regexp.MustCompile(`^(\d+)([KMGT])(?:iB)?$`)
	durationText    = regexp.MustCompile(`^(\d{1,5})([mhd])$`)
	fingerprintText = regexp.MustCompile(`^[0-9A-Fa-f]{2}(:[0-9A-Fa-f]{2})+$`)
	headerName      = regexp.MustCompile("^[!#$%&'*+.^_`|~0-9A-Za-z-]+$")
	controls        = regexp.MustCompile(`[\x00-\x08\x0a-\x1f\x7f]`)
	blanks          = regexp.MustCompile(`[\s\x00-\x1f\x7f]`)
)

func matching(pattern, message string) func(string) (string, error) {
	expression := regexp.MustCompile(pattern)
	return func(text string) (string, error) {
		if !expression.MatchString(text) {
			return "", errors.New(message)
		}
		return text, nil
	}
}

func proxmoxURL(text string) (string, error) {
	address, err := url.Parse(text)
	if err != nil || address.Scheme != "https" || address.Hostname() == "" || !validPort(address.Port()) ||
		address.User != nil || strings.Trim(address.Path, "/") != "" || address.RawQuery != "" || address.Fragment != "" {
		return "", errors.New("must be an https address with a port and nothing after it, such as https://192.0.2.10:8006")
	}
	return "https://" + address.Host, nil
}

func tokenSecret(text string) error {
	if blanks.MatchString(text) {
		return errors.New("must hold only the token secret, but it contains spaces or line breaks")
	}
	return nil
}

func webhookURL(text string) error {
	address, err := url.Parse(text)
	if err != nil || (address.Scheme != "https" && address.Scheme != "http") || address.Hostname() == "" || blanks.MatchString(text) {
		return errors.New("must hold a full http or https address")
	}
	return nil
}

func headerValue(text string) error {
	if controls.MatchString(text) {
		return errors.New("must hold a single line of text")
	}
	return nil
}

func validPort(text string) bool {
	port, err := strconv.Atoi(text)
	return err == nil && port >= 1 && port <= 65535
}

func fingerprint(text string) ([]byte, error) {
	digest, err := hex.DecodeString(strings.ReplaceAll(text, ":", ""))
	if err != nil || len(digest) != sha256.Size || !fingerprintText.MatchString(text) {
		return nil, errors.New("must be a SHA-256 fingerprint: 32 pairs of hex digits separated by colons")
	}
	return digest, nil
}

func certificates(path string) (*x509.CertPool, error) {
	data, err := readFile(path)
	if err != nil {
		return nil, err
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(data) {
		return nil, errors.New("points to a file with no PEM certificate in it")
	}
	return pool, nil
}

func readableFolder(path string) (string, error) {
	if _, err := absolute(path); err != nil {
		return "", err
	}
	folder, err := os.Open(path)
	if err != nil {
		return "", unusable("can't be read", err)
	}
	defer folder.Close()
	if _, err := folder.Readdirnames(1); err != nil && err != io.EOF {
		return "", unusable("can't be read as a folder", err)
	}
	return path, nil
}

func writableFolder(path string) (string, error) {
	if _, err := absolute(path); err != nil {
		return "", err
	}
	probe, err := os.CreateTemp(path, ".check-config-*")
	if err != nil {
		return "", unusable("can't be written to", err)
	}
	probe.Close()
	if err := os.Remove(probe.Name()); err != nil {
		return "", unusable("can't have files deleted from it", err)
	}
	return path, nil
}

func schedule(text string) (cron.Schedule, error) {
	if len(strings.Fields(text)) == 5 {
		parsed, err := cronLine.Parse(text)
		if err == nil && parsed.Next(time.Now()).IsZero() {
			return nil, errors.New("is a schedule that never comes round")
		}
		if err == nil {
			return parsed, nil
		}
	}
	return nil, errors.New(`must be a five-field cron line, such as "0 2 * * *", with Sunday as 0`)
}

func everyGapWithin(planned cron.Schedule, limit time.Duration) bool {
	run := planned.Next(time.Now().UTC())
	for end := run.AddDate(1, 0, 0); run.Before(end); {
		next := planned.Next(run)
		if next.IsZero() || next.Sub(run) > limit {
			return false
		}
		run = next
	}
	return true
}

func timezone(name string) (*time.Location, error) {
	location, err := time.LoadLocation(name)
	if err != nil || name == "" || name == "Local" {
		return nil, errors.New("must be a time zone name, such as Europe/London or UTC")
	}
	return location, nil
}

func size(text string) (int64, error) {
	if text == "0" {
		return 0, nil
	}
	if parts := sizeText.FindStringSubmatch(text); parts != nil {
		shift := 10 * (1 + strings.Index("KMGT", parts[2]))
		number, err := strconv.ParseInt(parts[1], 10, 64)
		if err == nil && number <= math.MaxInt64>>shift {
			return number << shift, nil
		}
	}
	return 0, errors.New(`must be a whole number followed by K, M, G or T, such as "20M" or "100GiB", or "0" for no limit`)
}

func duration(text string) (time.Duration, error) {
	parts := durationText.FindStringSubmatch(text)
	if parts == nil {
		return 0, errors.New(`must be a whole number followed by m, h or d, such as "90m" or "35d"`)
	}
	number, err := strconv.Atoi(parts[1])
	units := map[string]time.Duration{"m": time.Minute, "h": time.Hour, "d": 24 * time.Hour}
	return time.Duration(number) * units[parts[2]], err
}

func heartbeat(text string) (time.Duration, error) {
	if text == "0" {
		return 0, nil
	}
	interval, err := duration(text)
	if err != nil || interval < time.Minute || interval > 24*time.Hour {
		return 0, errors.New(`must be from "1m" to "24h", or "0" to turn it off`)
	}
	return interval, nil
}

func logLevel(text string) (slog.Level, error) {
	levels := map[string]slog.Level{"debug": slog.LevelDebug, "info": slog.LevelInfo, "warn": slog.LevelWarn, "error": slog.LevelError}
	level, found := levels[text]
	if !found {
		return 0, errors.New("must be debug, info, warn or error")
	}
	return level, nil
}

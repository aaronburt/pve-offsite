package service

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"time"

	"github.com/aaronburt/pve-offsite/internal/offsite"
	"github.com/aaronburt/pve-offsite/internal/webhook"
)

func (s *Service) report(ctx context.Context, report webhook.Report) {
	level := slog.LevelInfo
	switch report.Event {
	case webhook.Failed:
		level = slog.LevelError
	case webhook.Warning:
		level = slog.LevelWarn
	}
	s.log.Log(ctx, level, report.Message, "event", report.Event)
	for _, note := range report.Notes {
		s.log.Info("Proxmox noted: "+note, "guest", report.Guest)
	}
	if err := s.sender.Send(ctx, report, s.delays...); err != nil {
		s.log.Error("a report was not delivered", "event", report.Event, "problem", err)
	}
}

func (s *Service) fail(ctx context.Context, current *state, issue string, report webhook.Report) {
	report.Event = webhook.Failed
	current.Problems[issue] = report.Message
	s.report(ctx, report)
}

func (s *Service) failOnce(ctx context.Context, current *state, issue string, report webhook.Report) {
	if _, known := current.Problems[issue]; !known {
		s.fail(ctx, current, issue, report)
		return
	}
	current.Problems[issue] = report.Message
	s.log.Error(report.Message)
}

func (s *Service) beat(ctx context.Context) {
	if s.settings.Webhook == nil || s.settings.Webhook.Heartbeat == 0 {
		return
	}
	for {
		rest(ctx, s.settings.Webhook.Heartbeat)
		if ctx.Err() != nil {
			return
		}
		if err := s.sender.Send(ctx, s.heartbeat()); err != nil {
			s.log.Error("a heartbeat was not delivered", "problem", err)
		}
	}
}

func (s *Service) heartbeat() webhook.Report {
	status := &webhook.Status{Problems: []string{}, Warnings: []string{}}
	current, err := loadState(s.settings.StatePath)
	if err == nil {
		status.NextBackup = s.nextRun(current).UTC()
		for _, issue := range slices.Sorted(maps.Keys(current.Problems)) {
			status.Problems = append(status.Problems, current.Problems[issue])
		}
		status.Warnings = append(status.Warnings, current.Warnings...)
	} else {
		status.Problems = append(status.Problems, err.Error())
	}
	records, err := offsite.Records(offsite.RecordsFolder(s.settings))
	if err != nil {
		status.Problems = append(status.Problems, err.Error())
	}
	for _, record := range records {
		status.LastUploaded = latest(status.LastUploaded, record.Uploaded)
		status.LastVerified = latest(status.LastVerified, record.Verified)
	}
	if job := s.job.Load(); job != nil {
		status.Job, status.JobStarted = job.name, job.since.UTC().Truncate(time.Second)
	}
	return webhook.Report{Event: webhook.Heartbeat, Message: fmt.Sprintf("Running. Problems: %d", len(status.Problems)), Status: status}
}

func latest(a, b time.Time) time.Time {
	if b.After(a) {
		return b.Truncate(time.Second)
	}
	return a
}

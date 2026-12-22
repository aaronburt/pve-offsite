package webhook

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"

	"github.com/aaronburt/pve-offsite/internal/config"
)

const (
	Started   = "started"
	Uploaded  = "uploaded"
	Verified  = "verified"
	Failed    = "failed"
	Warning   = "warning"
	Heartbeat = "heartbeat"
	Test      = "test"
)

type Report struct {
	Event   string    `json:"event"`
	Time    time.Time `json:"time"`
	Version string    `json:"version"`
	Message string    `json:"message"`
	Guest   int       `json:"guest,omitempty"`
	Archive string    `json:"archive,omitempty"`
	Size    int64     `json:"size,omitempty"`
	SHA256  string    `json:"sha256,omitempty"`
	Notes   []string  `json:"notes,omitempty"`
	Status  *Status   `json:"status,omitempty"`
}

type Status struct {
	LastUploaded time.Time `json:"last_uploaded,omitzero"`
	LastVerified time.Time `json:"last_verified,omitzero"`
	NextBackup   time.Time `json:"next_backup,omitzero"`
	Job          string    `json:"job,omitempty"`
	JobStarted   time.Time `json:"job_started,omitzero"`
	Problems     []string  `json:"problems"`
	Warnings     []string  `json:"warnings"`
}

type Sender struct {
	settings *config.Webhook
	version  string
	client   *http.Client
}

func New(settings *config.Webhook, version string) *Sender {
	return &Sender{settings: settings, version: version, client: &http.Client{
		Timeout:       15 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

func (s *Sender) Send(ctx context.Context, report Report, delays ...time.Duration) error {
	if s.settings == nil {
		return nil
	}
	report.Version = s.version
	if report.Time.IsZero() {
		report.Time = time.Now()
	}
	report.Time = report.Time.UTC().Truncate(time.Second)
	body, err := json.Marshal(report)
	if err != nil {
		return err
	}
	for {
		err := s.post(ctx, body)
		if err == nil || len(delays) == 0 {
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(delays[0]):
			delays = delays[1:]
		}
	}
}

func (s *Sender) post(ctx context.Context, body []byte) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, s.settings.URL.Reveal(), bytes.NewReader(body))
	if err != nil {
		return errors.New("the webhook address can't be used")
	}
	for name, value := range s.settings.Headers {
		request.Header.Set(name, value.Reveal())
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := s.client.Do(request)
	var failure *url.Error
	if errors.As(err, &failure) {
		return fmt.Errorf("the webhook can't be reached: %w", failure.Err)
	}
	if err != nil {
		return err
	}
	defer response.Body.Close()
	io.Copy(io.Discard, io.LimitReader(response.Body, 1<<20))
	switch {
	case response.StatusCode >= 300 && response.StatusCode < 400:
		return fmt.Errorf("the webhook answered %d, a redirect, which is not followed so that its headers stay private; use the final address", response.StatusCode)
	case response.StatusCode < 200 || response.StatusCode > 299:
		return fmt.Errorf("the webhook answered %d %s", response.StatusCode, http.StatusText(response.StatusCode))
	}
	return nil
}

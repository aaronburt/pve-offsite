package proxmox

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/aaronburt/pve-offsite/internal/config"
)

const largestAnswer = 64 << 20

type Client struct {
	address       string
	authorization string
	http          *http.Client
}

type Refusal struct {
	Code   int
	Reason string
}

func (r *Refusal) Error() string {
	return "Proxmox answered " + r.Reason
}

func New(settings config.Proxmox) *Client {
	return &Client{
		address:       settings.URL + "/api2/json",
		authorization: "PVEAPIToken=" + settings.TokenID + "=" + settings.TokenSecret.Reveal(),
		http: &http.Client{
			Timeout: 2 * time.Minute,
			Transport: &http.Transport{
				DialContext:         (&net.Dialer{Timeout: 15 * time.Second}).DialContext,
				TLSClientConfig:     trust(settings),
				TLSHandshakeTimeout: 15 * time.Second,
				IdleConnTimeout:     2 * time.Second,
			},
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

func trust(settings config.Proxmox) *tls.Config {
	if settings.Fingerprint == nil {
		return &tls.Config{RootCAs: settings.Authorities}
	}
	return &tls.Config{
		InsecureSkipVerify: true,
		VerifyConnection: func(state tls.ConnectionState) error {
			digest := sha256.Sum256(state.PeerCertificates[0].Raw)
			if !bytes.Equal(digest[:], settings.Fingerprint) {
				found := strings.ReplaceAll(fmt.Sprintf("% X", digest), " ", ":")
				return fmt.Errorf("the server's certificate does not match proxmox.fingerprint; it has %s", found)
			}
			return nil
		},
	}
}

func (c *Client) get(ctx context.Context, path string, query url.Values, answer any) error {
	if len(query) > 0 {
		path += "?" + query.Encode()
	}
	return c.send(ctx, http.MethodGet, path, nil, answer)
}

func (c *Client) send(ctx context.Context, method, path string, form url.Values, answer any) error {
	request, err := http.NewRequestWithContext(ctx, method, c.address+path, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	request.Header.Set("Authorization", c.authorization)
	if form != nil {
		request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	response, err := c.http.Do(request)
	if err != nil {
		return explain(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, largestAnswer))
	if err != nil {
		return fmt.Errorf("the answer from Proxmox was cut short: %w", err)
	}
	if response.StatusCode != http.StatusOK {
		return refusal(response, body)
	}
	if err := json.Unmarshal(body, &struct{ Data any }{answer}); err != nil {
		return fmt.Errorf("the answer from Proxmox was not understood: %w", err)
	}
	return nil
}

func explain(err error) error {
	var failure *url.Error
	if errors.As(err, &failure) {
		err = failure.Err
	}
	var untrusted *tls.CertificateVerificationError
	if errors.As(err, &untrusted) {
		return fmt.Errorf("the server's certificate is not trusted; set proxmox.fingerprint or proxmox.ca_file: %w", untrusted.Err)
	}
	return fmt.Errorf("Proxmox can't be reached: %w", err)
}

func refusal(response *http.Response, body []byte) error {
	if response.StatusCode == http.StatusUnauthorized {
		return &Refusal{response.StatusCode, "401, so the API token was refused; check proxmox.token_id and its secret"}
	}
	reason := strings.TrimSpace(response.Status)
	var details struct{ Errors map[string]string }
	if json.Unmarshal(body, &details) == nil {
		for name, text := range details.Errors {
			reason += "; " + name + ": " + strings.TrimSpace(text)
		}
	}
	return &Refusal{response.StatusCode, reason}
}

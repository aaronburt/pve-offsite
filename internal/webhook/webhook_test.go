package webhook

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aaronburt/pve-offsite/internal/config"
)

func sender(t *testing.T, address string) *Sender {
	t.Helper()
	dir := t.TempDir()
	for name, text := range map[string]string{"url": address, "header": "marker"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	rclone, err := filepath.Abs("../config/testdata/rclone.conf")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "config.toml")
	text := strings.NewReplacer("DIR", dir, "RCLONE", rclone).Replace(`[proxmox]
url = "https://192.0.2.10:8006"
token_id = "offsite@pve!backup"
token_secret_file = "DIR/header"
[backup]
storage = "offsite-dump"
path = "DIR"
[destination]
remote = "encrypted:"
rclone_config = "RCLONE"
[state]
path = "DIR"
[webhook]
url_file = "DIR/url"
[webhook.header_files]
X-Api-Key = "DIR/header"
`)
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	settings, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	return New(settings.Webhook, "1.2")
}

func TestSend(t *testing.T) {
	var body, key string
	answers := []int{500, 200}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		data := make([]byte, 4096)
		count, _ := request.Body.Read(data)
		body, key = string(data[:count]), request.Header.Get("X-Api-Key")
		w.WriteHeader(answers[0])
		answers = answers[1:]
	}))
	defer server.Close()
	if err := sender(t, server.URL).Send(t.Context(), Report{Event: Uploaded, Message: "example", Guest: 101}, 0); err != nil {
		t.Fatal(err)
	}
	if key != "marker" || !strings.HasPrefix(body, `{"event":"uploaded","time":"20`) || !strings.HasSuffix(body, `Z","version":"1.2","message":"example","guest":101}`) {
		t.Errorf("sent %s with the key %q", body, key)
	}
}

func TestSendFailure(t *testing.T) {
	followed := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		followed = followed || request.URL.Path == "/followed"
		if request.URL.Path == "/redirect" {
			http.Redirect(w, request, "/followed", http.StatusTemporaryRedirect)
			return
		}
		w.WriteHeader(http.StatusForbidden)
	}))
	for address, want := range map[string]string{
		server.URL + "/private-path": "the webhook answered 403 Forbidden",
		server.URL + "/redirect":     "a redirect, which is not followed",
		"http://127.0.0.1:1/private": "the webhook can't be reached",
	} {
		err := sender(t, address).Send(t.Context(), Report{Event: Test})
		if err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "private-path") || strings.Contains(err.Error(), "/private") || strings.Contains(err.Error(), "marker") {
			t.Errorf("got the error %v, want %q", err, want)
		}
	}
	if followed {
		t.Error("the redirect was followed")
	}
	if err := New(nil, "").Send(t.Context(), Report{}); err != nil {
		t.Error(err)
	}
}

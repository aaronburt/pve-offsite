package fakeproxmox

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/klauspost/compress/zstd"
)

const (
	Node          = "pve"
	Storage       = "offsite-dump"
	Authorization = "PVEAPIToken=offsite@pve!backup=marker"
	task          = "UPID:pve:0000A1B2:00C3D4E5:6766F0A0:vzdump:101:offsite@pve!backup:"
)

type Object = map[string]any

type Server struct {
	*httptest.Server
	Folder string

	mutex     sync.Mutex
	answers   map[string]any
	failures  map[string][]int
	backups   []url.Values
	archives  []Object
	written   int
	deletions []string
	onBackup  func(*Server, int)
	onDelete  func()
	polls     int
	PollsLeft int
	Result    string
	Log       []string
}

func New(t *testing.T) *Server {
	t.Helper()
	granted := Object{"VM.Audit": 1, "VM.Backup": 1}
	s := &Server{
		Folder:    t.TempDir(),
		PollsLeft: 2,
		Result:    "OK",
		failures:  map[string][]int{},
		onBackup:  func(s *Server, guest int) { s.Write(guest, Content(guest)) },
		answers: map[string]any{
			"/nodes":          []Object{{"node": Node, "status": "online"}},
			"/nodes/pve/qemu": []Object{{"vmid": 101, "name": "web", "status": "running"}},
			"/nodes/pve/lxc":  []Object{{"vmid": "102", "name": "dns", "status": "running"}, {"vmid": 103, "name": "media", "status": "running"}},
			"/nodes/pve/lxc/102/feature?feature=snapshot": Object{"hasFeature": 1},
			"/nodes/pve/lxc/103/feature?feature=snapshot": Object{"hasFeature": 0},
			"/nodes/pve/storage": []Object{
				{"storage": Storage, "type": "dir", "content": "backup", "active": 1, "enabled": 1, "avail": 1 << 40},
			},
			"/nodes/pve/vzdump/defaults?storage=offsite-dump": Object{"prune-backups": "keep-all=1"},
			"/cluster/resources?type=vm": []Object{
				{"vmid": 101, "uid": "aaaaaaaaaaaaaaaaaaaa"}, {"vmid": 102, "uid": "bbbbbbbbbbbbbbbbbbbb"}, {"vmid": 103},
			},
			"/access/permissions":                            Object{"/vms": granted, "/storage/offsite-dump": Object{"Datastore.AllocateSpace": 1}},
			"/access/permissions?path=/storage/offsite-dump": Object{"/storage/offsite-dump": Object{"Datastore.AllocateSpace": 1}},
			"/access/permissions?path=/vms/101":              Object{"/vms/101": granted},
			"/access/permissions?path=/vms/102":              Object{"/vms/102": granted},
			"/access/permissions?path=/vms/103":              Object{"/vms/103": granted},
		},
	}
	s.Server = httptest.NewTLSServer(http.HandlerFunc(s.serve))
	t.Cleanup(s.Close)
	return s
}

func Content(guest int) []byte {
	if guest == 101 {
		return append([]byte("VMA\x00"), bytes.Repeat([]byte("disk "), 1<<16)...)
	}
	content := bytes.Repeat([]byte("file "), 1<<16)
	copy(content[257:], "ustar")
	return content
}

func Compress(content []byte, options ...zstd.EOption) []byte {
	encoder, err := zstd.NewWriter(nil, options...)
	if err != nil {
		panic(err)
	}
	return encoder.EncodeAll(content, nil)
}

func (s *Server) Answer(path string, answer any) {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	s.answers[path] = answer
}

func (s *Server) Fail(path string, codes ...int) {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	s.failures[path] = codes
}

func (s *Server) OnBackup(action func(*Server, int)) {
	s.onBackup = action
}

func (s *Server) OnDelete(action func()) {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	s.onDelete = action
}

func (s *Server) Backups() []url.Values {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	return s.backups
}

func (s *Server) Deletions() []string {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	return s.deletions
}

func (s *Server) Archives() []Object {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	return slices.Clone(s.archives)
}

func (s *Server) delete(volume string) bool {
	position := slices.IndexFunc(s.archives, func(archive Object) bool { return archive["volid"] == volume })
	if position < 0 {
		return false
	}
	if err := os.Remove(filepath.Join(s.Folder, filepath.Base(volume))); err != nil {
		panic(err)
	}
	s.archives = slices.Delete(s.archives, position, position+1)
	s.deletions = append(s.deletions, filepath.Base(volume))
	return true
}

func (s *Server) Write(guest int, content []byte) string {
	return s.WriteRaw(guest, Compress(content))
}

func (s *Server) WriteRaw(guest int, data []byte) string {
	kind, extension := "lxc", "tar"
	if guest == 101 {
		kind, extension = "qemu", "vma"
	}
	created := 1798000000 + s.written
	name := fmt.Sprintf("vzdump-%s-%d-2026_12_22-02_%02d_%02d.%s.zst", kind, guest, s.written/60, s.written%60, extension)
	s.written++
	if err := os.WriteFile(filepath.Join(s.Folder, name), data, 0o600); err != nil {
		panic(err)
	}
	s.archives = append(s.archives, Object{"volid": Storage + ":backup/" + name, "vmid": guest, "size": len(data), "ctime": created})
	s.Log = append(s.Log, "INFO: creating vzdump archive '/mnt/offsite/dump/"+name+"'")
	return name
}

func (s *Server) serve(w http.ResponseWriter, request *http.Request) {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	path := strings.TrimPrefix(request.URL.Path, "/api2/json")
	if query, err := url.QueryUnescape(request.URL.RawQuery); err == nil && query != "" {
		path += "?" + query
	}
	if request.Header.Get("Authorization") != Authorization {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if codes := s.failures[path]; len(codes) > 0 {
		s.failures[path] = codes[1:]
		if codes[0] != 0 {
			w.WriteHeader(codes[0])
			fmt.Fprint(w, `{"data":null,"errors":{"vmid":"example reason\n"}}`)
			return
		}
	}
	answer, found := s.answers[path]
	contents := "/nodes/pve/storage/offsite-dump/content?content=backup"
	switch {
	case found:
	case path == contents:
		answer = s.archives
	case strings.HasPrefix(path, contents+"&vmid="):
		listed := []Object{}
		for _, archive := range s.archives {
			if strconv.Itoa(archive["vmid"].(int)) == strings.TrimPrefix(path, contents+"&vmid=") {
				listed = append(listed, archive)
			}
		}
		answer = listed
	case path == "/nodes/pve/vzdump" && request.Method == http.MethodPost:
		request.ParseForm()
		s.backups = append(s.backups, request.PostForm)
		s.polls = s.PollsLeft
		answer = task
	case path == "/nodes/pve/tasks/"+task+"/status":
		if s.polls > 0 {
			s.polls--
			answer = Object{"status": "running"}
			break
		}
		if s.polls == 0 {
			s.polls--
			guest, _ := strconv.Atoi(s.backups[len(s.backups)-1].Get("vmid"))
			before := len(s.archives)
			s.onBackup(s, guest)
			for _, archive := range s.archives[before:] {
				archive["notes"] = s.backups[len(s.backups)-1].Get("notes-template")
			}
		}
		answer = Object{"status": "stopped", "exitstatus": s.Result}
	case path == "/nodes/pve/tasks/"+task+"/log?limit=50000":
		lines := []Object{}
		for index, line := range s.Log {
			lines = append(lines, Object{"n": index + 1, "t": line})
		}
		answer = lines
	case strings.HasSuffix(path, "?delay=30") && request.Method == http.MethodDelete:
		volume := strings.TrimPrefix(strings.TrimSuffix(path, "?delay=30"), "/nodes/pve/storage/offsite-dump/content/")
		if !s.delete(volume) {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		if s.onDelete != nil {
			s.onDelete()
		}
	default:
		w.WriteHeader(http.StatusNotImplemented)
		return
	}
	json.NewEncoder(w).Encode(Object{"data": answer})
}

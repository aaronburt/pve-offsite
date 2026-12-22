package proxmox

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
)

const (
	VM        = "qemu"
	Container = "lxc"
)

type number int64

func (n *number) UnmarshalJSON(data []byte) error {
	text := strings.Trim(string(data), `"`)
	switch text {
	case "null", "false", "":
		*n = 0
		return nil
	case "true":
		*n = 1
		return nil
	}
	value, err := strconv.ParseInt(text, 10, 64)
	*n = number(value)
	return err
}

type Guest struct {
	ID       int
	Kind     string
	Name     string
	Template bool
}

type Storage struct {
	Type      string
	Content   []string
	Active    bool
	Available int64
}

type Archive struct {
	Volume    string
	Name      string
	Size      int64
	Created   int64
	Note      string
	Protected bool
}

type Task struct {
	Running bool
	Result  string
}

func (c *Client) Nodes(ctx context.Context) ([]string, error) {
	var listed []struct{ Node string }
	err := c.get(ctx, "/nodes", nil, &listed)
	var names []string
	for _, item := range listed {
		names = append(names, item.Node)
	}
	return names, err
}

func (c *Client) Guests(ctx context.Context, node string) ([]Guest, error) {
	var guests []Guest
	for _, kind := range []string{VM, Container} {
		var listed []struct {
			VMID     number
			Name     string
			Template number
		}
		if err := c.get(ctx, onNode(node, kind), nil, &listed); err != nil {
			return nil, err
		}
		for _, item := range listed {
			guests = append(guests, Guest{ID: int(item.VMID), Kind: kind, Name: item.Name, Template: item.Template == 1})
		}
	}
	return guests, nil
}

func (c *Client) Identity(ctx context.Context, guest int) (string, error) {
	var listed []struct {
		VMID number
		UID  string
	}
	err := c.get(ctx, "/cluster/resources", url.Values{"type": {"vm"}}, &listed)
	for _, item := range listed {
		if int(item.VMID) == guest {
			return item.UID, err
		}
	}
	return "", err
}

func (c *Client) CanSnapshot(ctx context.Context, node string, container int) (bool, error) {
	var answer struct{ HasFeature number }
	err := c.get(ctx, onNode(node, Container, strconv.Itoa(container), "feature"), url.Values{"feature": {"snapshot"}}, &answer)
	return answer.HasFeature == 1, err
}

func (c *Client) Rights(ctx context.Context, at string) (map[string][]string, error) {
	query := url.Values{}
	if at != "" {
		query.Set("path", at)
	}
	var answer map[string]map[string]number
	err := c.get(ctx, "/access/permissions", query, &answer)
	rights := map[string][]string{}
	for place, granted := range answer {
		for right := range granted {
			rights[place] = append(rights[place], right)
		}
	}
	return rights, err
}

func (c *Client) Storage(ctx context.Context, node, name string) (*Storage, error) {
	var listed []struct {
		Storage, Type, Content string
		Active, Avail          number
	}
	if err := c.get(ctx, onNode(node, "storage"), nil, &listed); err != nil {
		return nil, err
	}
	for _, item := range listed {
		if item.Storage == name {
			return &Storage{
				Type:      item.Type,
				Content:   strings.Split(item.Content, ","),
				Active:    item.Active == 1,
				Available: int64(item.Avail),
			}, nil
		}
	}
	return nil, nil
}

func (c *Client) KeepRule(ctx context.Context, node, storage string) (string, error) {
	var answer struct {
		Rule string `json:"prune-backups"`
	}
	err := c.get(ctx, onNode(node, "vzdump", "defaults"), url.Values{"storage": {storage}}, &answer)
	return answer.Rule, err
}

func (c *Client) Archives(ctx context.Context, node, storage string, guest int) ([]Archive, error) {
	query := url.Values{"content": {"backup"}}
	if guest != 0 {
		query.Set("vmid", strconv.Itoa(guest))
	}
	var listed []struct {
		VolID, Notes           string
		Size, CTime, Protected number
	}
	err := c.get(ctx, onNode(node, "storage", storage, "content"), query, &listed)
	var archives []Archive
	for _, item := range listed {
		archives = append(archives, Archive{
			Volume:    item.VolID,
			Name:      path.Base(item.VolID),
			Size:      int64(item.Size),
			Created:   int64(item.CTime),
			Note:      item.Notes,
			Protected: item.Protected == 1,
		})
	}
	return archives, err
}

func (c *Client) DeleteArchive(ctx context.Context, node, storage, volume string) (string, error) {
	var task string
	err := c.send(ctx, http.MethodDelete, onNode(node, "storage", storage, "content", volume)+"?delay=30", nil, &task)
	return task, err
}

func (c *Client) StartBackup(ctx context.Context, node, storage string, guest int, note string) (string, error) {
	form := url.Values{
		"vmid":           {strconv.Itoa(guest)},
		"storage":        {storage},
		"mode":           {"snapshot"},
		"compress":       {"zstd"},
		"remove":         {"0"},
		"notes-template": {note},
	}
	var task string
	if err := c.send(ctx, http.MethodPost, onNode(node, "vzdump"), form, &task); err != nil {
		return "", err
	}
	if !strings.HasPrefix(task, "UPID:") {
		return "", fmt.Errorf("Proxmox did not start a backup, because guest %d is not on node %s", guest, node)
	}
	return task, nil
}

func (c *Client) Task(ctx context.Context, node, id string) (Task, error) {
	var answer struct{ Status, ExitStatus string }
	err := c.get(ctx, onNode(node, "tasks", id, "status"), nil, &answer)
	if err == nil && answer.Status != "running" && answer.Status != "stopped" {
		err = fmt.Errorf("Proxmox gave the unknown task status %q", answer.Status)
	}
	return Task{Running: answer.Status == "running", Result: answer.ExitStatus}, err
}

func (c *Client) TaskLog(ctx context.Context, node, id string) ([]string, error) {
	var answer []struct{ T string }
	err := c.get(ctx, onNode(node, "tasks", id, "log"), url.Values{"limit": {"50000"}}, &answer)
	var lines []string
	for _, line := range answer {
		lines = append(lines, line.T)
	}
	return lines, err
}

func onNode(node string, parts ...string) string {
	location := "/nodes/" + url.PathEscape(node)
	for _, part := range parts {
		location += "/" + url.PathEscape(part)
	}
	return location
}

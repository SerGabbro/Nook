package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

// Entry is a file or folder as the server describes it, with a path
// relative to the synced folder.
type Entry struct {
	Path    string `json:"path"`
	IsDir   bool   `json:"isDir"`
	Size    int64  `json:"size"`
	Mtime   int64  `json:"mtime"` // unix milliseconds
	Sha256  string `json:"sha256"`
	Deleted bool   `json:"deleted"`
	Seq     int64  `json:"seq"`
}

// ConfigFolder is one folder this device is told to sync.
type ConfigFolder struct {
	ID           int64  `json:"id"`
	LocalDir     string `json:"localDir"`
	Paused       bool   `json:"paused"`
	PausedReason string `json:"pausedReason"`
	BrakeAck     int64  `json:"brakeAck"`
}

// Config is the answer of GET /api/sync/v1/config.
type Config struct {
	Version    int64  `json:"version"`
	DeviceName string `json:"deviceName"`
	// Epoch changes when the server was restored from a backup: what this
	// device remembers about the server's files is then no longer true.
	Epoch   string         `json:"epoch"`
	Folders []ConfigFolder `json:"folders"`
}

// FolderStatus is what the daemon reports about one folder.
type FolderStatus struct {
	ID        int64    `json:"id"`
	State     string   `json:"state"` // idle | syncing | error | paused
	Pending   int      `json:"pending"`
	LastError string   `json:"lastError"`
	LastSeq   int64    `json:"lastSeq"`
	Skipped   []string `json:"skipped"`
}

// APIError is an error answer of the server.
type APIError struct {
	Status  int
	Code    string
	Message string
	// Current is what is at the path now, for a 409 "conflict" (nil if nothing).
	Current *Entry
}

func (e *APIError) Error() string {
	return fmt.Sprintf("server answered %d %s: %s", e.Status, e.Code, e.Message)
}

// ErrNotConnected means the server does not know this device's token (it was
// disconnected from the Sync page, or its owner's account is disabled).
var ErrNotConnected = errors.New("this device is not connected to the server any more; run nook-sync up again")

// isCode reports whether err is a server answer with the given error code.
func isCode(err error, code string) bool {
	var api *APIError
	return errors.As(err, &api) && api.Code == code
}

// Client speaks the daemon's protocol (/api/sync/v1/).
type Client struct {
	base  string // "http://pi:8080", no trailing slash
	token string
	http  *http.Client
}

// NewClient returns a client for the server at base. token may be empty
// for the enrollment calls.
func NewClient(base, token string, hc *http.Client) *Client {
	if hc == nil {
		hc = &http.Client{Transport: &http.Transport{
			Proxy: http.ProxyFromEnvironment,
			// No overall timeout: files can be large and long-polls are long.
			// A server that accepts a request and then says nothing is cut
			// off here; a dead connection by TCP keep-alives.
			ResponseHeaderTimeout: 100 * time.Second,
			IdleConnTimeout:       90 * time.Second,
		}}
	}
	return &Client{base: base, token: token, http: hc}
}

func (c *Client) request(ctx context.Context, method, path string, body io.Reader) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return nil, err
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	return req, nil
}

// apiError reads an error answer. A 401 with invalid_token is ErrNotConnected.
func apiError(res *http.Response) error {
	var body struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
		Current *Entry `json:"current"`
	}
	data, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	json.Unmarshal(data, &body)
	if res.StatusCode == http.StatusUnauthorized && body.Error.Code == "invalid_token" {
		return ErrNotConnected
	}
	if body.Error.Code == "" {
		body.Error.Code = "http_" + strconv.Itoa(res.StatusCode)
		body.Error.Message = http.StatusText(res.StatusCode)
	}
	return &APIError{Status: res.StatusCode, Code: body.Error.Code, Message: body.Error.Message, Current: body.Current}
}

// call sends a JSON request and decodes a JSON answer into out (if not nil).
func (c *Client) call(ctx context.Context, timeout time.Duration, method, path string, in, out any) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var body io.Reader
	if in != nil {
		js, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(js)
	}
	req, err := c.request(ctx, method, path, body)
	if err != nil {
		return err
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode >= 300 {
		return apiError(res)
	}
	if out == nil {
		return nil
	}
	return json.NewDecoder(io.LimitReader(res.Body, 64<<20)).Decode(out)
}

const (
	shortCall = 60 * time.Second
	longPoll  = 120 * time.Second // the server holds a long-poll for 60 s
)

func folderPath(id int64, rest string) string {
	return "/api/sync/v1/folders/" + strconv.FormatInt(id, 10) + rest
}

// Config returns what this device should sync. With since >= 0 the server
// answers only once the configuration is newer than that (or after a minute).
func (c *Client) Config(ctx context.Context, since int64) (Config, error) {
	var cfg Config
	p, timeout := "/api/sync/v1/config", shortCall
	if since >= 0 {
		p, timeout = p+"?since="+strconv.FormatInt(since, 10), longPoll
	}
	return cfg, c.call(ctx, timeout, "GET", p, nil, &cfg)
}

// Changes returns one page of what changed in the folder after since.
func (c *Client) Changes(ctx context.Context, folder, since int64) (entries []Entry, latest int64, more bool, err error) {
	var out struct {
		Entries   []Entry `json:"entries"`
		LatestSeq int64   `json:"latestSeq"`
		More      bool    `json:"more"`
	}
	err = c.call(ctx, shortCall, "GET", folderPath(folder, "/changes?since="+strconv.FormatInt(since, 10)), nil, &out)
	return out.Entries, out.LatestSeq, out.More, err
}

// Wait returns when the volume has changed past since, or after a minute.
func (c *Client) Wait(ctx context.Context, folder, since int64) (changed bool, err error) {
	var out struct {
		Changed bool `json:"changed"`
	}
	err = c.call(ctx, longPoll, "GET", folderPath(folder, "/wait?since="+strconv.FormatInt(since, 10)), nil, &out)
	return out.Changed, err
}

// Download copies the content of path to w and returns the hash the server
// has on record for it and its modification time (unix ms).
func (c *Client) Download(ctx context.Context, folder int64, path string, w io.Writer) (sha string, mtime int64, err error) {
	req, err := c.request(ctx, "GET", folderPath(folder, "/file?path="+url.QueryEscape(path)), nil)
	if err != nil {
		return "", 0, err
	}
	res, err := c.http.Do(req)
	if err != nil {
		return "", 0, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return "", 0, apiError(res)
	}
	if _, err := io.Copy(w, res.Body); err != nil {
		return "", 0, err
	}
	mtime, _ = strconv.ParseInt(res.Header.Get("X-Mtime"), 10, 64)
	return res.Header.Get("X-Sha256"), mtime, nil
}

// CreateUpload starts the upload of a file of size bytes meant for path.
func (c *Client) CreateUpload(ctx context.Context, folder, size int64, path string) (id string, chunk int64, err error) {
	var out struct {
		ID        string `json:"id"`
		ChunkSize int64  `json:"chunkSize"`
	}
	err = c.call(ctx, shortCall, "POST", folderPath(folder, "/uploads"), map[string]any{"size": size, "path": path}, &out)
	if err == nil && (out.ID == "" || out.ChunkSize <= 0) {
		err = errors.New("the server's answer to an upload request makes no sense")
	}
	return out.ID, out.ChunkSize, err
}

// UploadOffset asks how many bytes of an upload the server has. ok is false
// if the server no longer knows the upload.
func (c *Client) UploadOffset(ctx context.Context, id string) (offset int64, ok bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, shortCall)
	defer cancel()
	req, err := c.request(ctx, "HEAD", "/api/sync/v1/uploads/"+id, nil)
	if err != nil {
		return 0, false, err
	}
	res, err := c.http.Do(req)
	if err != nil {
		return 0, false, err
	}
	res.Body.Close()
	switch res.StatusCode {
	case http.StatusNoContent:
		offset, err = strconv.ParseInt(res.Header.Get("Upload-Offset"), 10, 64)
		return offset, err == nil, err
	case http.StatusNotFound:
		return 0, false, nil
	case http.StatusUnauthorized:
		return 0, false, ErrNotConnected
	}
	return 0, false, &APIError{Status: res.StatusCode, Code: "http_" + strconv.Itoa(res.StatusCode), Message: http.StatusText(res.StatusCode)}
}

// PutChunk appends n bytes from r at offset and returns the server's new offset.
func (c *Client) PutChunk(ctx context.Context, id string, offset int64, r io.Reader, n int64) (int64, error) {
	req, err := c.request(ctx, "PUT", "/api/sync/v1/uploads/"+id, io.LimitReader(r, n))
	if err != nil {
		return 0, err
	}
	req.ContentLength = n
	req.Header.Set("Upload-Offset", strconv.FormatInt(offset, 10))
	res, err := c.http.Do(req)
	if err != nil {
		return 0, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return 0, apiError(res)
	}
	var out struct {
		Offset int64 `json:"offset"`
	}
	err = json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&out)
	return out.Offset, err
}

// CommitRequest is the body of a commit.
type CommitRequest struct {
	UploadID   string `json:"uploadId"`
	Path       string `json:"path"`
	BaseSha256 string `json:"baseSha256"`
	ConflictOf string `json:"conflictOf,omitempty"`
	Mtime      int64  `json:"mtime,omitempty"`
}

// Commit makes a finished upload the file at req.Path, if the server still
// has the version named by req.BaseSha256 there.
func (c *Client) Commit(ctx context.Context, folder int64, req CommitRequest) (Entry, error) {
	var e Entry
	return e, c.call(ctx, shortCall, "POST", folderPath(folder, "/commit"), req, &e)
}

// Delete moves path to the server's trash, under the same condition.
func (c *Client) Delete(ctx context.Context, folder int64, path, baseSha string) error {
	return c.call(ctx, shortCall, "POST", folderPath(folder, "/delete"), map[string]string{"path": path, "baseSha256": baseSha}, nil)
}

// Mkdir makes a folder on the server (and its parents) unless it is there.
func (c *Client) Mkdir(ctx context.Context, folder int64, path string) error {
	return c.call(ctx, shortCall, "POST", folderPath(folder, "/mkdir"), map[string]string{"path": path}, nil)
}

// Brake tells the server that this device refuses a mass deletion.
func (c *Client) Brake(ctx context.Context, folder int64, deletes, total int) error {
	return c.call(ctx, shortCall, "POST", folderPath(folder, "/brake"), map[string]int{"deletes": deletes, "total": total}, nil)
}

// Status reports how the folders are doing; it is also the heartbeat.
func (c *Client) Status(ctx context.Context, folders []FolderStatus) error {
	if folders == nil {
		folders = []FolderStatus{}
	}
	return c.call(ctx, shortCall, "POST", "/api/sync/v1/status", map[string]any{"folders": folders}, nil)
}

// Enrollment is the answer to "may this device connect?".
type Enrollment struct {
	EnrollID   string `json:"enrollId"`
	Code       string `json:"code"`
	PollSecret string `json:"pollSecret"`
	ApproveURL string `json:"approveUrl"`
	ExpiresIn  int    `json:"expiresIn"` // seconds
	Interval   int    `json:"interval"`  // seconds between polls
}

// Enroll asks the server to connect this device.
func (c *Client) Enroll(ctx context.Context, name, platform, version string) (Enrollment, error) {
	var e Enrollment
	err := c.call(ctx, shortCall, "POST", "/api/sync/v1/enroll", map[string]string{"name": name, "platform": platform, "version": version}, &e)
	return e, err
}

// Enrolled is what a device learns once somebody approved it.
type Enrolled struct {
	Status   string `json:"status"` // pending | approved
	Token    string `json:"token"`
	DeviceID int64  `json:"deviceId"`
	Name     string `json:"name"`
	User     string `json:"user"`
}

// EnrollPoll asks whether the enrollment was approved yet.
func (c *Client) EnrollPoll(ctx context.Context, e Enrollment) (Enrolled, error) {
	var out Enrolled
	err := c.call(ctx, shortCall, "POST", "/api/sync/v1/enroll/"+e.EnrollID+"/poll", map[string]string{"pollSecret": e.PollSecret}, &out)
	return out, err
}

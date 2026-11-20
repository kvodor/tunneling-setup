// Package ros is a minimal RouterOS REST API client.
//
// HTTP Basic auth, JSON bodies and short per-request timeouts: 30 s for GET,
// 120 s for pushing or running a script (the router itself kills a script started
// through the API after 60 s) and 60 s for DELETE. RouterOS reports errors of such
// a script in the response body, so the body is kept in the returned error and
// inspected where that matters.
package ros

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"miktunnel/internal/config"
)

// Values pushed together with every script.
const (
	policy         = "ftp,read,write,policy,test"
	managedComment = "vpn-tunnel: managed by mikrotik-routing"
)

// Client talks to the RouterOS REST API (bash: api_get / api_send / api_del).
type Client struct {
	BaseURL string // http://<host>/rest
	User    string
	Pass    string
	HTTP    *http.Client

	// GetTimeout is the timeout of a GET request (bash: curl -m 30).
	GetTimeout time.Duration
	// SendTimeout is the timeout of a request that pushes or runs a script.
	// bash uses curl -m 600, but the router itself kills a script started through
	// the API after 60 s ('Session closed'), so waiting ten minutes would only
	// hide the problem.
	SendTimeout time.Duration
	// DeleteTimeout is the timeout of a DELETE (bash: curl -m 60).
	DeleteTimeout time.Duration
	// RetryDelay is the pause before the single retry of a failed start
	// (bash: sleep 2).
	RetryDelay time.Duration
	// DryRun, when non-nil, receives every state-changing request instead of
	// sending it: the mode plans the same calls in the same order with the same
	// payloads, but the router keeps its configuration. GET requests are still
	// sent - they are what makes the plan accurate (the .id of a script, the
	// current list sizes).
	DryRun io.Writer
	// Planned counts the requests written to DryRun instead of being sent.
	Planned int
}

// New returns a client for the stand described by cfg.
func New(cfg config.Config) *Client {
	return &Client{
		BaseURL:       cfg.REST(),
		User:          cfg.User,
		Pass:          cfg.Pass,
		HTTP:          &http.Client{},
		GetTimeout:    30 * time.Second,
		SendTimeout:   120 * time.Second,
		DeleteTimeout: 60 * time.Second,
		RetryDelay:    2 * time.Second,
	}
}

// Get performs a GET request (bash: api_get) with the GET timeout.
func (c *Client) Get(path string) ([]byte, error) {
	return c.do(http.MethodGet, path, nil, c.GetTimeout)
}

// Send performs a request with a JSON body and fails on a non-2xx answer
// (bash: api_send for PUT/PATCH).
func (c *Client) Send(method, path string, body any) ([]byte, error) {
	payload, err := encode(body)
	if err != nil {
		return nil, err
	}
	return c.do(method, path, payload, c.SendTimeout)
}

// Delete removes an object (bash: api_del, curl -m 60).
func (c *Client) Delete(path string) error {
	_, err := c.do(http.MethodDelete, path, nil, c.DeleteTimeout)
	return err
}

// List returns a menu as a list of objects. RouterOS answers a menu with a JSON
// array; a single object is wrapped into a one-element list, because the bash
// version feeds both shapes to json.load.
func (c *Client) List(path string) ([]map[string]any, error) {
	data, err := c.Get(path)
	if err != nil {
		return nil, err
	}
	return decodeList(data)
}

// Count returns the number of entries of a menu (bash: list_size).
func (c *Client) Count(path string) (int, error) {
	list, err := c.List(path)
	if err != nil {
		return 0, err
	}
	return len(list), nil
}

// Resource is the slice of /system/resource that the preflight prints.
type Resource struct {
	BoardName string
	Version   string
	Uptime    string
}

// SystemResource reads /system/resource (bash: preflight feeds it to python3 and
// prints board-name, version and uptime).
func (c *Client) SystemResource() (Resource, error) {
	data, err := c.Get("/system/resource")
	if err != nil {
		return Resource{}, err
	}
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		return Resource{}, fmt.Errorf("GET /system/resource: invalid JSON: %w", err)
	}
	return Resource{
		BoardName: propOrNone(m, "board-name"),
		Version:   propOrNone(m, "version"),
		Uptime:    propOrNone(m, "uptime"),
	}, nil
}

// propOrNone renders a property like python's d.get(key) does - the bash version
// prints "None" when the key is missing.
func propOrNone(m map[string]any, key string) string {
	v, ok := m[key]
	if !ok || v == nil {
		return "None"
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprint(v)
}

// ScriptID returns the .id of a RouterOS script or "" when it does not exist
// (bash: script_id).
func (c *Client) ScriptID(name string) (string, error) {
	list, err := c.List("/system/script?name=" + name)
	if err != nil {
		return "", err
	}
	if len(list) == 0 {
		return "", nil
	}
	return stringProp(list[0], ".id"), nil
}

// scriptPayload is the body of PUT/PATCH /system/script.
type scriptPayload struct {
	Name    string `json:"name"`
	Source  string `json:"source"`
	Policy  string `json:"policy"`
	Comment string `json:"comment"`
}

// PushScript uploads a script, replacing the stored text (bash: push_script), and
// reports whether the script was created.
func (c *Client) PushScript(name, source string) (created bool, err error) {
	id, err := c.ScriptID(name)
	if err != nil {
		return false, err
	}
	payload := scriptPayload{
		Name:    name,
		Source:  strings.ReplaceAll(source, "\r", ""), // bash: tr -d '\r'
		Policy:  policy,
		Comment: managedComment,
	}
	if id == "" {
		_, err = c.Send(http.MethodPut, "/system/script", payload)
		return true, err
	}
	_, err = c.Send(http.MethodPatch, "/system/script/"+id, payload)
	return false, err
}

// runPayload is the body of POST /system/script/run.
type runPayload struct {
	Number string `json:"number"`
}

// RunScript starts a RouterOS script and waits for it to finish (bash:
// run_script).
//
// The body of the answer decides, not the HTTP status: RouterOS reports a failing
// script there. A transient 404 right after the script was replaced is retried
// once by name - nothing of the script ran in that case - and the caller learns
// about it through retried so it can print the bash warning.
func (c *Client) RunScript(name string) (retried bool, err error) {
	id, err := c.ScriptID(name)
	if err != nil {
		return false, err
	}
	if id == "" {
		id = name // bash: [ -z "$id" ] && id="$1"
	}

	_, body, err := c.request(http.MethodPost, "/system/script/run",
		mustJSON(runPayload{Number: id}), c.SendTimeout)
	if err != nil {
		return false, fmt.Errorf("RouterOS script '%s' failed: %w", name, err)
	}
	if !hasAPIError(body) {
		return false, nil
	}

	if isScriptNotFound(body) {
		time.Sleep(c.RetryDelay)
		_, body, err = c.request(http.MethodPost, "/system/script/run",
			mustJSON(runPayload{Number: name}), c.SendTimeout)
		if err != nil {
			return false, fmt.Errorf("RouterOS script '%s' failed: %w", name, err)
		}
		if !hasAPIError(body) {
			return true, nil
		}
	}

	return false, fmt.Errorf("RouterOS script '%s' failed: %s", name, strings.TrimSpace(string(body)))
}

// hasAPIError reports whether the body carries a RouterOS error (bash: grep '"error"').
func hasAPIError(body []byte) bool {
	return bytes.Contains(body, []byte(`"error"`))
}

// isScriptNotFound recognises the transient 404 of a just-replaced script
// (bash: grep -E '"error":404|script not found').
func isScriptNotFound(body []byte) bool {
	return bytes.Contains(body, []byte(`"error":404`)) ||
		bytes.Contains(body, []byte("script not found"))
}

// request performs one HTTP request and returns the status and the body. Only
// transport failures are errors here: RouterOS puts the reason into the body even
// for a 4xx answer, and the run caller has to read it.
func (c *Client) request(method, path string, body []byte, timeout time.Duration) (int, []byte, error) {
	// Dry run: plan the request instead of sending it. The synthetic success keeps
	// the mode going, so the whole plan is printed in one go.
	if c.DryRun != nil && method != http.MethodGet {
		c.Planned++
		fmt.Fprintf(c.DryRun, "%s %s digest=%s\n", method, path, bodyDigest(body))
		return http.StatusOK, []byte("[]"), nil
	}

	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	var rdr io.Reader
	if body != nil {
		rdr = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.BaseURL+path, rdr)
	if err != nil {
		return 0, nil, fmt.Errorf("%s %s: %w", method, path, err)
	}
	req.SetBasicAuth(c.User, c.Pass)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.HTTP.Do(req)
	if err != nil {
		return 0, nil, fmt.Errorf("%s %s: %w", method, path, err)
	}
	defer resp.Body.Close()

	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return resp.StatusCode, nil, fmt.Errorf("%s %s: %w", method, path, err)
	}
	return resp.StatusCode, data, nil
}

// do is request plus the "non-2xx is an error" rule of bash api_get/api_send.
func (c *Client) do(method, path string, body []byte, timeout time.Duration) ([]byte, error) {
	status, data, err := c.request(method, path, body, timeout)
	if err != nil {
		return nil, err
	}
	if status < 200 || status > 299 {
		return data, fmt.Errorf("%s %s: %d %s: %s", method, path, status,
			http.StatusText(status), strings.TrimSpace(string(data)))
	}
	return data, nil
}

// encode marshals a payload without HTML escaping: the bash version builds the
// JSON with python3, which keeps "<" and ">" as they are, and those characters do
// occur in the RouterOS scripts.
func encode(body any) ([]byte, error) {
	if body == nil {
		return nil, nil
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(body); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// mustJSON is encode for the small fixed payloads, where marshalling cannot fail.
func mustJSON(body any) []byte {
	data, err := encode(body)
	if err != nil {
		panic(err)
	}
	return data
}

// bodyDigest renders a payload as a short canonical digest: the JSON is parsed and
// re-encoded with sorted keys and without HTML escaping, so two implementations
// that build the same object with different spacing get the same value (the bash
// version builds it with python3, this one with encoding/json).
func bodyDigest(body []byte) string {
	if len(body) == 0 {
		return "-"
	}
	var v any
	if err := json.Unmarshal(body, &v); err != nil {
		sum := sha256.Sum256(body)
		return hex.EncodeToString(sum[:6])
	}
	canon, err := encode(v)
	if err != nil {
		sum := sha256.Sum256(body)
		return hex.EncodeToString(sum[:6])
	}
	sum := sha256.Sum256(bytes.TrimSpace(canon))
	return hex.EncodeToString(sum[:6])
}

// stringProp returns a string property of a decoded object, or "".
func stringProp(m map[string]any, key string) string {
	if s, ok := m[key].(string); ok {
		return s
	}
	return ""
}

// decodeList decodes a menu answer. Numbers are kept as json.Number so that the
// report prints them the way python3 does in the bash version.
func decodeList(data []byte) ([]map[string]any, error) {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return nil, nil
	}

	var out any
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	if err := dec.Decode(&out); err != nil {
		return nil, fmt.Errorf("invalid JSON in the answer: %w", err)
	}

	switch v := out.(type) {
	case []any:
		list := make([]map[string]any, 0, len(v))
		for _, item := range v {
			obj, ok := item.(map[string]any)
			if !ok {
				return nil, fmt.Errorf("unexpected JSON item %T, want an object", item)
			}
			list = append(list, obj)
		}
		return list, nil
	case map[string]any:
		return []map[string]any{v}, nil
	default:
		return nil, fmt.Errorf("unexpected JSON answer %T", out)
	}
}

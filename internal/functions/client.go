package functions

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
	"strings"
	"time"
)

// Client calls the administration routes of a stack, with its service_role key.
type Client struct {
	// URL is the address of the gateway.
	URL string
	// Key is the service_role key, or a deploy key. No error holds it.
	Key  string
	HTTP *http.Client
}

// NewClient returns a client that follows no redirect: one could take the key elsewhere.
func NewClient(address, key string) Client {
	return Client{URL: strings.TrimRight(address, "/"), Key: key, HTTP: &http.Client{
		Timeout:       2 * time.Minute,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// APIError is an answer that refuses.
type APIError struct {
	Status  int
	Code    string `json:"error"`
	Reason  string `json:"reason"`
	Message string `json:"message"`
}

func (refusal *APIError) Error() string {
	text := Printable(refusal.Message)
	switch {
	case refusal.Code == "service_disabled":
		return "this stack does not run edge functions"
	case text == "":
		return fmt.Sprintf("the stack answered with status %d", refusal.Status)
	}
	return text
}

// ErrUnknown reports a change whose answer was lost: it may have been made.
var ErrUnknown = errors.New("the answer was lost, so the change may have been made. Running the same command again is safe")

// Function is what the stack says about a function.
type Function struct {
	Name          string `json:"name"`
	ActiveVersion *int   `json:"active_version"`
	Enabled       bool   `json:"enabled"`
	Settings      *struct {
		Access    string            `json:"access"`
		Schedules []json.RawMessage `json:"schedules"`
	} `json:"settings"`
	UpdatedAt time.Time `json:"updated_at"`
}

// Version is one deployment of a function.
type Version struct {
	Number    int       `json:"version"`
	Digest    string    `json:"digest"`
	Size      int       `json:"size"`
	CreatedAt time.Time `json:"created_at"`
}

// Secret is what can be read of a secret.
type Secret struct {
	Name        string    `json:"name"`
	Fingerprint string    `json:"fingerprint"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// Execution is a recorded call.
type Execution struct {
	ID         string     `json:"id"`
	Function   string     `json:"function"`
	Trigger    string     `json:"trigger"`
	Status     string     `json:"status"`
	Version    *int       `json:"version"`
	Failure    *string    `json:"error"`
	Response   *int       `json:"response_status"`
	DurationMS *float64   `json:"duration_ms"`
	Output     *string    `json:"output"`
	CreatedAt  time.Time  `json:"created_at"`
	FinishedAt *time.Time `json:"finished_at"`
}

// Upload is a version to deploy.
type Upload struct {
	Settings   json.RawMessage   `json:"settings"`
	Bundle     string            `json:"bundle"`
	TypeScript bool              `json:"typescript"`
	Sources    map[string]string `json:"sources"`
	Assets     map[string][]byte `json:"assets"`
}

func (client Client) call(ctx context.Context, method, path string, header http.Header, body, answer any) error {
	var content io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return err
		}
		content = bytes.NewReader(encoded)
	}
	request, err := http.NewRequestWithContext(ctx, method, client.URL+"/functions/v1/admin/"+path, content)
	if err != nil {
		return fmt.Errorf("the address of the stack is not valid: %w", err)
	}
	for name, values := range header {
		request.Header[name] = values
	}
	request.Header.Set("apikey", client.Key)
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := client.HTTP.Do(request)
	if err != nil {
		if method != http.MethodGet && ctx.Err() == nil {
			return fmt.Errorf("call the stack at %s: %w: %w", client.URL, err, ErrUnknown)
		}
		return fmt.Errorf("call the stack at %s: %w", client.URL, err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode >= 300 {
		refusal := &APIError{Status: response.StatusCode}
		// Another program may answer at this address, with something else than JSON.
		if err := json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(refusal); err != nil {
			refusal.Message = ""
		}
		return refusal
	}
	if answer == nil {
		return nil
	}
	if err := json.NewDecoder(response.Body).Decode(answer); err != nil {
		return fmt.Errorf("read the answer of the stack: %w", err)
	}
	return nil
}

// List gives every function.
func (client Client) List(ctx context.Context) ([]Function, error) {
	var answer struct {
		Functions []Function `json:"functions"`
	}
	err := client.call(ctx, http.MethodGet, "functions", nil, nil, &answer)
	return answer.Functions, err
}

// Active gives the active version of a function, 0 when there is none.
func (client Client) Active(ctx context.Context, name string) (int, error) {
	var function Function
	err := client.call(ctx, http.MethodGet, "functions/"+name, nil, nil, &function)
	if refusal, ok := errors.AsType[*APIError](err); ok && refusal.Status == http.StatusNotFound && refusal.Code == "not_found" {
		return 0, nil
	}
	if err != nil || function.ActiveVersion == nil {
		return 0, err
	}
	return *function.ActiveVersion, nil
}

// Against makes a change apply only while version is active; 0 while there is none.
func Against(version int) http.Header {
	if version == 0 {
		return http.Header{"If-None-Match": {"*"}}
	}
	return http.Header{"If-Match": {strconv.Quote(strconv.Itoa(version))}}
}

// Deploy uploads a version and returns the active one. A nil header deploys whatever is active.
func (client Client) Deploy(ctx context.Context, name string, upload Upload, header http.Header) (int, error) {
	var answer struct {
		ActiveVersion int `json:"active_version"`
	}
	err := client.call(ctx, http.MethodPut, "functions/"+name, header, upload, &answer)
	return answer.ActiveVersion, err
}

// Activate makes an earlier version active.
func (client Client) Activate(ctx context.Context, name string, version int, header http.Header) error {
	return client.call(ctx, http.MethodPost, "functions/"+name+"/activate", header, map[string]int{"version": version}, nil)
}

// SetEnabled stops or restores the calls of a function.
func (client Client) SetEnabled(ctx context.Context, name string, enabled bool) error {
	action := "/disable"
	if enabled {
		action = "/enable"
	}
	return client.call(ctx, http.MethodPost, "functions/"+name+action, nil, nil, nil)
}

// Delete removes a function with its versions, secrets and records.
func (client Client) Delete(ctx context.Context, name string) error {
	return client.call(ctx, http.MethodDelete, "functions/"+name, nil, nil, nil)
}

// Versions lists the kept versions, the newest first.
func (client Client) Versions(ctx context.Context, name string) ([]Version, error) {
	var answer struct {
		Versions []Version `json:"versions"`
	}
	err := client.call(ctx, http.MethodGet, "functions/"+name+"/versions", nil, nil, &answer)
	return answer.Versions, err
}

// Source gives what was uploaded.
func (client Client) Source(ctx context.Context, name string, version int) (Upload, error) {
	var answer Upload
	err := client.call(ctx, http.MethodGet, "functions/"+name+"/versions/"+strconv.Itoa(version)+"/source", nil, nil, &answer)
	return answer, err
}

// Secrets lists the secrets of a function, without their values.
func (client Client) Secrets(ctx context.Context, name string) ([]Secret, error) {
	var answer struct {
		Secrets []Secret `json:"secrets"`
	}
	err := client.call(ctx, http.MethodGet, "functions/"+name+"/secrets", nil, nil, &answer)
	return answer.Secrets, err
}

// ChangeSecrets sets the secrets that have a value and removes the others, all or none.
func (client Client) ChangeSecrets(ctx context.Context, name string, secrets map[string]*string) error {
	return client.call(ctx, http.MethodPatch, "functions/"+name+"/secrets", nil, map[string]any{"secrets": secrets}, nil)
}

// Executions lists the records that match the filter, the newest first.
func (client Client) Executions(ctx context.Context, filter url.Values) ([]Execution, error) {
	var answer struct {
		Executions []Execution `json:"executions"`
	}
	err := client.call(ctx, http.MethodGet, "executions?"+filter.Encode(), nil, nil, &answer)
	return answer.Executions, err
}

// Execution gives one record with its output.
func (client Client) Execution(ctx context.Context, id string) (Execution, error) {
	var answer Execution
	err := client.call(ctx, http.MethodGet, "executions/"+url.PathEscape(id), nil, nil, &answer)
	return answer, err
}

// Printable removes what could drive the terminal from a text that the CLI did not write.
func Printable(text string) string {
	return strings.Map(func(character rune) rune {
		if character == '\n' || character == '\t' {
			return character
		}
		// Control characters, and the marks that change the direction of a line.
		if character < ' ' || (character >= 0x7f && character < 0xa0) ||
			(character >= 0x202a && character <= 0x202e) || (character >= 0x2066 && character <= 0x2069) {
			return -1
		}
		return character
	}, text)
}

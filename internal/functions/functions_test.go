package functions

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCheckNameRefusesWhatTheServiceRefuses(t *testing.T) {
	for _, name := range []string{"hello", "a", "send-email-2"} {
		require.NoError(t, CheckName(name), name)
	}
	for _, name := range []string{"", "Hello", "2fa", "a_b", "../x", "admin", "executions", "healthz", "readyz", strings.Repeat("a", 64)} {
		assert.Error(t, CheckName(name), name)
	}
}

func TestOnlyAFunctionThatImportsNothingRunsAsWritten(t *testing.T) {
	tests := []struct {
		name, entry, code string
		want              bool
	}{
		{name: "no import", code: "export default () => new Response('a')", want: true},
		{name: "types only", code: "import type { FunctionContext } from '../_shared/baseveo.ts'\nexport default () => new Response()", want: true},
		{name: "types on several lines", code: "import type {\n  A,\n  B,\n} from \"./types.ts\";\nexport default () => new Response()", want: true},
		{name: "a package", code: "import { z } from 'npm:zod@4'\nexport default () => new Response()"},
		{name: "types and a package", code: "import type { A } from './a.ts'\nimport { b } from './b.ts'\nexport default b"},
		{name: "an import while it runs", code: "export default async () => (await import('./b.ts')).default()"},
		{name: "an export from another file", code: "export { default } from './b.ts'"},
		{name: "JSX", entry: "hello/index.tsx", code: "export default () => new Response()"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			entry := test.entry
			if entry == "" {
				entry = "hello/index.ts"
			}

			got := Source{Entry: entry, Files: map[string]string{entry: test.code}}.Alone()

			assert.Equal(t, test.want, got)
		})
	}
}

func TestPrintableRemovesWhatDrivesATerminal(t *testing.T) {
	assert.Equal(t, "[31mred\n\tété 漢", Printable("\x1b[31mred\r\n\tété\u202e 漢\x07\u009b"))
}

type roundTrip func(*http.Request) (*http.Response, error)

func (call roundTrip) RoundTrip(request *http.Request) (*http.Response, error) { return call(request) }

func clientThat(call roundTrip) Client {
	client := NewClient("https://api.example.com/", "the-key")
	client.HTTP.Transport = call
	return client
}

func answer(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}
}

func TestDeploySendsTheVersionItReplacesAndTheKeyInAHeader(t *testing.T) {
	var got *http.Request
	var body map[string]any
	client := clientThat(func(request *http.Request) (*http.Response, error) {
		got = request
		if err := json.NewDecoder(request.Body).Decode(&body); err != nil {
			return nil, err
		}
		return answer(200, `{"name":"hello","active_version":4}`), nil
	})

	version, err := client.Deploy(context.Background(), "hello", Upload{Settings: json.RawMessage(`{"access":"key"}`), Bundle: "x", Assets: map[string][]byte{"a": []byte("b")}}, Against(3))

	require.NoError(t, err)
	assert.Equal(t, 4, version)
	assert.Equal(t, "https://api.example.com/functions/v1/admin/functions/hello", got.URL.String())
	assert.Equal(t, http.MethodPut, got.Method)
	assert.Equal(t, `"3"`, got.Header.Get("If-Match"))
	assert.Equal(t, "the-key", got.Header.Get("apikey"))
	assert.Equal(t, map[string]any{"a": "Yg=="}, body["assets"])
	assert.Equal(t, "*", Against(0).Get("If-None-Match"))
}

func TestActiveIsZeroOnlyForAFunctionThatDoesNotExist(t *testing.T) {
	tests := []struct {
		name    string
		status  int
		body    string
		want    int
		wantErr string
	}{
		{name: "active", status: 200, body: `{"active_version":2}`, want: 2},
		{name: "only secrets", status: 200, body: `{"active_version":null}`},
		{name: "none", status: 404, body: `{"error":"not_found","message":"there is no such function"}`},
		{name: "no functions here", status: 404, body: `{"error":"service_disabled"}`, wantErr: "does not run edge functions"},
		{name: "another program", status: 404, body: `<html>`, wantErr: "status 404"},
		{name: "a wrong key", status: 401, body: `{"error":"invalid_api_key","message":"wrong key"}`, wantErr: "wrong key"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			client := clientThat(func(*http.Request) (*http.Response, error) { return answer(test.status, test.body), nil })

			got, err := client.Active(context.Background(), "hello")

			assert.Equal(t, test.want, got)
			if test.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, test.wantErr)
		})
	}
}

func TestALostAnswerSaysThatTheChangeMayBeMade(t *testing.T) {
	client := clientThat(func(*http.Request) (*http.Response, error) { return nil, errors.New("connection reset") })

	_, deployErr := client.Deploy(context.Background(), "hello", Upload{Settings: json.RawMessage("{}")}, nil)
	_, listErr := client.List(context.Background())

	require.ErrorIs(t, deployErr, ErrUnknown)
	require.NotErrorIs(t, listErr, ErrUnknown)
	assert.NotContains(t, deployErr.Error()+listErr.Error(), "the-key")
}

func TestARedirectIsNotFollowed(t *testing.T) {
	calls := 0
	client := clientThat(func(*http.Request) (*http.Response, error) {
		calls++
		redirect := answer(302, "")
		redirect.Header.Set("Location", "https://elsewhere.example.com/")
		return redirect, nil
	})

	_, err := client.List(context.Background())

	require.Error(t, err)
	assert.Equal(t, 1, calls)
}

type recordingDocker struct {
	calls  [][]string
	refuse string
}

func (docker *recordingDocker) Run(context.Context, ...string) error { return nil }

func (docker *recordingDocker) Capture(_ context.Context, arguments ...string) ([]byte, error) {
	docker.calls = append(docker.calls, arguments)
	if docker.refuse != "" && slices.Contains(arguments, docker.refuse) {
		return nil, errors.New("refused")
	}
	return []byte("bundle"), nil
}

func TestCheckReadsTheSettingsThenTheCodeWithPinnedPackages(t *testing.T) {
	root := t.TempDir()
	for file, content := range map[string]string{
		"with/index.ts": "export default () => new Response()", "with/function.json": `{"access":"key"}`, "without/index.ts": "export default () => new Response()",
	} {
		path := filepath.Join(root, filepath.FromSlash(Folder), filepath.FromSlash(file))
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
		require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	}
	check := func(name, refuse string) ([][]string, error) {
		docker := &recordingDocker{refuse: refuse}
		err := Bundler{Docker: docker, Image: "image", Frozen: true}.Check(context.Background(), root, name)
		return docker.calls, err
	}

	calls, err := check("with", "")
	require.NoError(t, err)
	require.Len(t, calls, 2)
	assert.Equal(t, []string{"--network", "none", "image", "check-settings", "with/function.json"}, calls[0][len(calls[0])-5:])
	assert.Subset(t, calls[1], []string{"bundle", "--frozen", "with/index.ts"})

	calls, err = check("without", "")
	require.NoError(t, err)
	assert.Len(t, calls, 1, "the service completes missing settings")

	_, err = check("with", "check-settings")
	require.ErrorContains(t, err, "with/function.json")
	_, err = check("with", "bundle")
	require.ErrorContains(t, err, "bundle with")
}

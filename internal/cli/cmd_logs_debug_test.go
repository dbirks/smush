package cli

import (
	"bytes"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

type commandTransport func(*http.Request) (*http.Response, error)

func (f commandTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func TestLogsAndDebugFlags(t *testing.T) {
	for _, tc := range []struct {
		name       string
		args       []string
		path, body string
	}{
		{"logs", []string{"logs", "--app", "a", "--device", "d", "--level", "warn", "--since", "2026-01-01T00:00:00Z", "--json"}, "/api/v1/admin/logs?app=a&device=d&level=warn&since=2026-01-01T00%3A00%3A00Z", ""},
		{"start", []string{"debug", "start", "--app", "a", "--device", "d", "--ttl", "30m"}, "/api/v1/debug/sessions", `"ttlSeconds":1800`},
		{"stop", []string{"debug", "stop", "session"}, "/api/v1/debug/sessions/session/close", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			app := &App{Out: &out, Err: io.Discard}
			root := &cobra.Command{Use: "smush", SilenceErrors: true, SilenceUsage: true}
			root.PersistentFlags().BoolVar(&app.JSON, "json", false, "")
			addLogs(root, app)
			addDebug(root, app)
			called := false
			app.Client = func() (*Client, error) {
				return &Client{BaseURL: "http://example.invalid", HTTP: &http.Client{Transport: commandTransport(func(r *http.Request) (*http.Response, error) {
					called = true
					if r.URL.RequestURI() != tc.path {
						t.Errorf("path = %s", r.URL.RequestURI())
					}
					if tc.body != "" {
						b, _ := io.ReadAll(r.Body)
						if !strings.Contains(string(b), tc.body) {
							t.Errorf("body = %s", b)
						}
					}
					body := `{"items":[],"nextCursor":null}`
					if tc.name == "start" {
						body = `{"id":"session"}`
					} else if tc.name == "stop" {
						body = `{}`
					}
					return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
				})}}, nil
			}
			root.SetArgs(tc.args)
			if err := root.Execute(); err != nil {
				t.Fatal(err)
			}
			if !called {
				t.Fatal("no request")
			}
		})
	}
}
func TestDebugRejectsInvalidFlags(t *testing.T) {
	for _, args := range [][]string{{"debug", "start", "--app", "a"}, {"debug", "start", "--app", "a", "--device", "d", "--ttl", "61m"}, {"debug", "stop", "bad/id"}, {"logs", "--unknown"}} {
		app := &App{Out: io.Discard, Err: io.Discard}
		root := &cobra.Command{Use: "smush", SilenceErrors: true, SilenceUsage: true}
		addLogs(root, app)
		addDebug(root, app)
		root.SetArgs(args)
		if err := root.Execute(); err == nil {
			t.Fatalf("accepted %v", args)
		}
	}
}

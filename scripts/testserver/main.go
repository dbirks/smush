// testserver runs an isolated real API for native replay integration tests.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/pem"
	"flag"
	"fmt"
	"io"
	"log"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/dbirks/smush/internal/api"
	"github.com/dbirks/smush/internal/config"
	"github.com/dbirks/smush/internal/pairing"
)

type descriptor struct {
	BaseURL     string `json:"baseURL"`
	PairingCode string `json:"pairingCode"`
	AppID       string `json:"appId"`
	AppUUID     string `json:"appUuid"`
	AdminToken  string `json:"adminToken"`
	Certificate string `json:"certificate"`
}

type fixture struct {
	server *api.Server
	http   *httptest.Server
	dir    string
	desc   descriptor
}

func (f *fixture) close() { f.http.Close(); _ = f.server.Close(); _ = os.RemoveAll(f.dir) }

func start() (_ *fixture, err error) {
	dir, err := os.MkdirTemp("", "smush-testserver-")
	if err != nil {
		return nil, err
	}
	f := &fixture{dir: dir}
	defer func() {
		if err != nil {
			if f.http != nil {
				f.http.Close()
			}
			if f.server != nil {
				_ = f.server.Close()
			}
			_ = os.RemoveAll(dir)
		}
	}()
	paths, err := config.ResolvePaths(dir)
	if err != nil {
		return nil, err
	}
	f.server, err = api.New(context.Background(), api.Options{Paths: paths, Server: config.DefaultServer()})
	if err != nil {
		return nil, err
	}
	bootstrap, _, err := f.server.Bootstrap(context.Background())
	if err != nil {
		return nil, err
	}
	f.http = httptest.NewUnstartedServer(f.server.Handler())
	f.http.StartTLS()
	f.desc.BaseURL = f.http.URL
	cert := f.http.Certificate()
	f.desc.Certificate = string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Raw}))
	f.desc.PairingCode, err = pairing.QRPayload(f.desc.BaseURL, cert)
	if err != nil {
		return nil, err
	}
	f.desc.AppID = "com.example.replay"
	var redeemed struct {
		Token string `json:"token"`
	}
	if err = f.call("POST", "/auth/bootstrap", map[string]any{"token": bootstrap, "label": "replay test"}, "", &redeemed); err != nil {
		return nil, err
	}
	f.desc.AdminToken = redeemed.Token
	var app struct {
		ID string `json:"id"`
	}
	if err = f.call("POST", "/apps", map[string]any{"appId": f.desc.AppID, "name": "Replay test"}, redeemed.Token, &app); err != nil {
		return nil, err
	}
	f.desc.AppUUID = app.ID
	var b bytes.Buffer
	w := multipart.NewWriter(&b)
	draft, _ := json.Marshal(map[string]any{"appId": f.desc.AppID, "runtimeRange": ">=1.0.0", "sdkVersion": "1.0.0", "targets": []string{"android", "ios"}, "entryKind": "script", "storageSchemaVersion": 1, "requestedCapabilities": []string{"backend", "jobs.submit"}, "backend": map[string]any{"kind": "wasm-js", "jobs": []any{map[string]any{"type": "research", "safeToRetry": true}}}})
	if err = w.WriteField("manifestDraft", string(draft)); err != nil {
		return nil, err
	}
	for name, data := range map[string]string{"bundle": "export default function main(){return null}", "backend": `globalThis.__smushBackend = {jobs:{research: async (input) => input}};`} {
		var p io.Writer
		p, err = w.CreateFormFile(name, name+".js")
		if err != nil {
			return nil, err
		}
		if _, err = io.WriteString(p, data); err != nil {
			return nil, err
		}
	}
	if err = w.Close(); err != nil {
		return nil, err
	}
	req, err := http.NewRequest("POST", f.desc.BaseURL+"/api/v1/apps/"+app.ID+"/generations", &b)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+redeemed.Token)
	req.Header.Set("Content-Type", w.FormDataContentType())
	resp, err := f.http.Client().Do(req)
	if err != nil {
		return nil, err
	}
	raw, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != 201 {
		return nil, fmt.Errorf("generation: %d %s", resp.StatusCode, raw)
	}
	for _, cap := range []string{"backend", "jobs.submit"} {
		if err = f.call("POST", "/admin/grants", map[string]any{"appId": app.ID, "capability": cap, "decision": "allow", "confirm": true}, redeemed.Token, nil); err != nil {
			return nil, err
		}
	}
	return f, nil
}
func (f *fixture) call(method, path string, body any, token string, out any) error {
	data, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequest(method, f.desc.BaseURL+"/api/v1"+path, bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := f.http.Client().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("%s %s: %d %s", method, path, resp.StatusCode, raw)
	}
	if out != nil {
		return json.Unmarshal(raw, out)
	}
	return nil
}
func writeDescriptor(path string, d descriptor) error {
	data, err := json.Marshal(d)
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err = os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	if err = os.WriteFile(tmp, data, 0600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
func main() {
	out := flag.String("out", "", "descriptor path")
	flag.Parse()
	if *out == "" {
		log.Fatal("-out is required")
	}
	f, err := start()
	if err != nil {
		log.Fatal(err)
	}
	defer f.close()
	if err = writeDescriptor(*out, f.desc); err != nil {
		log.Fatal(err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	<-ctx.Done()
}

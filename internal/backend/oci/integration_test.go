//go:build oci

package oci

import (
	"context"
	"encoding/json"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/backend"
)

func TestIntegration(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	demo, err := filepath.Abs("../../../examples/oci-demo")
	if err != nil {
		t.Fatal(err)
	}
	image := "localhost/smush-oci-demo:integration"
	cmd := exec.CommandContext(ctx, "podman", "build", "-t", image, demo)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build: %v: %s", err, out)
	}
	out, err := exec.CommandContext(ctx, "podman", "image", "inspect", "--format", "{{.Digest}}", image).Output()
	if err != nil {
		t.Fatal(err)
	}
	digest := strings.TrimSpace(string(out))
	if !strings.HasPrefix(digest, "sha256:") {
		t.Fatalf("image has no digest: %q", digest)
	}
	pinned := "localhost/smush-oci-demo@" + digest
	const id = "01234567-89ab-cdef-0123-456789abcdef"
	d := New(Config{DeleteVolumes: true})
	if err := d.Validate(ctx, []byte(image)); err == nil {
		t.Fatal("unpinned image accepted")
	}
	if err := d.Prepare(ctx, id, 1, []byte(pinned)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := d.Cleanup(context.Background(), id); err != nil {
			t.Errorf("cleanup: %v", err)
		}
	})
	if err := d.Start(ctx, id, 1); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Stop(context.Background(), id, 1) })
	var health error
	for i := 0; i < 30; i++ {
		health = d.Health(ctx, id, 1)
		if health == nil {
			break
		}
		time.Sleep(time.Second)
	}
	if health != nil {
		t.Fatal(health)
	}
	res, err := d.Invoke(ctx, backend.Context{AppID: id, Generation: 1}, backend.Request{Method: "POST", Path: "/echo", Body: json.RawMessage(`{"hello":"world"}`)})
	if err != nil || string(res.Body) != `{"hello":"world"}` {
		t.Fatalf("invoke: %v %v", res, err)
	}
	out, err = exec.CommandContext(ctx, "podman", "inspect", "--format", "{{.HostConfig.Memory}}", "smush-"+key(id, 1)).Output()
	if err != nil || strings.TrimSpace(string(out)) != "33554432" {
		t.Fatalf("memory limit: %q %v", out, err)
	}
	if err := d.Stop(ctx, id, 1); err != nil {
		t.Fatal(err)
	}
}

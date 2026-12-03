package oci

import (
	"context"
	"strings"
	"testing"

	"github.com/dbirks/smush/internal/httpx"
)

func TestPolicy(t *testing.T) {
	image := "example.test/app@sha256:" + strings.Repeat("a", 64)
	if err := validateImage(image); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"example:latest", image + "\n", "-bad@sha256:" + strings.Repeat("a", 64)} {
		if validateImage(bad) == nil {
			t.Fatalf("accepted %q", bad)
		}
	}
	d := New(Config{})
	args := strings.Join(d.runArgs("01234567-89ab-cdef-0123-456789abcdef", 1, image), " ")
	for _, want := range []string{"--pull=never", "--read-only", "--tmpfs /tmp:rw,size=64m", "--cap-drop=all", "--security-opt=no-new-privileges", "--user 65534:65534", "--pids-limit 128", "--memory", "--cpus", "--network smush-", "127.0.0.1::8080"} {
		if !strings.Contains(args, want) {
			t.Errorf("missing %s", want)
		}
	}
	for _, bad := range []string{"--privileged", "--network host", "--pid host"} {
		if strings.Contains(args, bad) {
			t.Errorf("forbidden %s", bad)
		}
	}
}
func TestAvailability(t *testing.T) {
	d := New(Config{Binary: "/nonexistent/podman"})
	err := d.Validate(context.Background(), nil)
	p, ok := err.(*httpx.Problem)
	if !ok || p.Code != httpx.CodeUnavailable {
		t.Fatalf("%v", err)
	}
	if rootless([]byte(`{"host":{"security":{"rootless":false}}}`)) || !rootless([]byte(`{"host":{"security":{"rootless":true}}}`)) || rootless([]byte(`{`)) {
		t.Fatal("rootless parsing")
	}
}

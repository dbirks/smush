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

// TestUnavailableWhenPodmanAbsent (AC-15) proves the optional driver reports
// UNAVAILABLE naming podman when the default binary cannot be resolved on PATH,
// without shelling out and without panicking.
func TestUnavailableWhenPodmanAbsent(t *testing.T) {
	// Empty temp dir as PATH: podman is unresolvable even on a host that has it.
	t.Setenv("PATH", t.TempDir())
	d := New(Config{}) // default binary name
	if d.binary != "" {
		t.Fatalf("resolved podman to %q with empty PATH", d.binary)
	}
	const id = "01234567-89ab-cdef-0123-456789abcdef"
	image := "example.test/app@sha256:" + strings.Repeat("a", 64)
	ctx := context.Background()
	for _, tc := range []struct {
		name string
		call func() error
	}{
		{"Validate", func() error { return d.Validate(ctx, []byte(image)) }},
		{"Prepare", func() error { return d.Prepare(ctx, id, 1, []byte(image)) }},
		{"Start", func() error { return d.Start(ctx, id, 1) }},
		{"Health", func() error { return d.Health(ctx, id, 1) }},
	} {
		err := tc.call()
		p, ok := err.(*httpx.Problem)
		if !ok || p.Code != httpx.CodeUnavailable {
			t.Errorf("%s: got %v (%T), want *httpx.Problem UNAVAILABLE", tc.name, err, err)
			continue
		}
		if !strings.Contains(p.Message, "podman") {
			t.Errorf("%s: message %q does not name podman", tc.name, p.Message)
		}
		if !p.Retryable || httpx.Status(p.Code) != 503 {
			t.Errorf("%s: UNAVAILABLE must be retryable and map to 503: %+v", tc.name, p)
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

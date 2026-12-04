// Package oci implements the optional rootless Podman backend.
package oci

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"github.com/dbirks/smush/internal/backend"
	"github.com/dbirks/smush/internal/httpx"
)

var imagePattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._/:\-]{0,511}@sha256:[a-fA-F0-9]{64}$`)
var idPattern = regexp.MustCompile(`^[a-fA-F0-9]{8}-[a-fA-F0-9]{4}-[a-fA-F0-9]{4}-[a-fA-F0-9]{4}-[a-fA-F0-9]{12}$`)

// Config controls the optional driver. DeleteVolumes must be explicitly enabled
// before Cleanup removes persistent application data.
type Config struct {
	Binary        string
	Limits        backend.Limits
	CPUs          float64
	ContainerPort int
	DeleteVolumes bool
}
type deployment struct{ image, port string }
type Driver struct {
	cfg         Config
	binary      string
	mu          sync.Mutex
	deployments map[string]*deployment
	slots       chan struct{}
}

var _ backend.Driver = (*Driver)(nil)

// New creates an OCI driver. Zero-valued Limits fields get the BE-02 defaults
// and values exceeding BE-02 hard maxima are clamped field by field, so a
// caller that sets only some fields keeps the rest of its configuration.
func New(cfg Config) *Driver {
	defaults := backend.DefaultLimits()
	if cfg.Limits.MemoryBytes <= 0 || cfg.Limits.MemoryBytes > defaults.MemoryBytes {
		cfg.Limits.MemoryBytes = defaults.MemoryBytes
	}
	if cfg.Limits.CPUTime <= 0 || cfg.Limits.CPUTime > defaults.CPUTime {
		cfg.Limits.CPUTime = defaults.CPUTime
	}
	if cfg.Limits.WallTime <= 0 || cfg.Limits.WallTime > defaults.WallTime {
		cfg.Limits.WallTime = defaults.WallTime
	}
	if cfg.Limits.MaxRequestBytes <= 0 || cfg.Limits.MaxRequestBytes > defaults.MaxRequestBytes {
		cfg.Limits.MaxRequestBytes = defaults.MaxRequestBytes
	}
	if cfg.Limits.MaxResponseBytes <= 0 || cfg.Limits.MaxResponseBytes > defaults.MaxResponseBytes {
		cfg.Limits.MaxResponseBytes = defaults.MaxResponseBytes
	}
	if cfg.Limits.MaxConcurrent <= 0 || cfg.Limits.MaxConcurrent > defaults.MaxConcurrent {
		cfg.Limits.MaxConcurrent = defaults.MaxConcurrent
	}
	if cfg.CPUs <= 0 {
		cfg.CPUs = 1
	}
	if cfg.ContainerPort <= 0 || cfg.ContainerPort > 65535 {
		cfg.ContainerPort = 8080
	}
	bin := cfg.Binary
	if bin == "" {
		bin, _ = exec.LookPath("podman")
	} else if resolved, err := exec.LookPath(bin); err == nil {
		bin = resolved
	} else {
		bin = ""
	}
	return &Driver{cfg: cfg, binary: bin, deployments: make(map[string]*deployment), slots: make(chan struct{}, cfg.Limits.MaxConcurrent)}
}
func (d *Driver) Kind() string { return "oci" }
func (d *Driver) command(ctx context.Context, args ...string) ([]byte, error) {
	if d.binary == "" {
		return nil, httpx.Errorf(httpx.CodeUnavailable, "podman not found; OCI backends are optional — install rootless podman")
	}
	out, err := exec.CommandContext(ctx, d.binary, args...).Output()
	if err != nil {
		if ctx.Err() != nil {
			return nil, httpx.Errorf(httpx.CodeTimeout, "podman command cancelled or timed out")
		}
		return nil, httpx.Errorf(httpx.CodeUnavailable, "podman %s failed: %v", args[0], err)
	}
	return out, nil
}
func rootless(data []byte) bool {
	var info struct {
		Host struct {
			Security struct {
				Rootless bool `json:"rootless"`
			} `json:"security"`
		} `json:"host"`
	}
	return json.Unmarshal(data, &info) == nil && info.Host.Security.Rootless
}
func (d *Driver) available(ctx context.Context) error {
	out, err := d.command(ctx, "info", "--format", "json")
	if err != nil {
		return err
	}
	if !rootless(out) {
		return httpx.Errorf(httpx.CodeUnavailable, "rootless podman is required; rootful or invalid podman info")
	}
	return nil
}
func validateImage(image string) error {
	if !imagePattern.MatchString(image) {
		return httpx.Errorf(httpx.CodeInvalidArgument, "OCI image must be pinned by sha256 digest")
	}
	return nil
}
func validateID(id string, gen int64) error {
	if !idPattern.MatchString(id) || gen < 1 {
		return httpx.Errorf(httpx.CodeInvalidArgument, "invalid app UUID or generation")
	}
	return nil
}
func key(id string, gen int64) string { return fmt.Sprintf("%s-g%d", id, gen) }
func (d *Driver) Validate(ctx context.Context, bundle []byte) error {
	if err := d.available(ctx); err != nil {
		return err
	}
	return validateImage(string(bundle))
}
func (d *Driver) Prepare(ctx context.Context, id string, gen int64, bundle []byte) error {
	if err := d.Validate(ctx, bundle); err != nil {
		return err
	}
	if err := validateID(id, gen); err != nil {
		return err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.deployments[key(id, gen)] = &deployment{image: string(bundle)}
	return nil
}
func (d *Driver) runArgs(id string, gen int64, image string) []string {
	memory := (d.cfg.Limits.MemoryBytes + (1 << 20) - 1) / (1 << 20)
	return []string{"run", "-d", "--name", "smush-" + key(id, gen), "--pull=never", "--read-only", "--tmpfs", "/tmp:rw,size=64m", "--cap-drop=all", "--security-opt=no-new-privileges", "--user", "65534:65534", "--pids-limit", "128", "--memory", fmt.Sprintf("%dm", memory), "--cpus", strconv.FormatFloat(d.cfg.CPUs, 'f', -1, 64), "--network", "smush-" + id, "--label", "smush.app=" + id, "--label", fmt.Sprintf("smush.generation=%d", gen), "-v", "smush-data-" + id + ":/data:rw,Z", "-p", fmt.Sprintf("127.0.0.1::%d", d.cfg.ContainerPort), image}
}
func (d *Driver) Start(ctx context.Context, id string, gen int64) error {
	if err := d.available(ctx); err != nil {
		return err
	}
	if err := validateID(id, gen); err != nil {
		return err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	dep := d.deployments[key(id, gen)]
	if dep == nil {
		return httpx.Errorf(httpx.CodeNotFound, "deployment not prepared")
	}
	if _, err := d.command(ctx, "network", "exists", "smush-"+id); err != nil {
		if _, err = d.command(ctx, "network", "create", "--internal", "smush-"+id); err != nil {
			return err
		}
	}
	if _, err := d.command(ctx, d.runArgs(id, gen, dep.image)...); err != nil {
		return err
	}
	out, err := d.command(ctx, "port", "smush-"+key(id, gen), fmt.Sprintf("%d/tcp", d.cfg.ContainerPort))
	if err != nil {
		_, _ = d.command(ctx, "rm", "-f", "smush-"+key(id, gen))
		return err
	}
	port := strings.TrimSpace(string(out))
	if !strings.HasPrefix(port, "127.0.0.1:") {
		_, _ = d.command(ctx, "rm", "-f", "smush-"+key(id, gen))
		return httpx.Errorf(httpx.CodeUnavailable, "podman returned an invalid loopback port")
	}
	if n, err := strconv.ParseUint(strings.TrimPrefix(port, "127.0.0.1:"), 10, 16); err != nil || n == 0 {
		_, _ = d.command(ctx, "rm", "-f", "smush-"+key(id, gen))
		return httpx.Errorf(httpx.CodeUnavailable, "invalid podman port")
	}
	dep.port = port
	return nil
}
func (d *Driver) endpoint(id string, gen int64) (string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	p := d.deployments[key(id, gen)]
	if p == nil || p.port == "" {
		return "", httpx.Errorf(httpx.CodeUnavailable, "deployment not running")
	}
	return p.port, nil
}
func (d *Driver) Stop(ctx context.Context, id string, gen int64) error {
	if err := d.available(ctx); err != nil {
		return err
	}
	if err := validateID(id, gen); err != nil {
		return err
	}
	if _, err := d.command(ctx, "rm", "-f", "smush-"+key(id, gen)); err != nil {
		return err
	}
	d.mu.Lock()
	if p := d.deployments[key(id, gen)]; p != nil {
		p.port = ""
	}
	d.mu.Unlock()
	return nil
}
func (d *Driver) Logs(ctx context.Context, id string, limit int) ([]string, error) {
	if err := d.available(ctx); err != nil {
		return nil, err
	}
	if err := validateID(id, 1); err != nil {
		return nil, err
	}
	if limit < 1 || limit > 10000 {
		return nil, httpx.Errorf(httpx.CodeInvalidArgument, "invalid log limit")
	}
	d.mu.Lock()
	var names []string
	for k := range d.deployments {
		if strings.HasPrefix(k, id+"-g") {
			names = append(names, k)
		}
	}
	d.mu.Unlock()
	var lines []string
	for _, name := range names {
		out, err := d.command(ctx, "logs", "--tail", strconv.Itoa(limit), "smush-"+name)
		if err != nil {
			return nil, err
		}
		lines = append(lines, strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")...)
	}
	if len(lines) > limit {
		lines = lines[len(lines)-limit:]
	}
	return lines, nil
}
func (d *Driver) Cleanup(ctx context.Context, id string) error {
	if err := d.available(ctx); err != nil {
		return err
	}
	if err := validateID(id, 1); err != nil {
		return err
	}
	d.mu.Lock()
	var gens []int64
	for k := range d.deployments {
		if strings.HasPrefix(k, id+"-g") {
			n, _ := strconv.ParseInt(strings.TrimPrefix(k, id+"-g"), 10, 64)
			gens = append(gens, n)
		}
	}
	d.mu.Unlock()
	for _, g := range gens {
		if _, err := d.command(ctx, "rm", "-f", "smush-"+key(id, g)); err != nil { // Stopped containers may already have been removed.
			if _, exists := d.command(ctx, "container", "exists", "smush-"+key(id, g)); exists == nil {
				return err
			}
		}
	}
	if _, err := d.command(ctx, "network", "rm", "smush-"+id); err != nil {
		if _, exists := d.command(ctx, "network", "exists", "smush-"+id); exists == nil {
			return err
		}
	}
	if d.cfg.DeleteVolumes {
		if _, err := d.command(ctx, "volume", "rm", "smush-data-"+id); err != nil {
			if _, exists := d.command(ctx, "volume", "exists", "smush-data-"+id); exists == nil {
				return err
			}
		}
	}
	d.mu.Lock()
	for _, g := range gens {
		delete(d.deployments, key(id, g))
	}
	d.mu.Unlock()
	return nil
}

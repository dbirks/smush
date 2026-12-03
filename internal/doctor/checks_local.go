package doctor

import (
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/dbirks/smush/internal/config"
)

// gib is the free-space threshold below which the data volume warns (O-01).
const gib = uint64(1024 * 1024 * 1024)

// warnWindow is how close to expiry a serving certificate still warns.
const warnWindow = 14 * 24 * time.Hour

// versionCheck reports the running binary's identity (O-01 "detects version").
func versionCheck(e *env) Check {
	b := e.build()
	detail := fmt.Sprintf("smush %s commit %s; %s %s/%s", b.Version, b.Commit, b.GoVersion, b.GOOS, b.GOARCH)
	if strings.TrimSpace(b.Version) == "" {
		return check("version", "Version", StatusFail, "version string is empty",
			"This binary was built without the version stamp; rebuild from a clean checkout.")
	}
	if strings.TrimSpace(b.Commit) == "" || b.Commit == "unknown" {
		return check("version", "Version", StatusWarn, detail,
			"Unstamped build: `make build` passes -X github.com/dbirks/smush/internal/version.Commit; fine for hacking, not for a deployed instance.")
	}
	return check("version", "Version", StatusOK, detail, "")
}

// configCheck reports whether server.toml and the directory layout could be read at all. The message
// comes from internal/config, which quotes paths and unknown key names, never values.
func configCheck(err error) Check {
	if err != nil {
		return check("config", "Server configuration", StatusFail, err.Error(),
			"Fix "+config.ServerFile+" or set SMUSH_HOME/--home, then rerun smush doctor.")
	}
	return check("config", "Server configuration", StatusOK, "Configuration loaded.", "")
}

// dataDirCheck verifies the data directory exists, is owner-only, is writable, and sits on a volume
// with room for objects and backups (O-01 "filesystem").
func (e *env) dataDirCheck(cfgErr error) Check {
	if cfgErr != nil {
		return check("data-dir", "Data directory", StatusSkip, "Paths unavailable.", "Fix the configuration error reported by the config check.")
	}
	paths, err := e.paths()
	if err != nil {
		return check("data-dir", "Data directory", StatusFail, err.Error(), "Set --home or SMUSH_HOME to a writable directory.")
	}
	info, err := e.fs.Stat(paths.Data)
	if errorsIsNotFound(err) {
		return check("data-dir", "Data directory", StatusSkip, paths.Data+" does not exist yet",
			"Start the server once (smush serve) to create it with mode 0700.")
	}
	if err != nil {
		return check("data-dir", "Data directory", StatusFail, err.Error(), "Check permissions on "+paths.Data+".")
	}
	if !info.IsDir() {
		return check("data-dir", "Data directory", StatusFail, paths.Data+" is not a directory", "Move the file away and let smush serve create the directory.")
	}
	if modes := e.permProblem(info.Mode(), paths.Data, 0o700); modes != "" {
		return check("data-dir", "Data directory", StatusWarn, modes, "chmod 700 "+paths.Data)
	}
	probe, err := e.fs.CreateTemp(paths.Data, ".doctor-probe-*")
	if err != nil {
		return check("data-dir", "Data directory", StatusFail, "not writable: "+err.Error(),
			"Give the smush user write access to "+paths.Data+".")
	}
	name := probe.Name()
	_ = probe.Close()
	_ = e.fs.Remove(name)
	detail := fmt.Sprintf("%s; mode %04o%s", paths.Data, info.Mode().Perm(), e.freeSpaceDetail(paths.Data))
	if low, ok := e.lowSpace(paths.Data); ok {
		return check("data-dir", "Data directory", StatusWarn, detail,
			fmt.Sprintf("%.2f GiB free on the data volume (%s): objects, backups and the WAL need room; free at least 1 GiB.", low, paths.Data))
	}
	return check("data-dir", "Data directory", StatusOK, detail, "")
}

// freeSpaceDetail renders the volume headroom suffix, or "free space unknown" when the platform or
// the injected filesystem cannot report it.
func (e *env) freeSpaceDetail(dir string) string {
	free, err := e.fs.VolumeFree(dir)
	if err != nil {
		return "; free space unknown"
	}
	return fmt.Sprintf("; %.1f GiB free", float64(free)/float64(gib))
}

// lowSpace returns the free bytes and true when the data volume is below the 1 GiB floor.
func (e *env) lowSpace(dir string) (float64, bool) {
	free, err := e.fs.VolumeFree(dir)
	if err != nil {
		return 0, false
	}
	return float64(free) / float64(gib), free < gib
}

// keysCheck inspects the vault master keyring: file presence, the active version pointer, and the
// 0600 guard the vault itself enforces (SEC-01). Key material is never read into a detail string;
// only the byte length of the decoded key is reported.
func (e *env) keysCheck() Check {
	envFile := strings.TrimSpace(e.envGet("SMUSH_MASTER_KEY_FILE"))
	if envFile != "" {
		info, err := e.fs.Stat(envFile)
		if err != nil {
			return check("keys", "Vault master key", StatusFail, "SMUSH_MASTER_KEY_FILE: "+err.Error(),
				"Point SMUSH_MASTER_KEY_FILE at a readable base64 key file or unset it to use the file keyring.")
		}
		if problem := e.keyPermProblem(envFile, info.Mode()); problem != "" {
			return check("keys", "Vault master key", StatusFail, problem, "chmod 600 "+envFile)
		}
		return check("keys", "Vault master key", StatusOK, "SMUSH_MASTER_KEY_FILE set (version 1, not rotatable in place)", "")
	}

	paths, err := e.paths()
	if err != nil {
		return check("keys", "Vault master key", StatusSkip, "Paths unavailable.", "Fix the configuration error reported by the config check.")
	}
	dir := paths.KeysDir()
	if _, err := e.fs.Stat(dir); errorsIsNotFound(err) {
		return check("keys", "Vault master key", StatusSkip, "No keyring yet in "+dir,
			"The server creates the keyring (0600 files under "+dir+") on first start; keep a backup of it once it exists.")
	} else if err != nil {
		return check("keys", "Vault master key", StatusFail, err.Error(), "Check permissions on "+dir+".")
	}
	entries, err := e.fs.ReadDir(dir)
	if err != nil {
		return check("keys", "Vault master key", StatusFail, err.Error(), "Check permissions on "+dir+" (expected mode 0700).")
	}
	if problem := e.dirPermProblem(dir); problem != "" {
		return check("keys", "Vault master key", StatusWarn, problem, "chmod 700 "+dir)
	}
	names := make([]string, 0, len(entries))
	for _, en := range entries {
		if !en.IsDir() && !strings.HasSuffix(en.Name(), ".tmp") {
			names = append(names, en.Name())
		}
	}
	if len(names) == 0 {
		return check("keys", "Vault master key", StatusSkip, "Empty keyring directory "+dir,
			"The server populates it on first start.")
	}
	if !contains(names, "VERSION") {
		return check("keys", "Vault master key", StatusFail,
			"Keyring has "+strconv.Itoa(len(names))+" file(s) but no VERSION",
			"Restore the keyring from backup into "+dir+"; a keyring without its version pointer cannot be opened.")
	}
	vb, err := e.fs.ReadFile(filepath.Join(dir, "VERSION"))
	if err != nil {
		return check("keys", "Vault master key", StatusFail, "VERSION unreadable: "+err.Error(),
			"Restore VERSION from backup or chmod 600 it.")
	}
	active, err := strconv.Atoi(strings.TrimSpace(string(vb)))
	if err != nil || active < 1 {
		return check("keys", "Vault master key", StatusFail, "VERSION does not hold a positive key version",
			"Restore VERSION from backup; the expected content is the active key version as decimal text.")
	}
	activeFile := "master.key"
	if active > 1 {
		activeFile = fmt.Sprintf("master.v%d.key", active)
	}
	if !contains(names, activeFile) {
		return check("keys", "Vault master key", StatusFail,
			fmt.Sprintf("VERSION points at version %d but %s is missing", active, activeFile),
			"Restore "+filepath.Join(dir, activeFile)+" from backup.")
	}
	for _, name := range names {
		if name == "VERSION" || !strings.HasPrefix(name, "master.") {
			continue
		}
		info, err := e.fs.Stat(filepath.Join(dir, name))
		if err != nil {
			return check("keys", "Vault master key", StatusFail, name+": "+err.Error(), "Check permissions on "+dir+".")
		}
		if problem := e.keyPermProblem(name, info.Mode()); problem != "" {
			return check("keys", "Vault master key", StatusFail, problem, "chmod 600 "+filepath.Join(dir, name))
		}
	}
	raw, err := e.fs.ReadFile(filepath.Join(dir, activeFile))
	if err != nil {
		return check("keys", "Vault master key", StatusFail, "Active key file unreadable: "+err.Error(), "Fix permissions on the file.")
	}
	keyLen, err := decodedLen(raw)
	if err != nil {
		return check("keys", "Vault master key", StatusFail, err.Error(),
			"Restore "+filepath.Join(dir, activeFile)+" from backup; the file must hold a base64-encoded 32-byte key.")
	}
	if keyLen != 32 {
		return check("keys", "Vault master key", StatusFail,
			fmt.Sprintf("%s decodes to %d key bytes, expected 32", activeFile, keyLen),
			"Restore "+filepath.Join(dir, activeFile)+" from backup.")
	}
	return check("keys", "Vault master key", StatusOK,
		fmt.Sprintf("Keyring in %s: active version %d (%s, 32 key bytes), %d file(s); no key material printed",
			dir, active, activeFile, len(names)), "")
}

// tlsCheck verifies the configured serving certificate exists, parses, and is not close to expiry.
// Devices require TLS (S-01), so an unconfigured instance on a non-loopback bind still warns through
// config.Validate; here it is a skip.
func (e *env) tlsCheck(cfg config.Server, cfgErr error) Check {
	if cfgErr != nil {
		return check("tls", "TLS certificate", StatusSkip, "TLS configuration unavailable.", "Fix the config check first.")
	}
	if cfg.TLSCert == "" {
		return check("tls", "TLS certificate", StatusSkip, "No tls_cert configured (loopback development mode)",
			"Devices require TLS: set tls_cert and tls_key in "+config.ServerFile+" before enrolling hardware.")
	}
	info, err := e.fs.Stat(cfg.TLSCert)
	if err != nil {
		return check("tls", "TLS certificate", StatusFail, "tls_cert: "+err.Error(),
			"Issue a certificate with a SAN matching the access address and point tls_cert at it.")
	}
	if _, err := e.fs.Stat(cfg.TLSKey); err != nil {
		return check("tls", "TLS certificate", StatusFail, "tls_key: "+err.Error(),
			"tls_cert is set but the key is missing; fix tls_key in "+config.ServerFile+".")
	}
	cert, err := e.parseCert(cfg.TLSCert)
	if err != nil {
		return check("tls", "TLS certificate", StatusFail, err.Error(),
			"Re-issue the certificate; tls_cert must be a PEM X.509 certificate.")
	}
	now := e.now()
	subject := certIssuer(cert)
	detail := fmt.Sprintf("%s; expires %s; file %s mode %04o", subject, cert.NotAfter.UTC().Format(time.RFC3339),
		cfg.TLSCert, info.Mode().Perm())
	if now.After(cert.NotAfter) {
		return check("tls", "TLS certificate", StatusFail, detail+" (expired)", "Renew the certificate and restart the server.")
	}
	if now.Add(warnWindow).After(cert.NotAfter) {
		return check("tls", "TLS certificate", StatusWarn, detail+" (expires within 14 days)", "Renew the certificate.")
	}
	if now.Before(cert.NotBefore) {
		return check("tls", "TLS certificate", StatusFail, detail+" (not valid before "+cert.NotBefore.UTC().Format(time.RFC3339)+")",
			"The clock or the certificate start date is wrong; fix it and re-issue if needed.")
	}
	if len(cert.DNSNames) == 0 && len(cert.IPAddresses) == 0 {
		return check("tls", "TLS certificate", StatusWarn, detail+"; certificate carries no SAN",
			"Re-issue with a SAN matching the access address (S-04).")
	}
	return check("tls", "TLS certificate", StatusOK, detail, "")
}

func (e *env) parseCert(path string) (*x509.Certificate, error) {
	raw, err := e.fs.ReadFile(path)
	if err != nil {
		return nil, err
	}
	block, _ := pem.Decode(raw)
	if block == nil {
		return nil, fmt.Errorf("%s: no PEM block", filepath.Base(path))
	}
	return x509.ParseCertificate(block.Bytes)
}

func certIssuer(c *x509.Certificate) string {
	if c.Subject.CommonName != "" {
		return "CN " + c.Subject.CommonName
	}
	if len(c.DNSNames) > 0 {
		return "DNS " + c.DNSNames[0]
	}
	if len(c.IPAddresses) > 0 {
		return "IP " + c.IPAddresses[0].String()
	}
	return "subject " + c.SerialNumber.String()
}

// assetsCheck reports whether the compiled admin console is embedded, and whether it is the real
// build or the placeholder that `make web` replaces (O-01 "frontend assets").
func assetsCheck(opts Options) Check {
	probe := opts.Assets
	if probe == nil {
		probe = defaultAssetsProbe
	}
	if !probe() {
		return check("assets", "Embedded console assets", StatusFail,
			"No built console embedded (dist/index.html missing or placeholder)",
			"Build the console and rebuild the binary: make web && make build.")
	}
	return check("assets", "Embedded console assets", StatusOK, "Built console embedded.", "")
}

// permProblem renders a mode problem for dir against want, or "" when the mode is acceptable.
func (e *env) permProblem(mode fs.FileMode, path string, want fs.FileMode) string {
	if e.goos == "windows" {
		return ""
	}
	if mode.Perm() == want {
		return ""
	}
	return fmt.Sprintf("%s has mode %04o, expected %04o", path, mode.Perm(), want)
}

func (e *env) dirPermProblem(dir string) string {
	info, err := e.fs.Stat(dir)
	if err != nil {
		return "stat failed: " + err.Error()
	}
	return e.permProblem(info.Mode(), dir, 0o700)
}

// keyPermProblem enforces the vault rule: no group/other bits on unix. Owner bits may be stricter.
func (e *env) keyPermProblem(name string, mode fs.FileMode) string {
	if e.goos == "windows" {
		return ""
	}
	if mode.Perm()&0o077 != 0 {
		return fmt.Sprintf("%s is accessible to group or other (mode %04o)", name, mode.Perm())
	}
	if mode.Perm()&0o400 == 0 {
		return fmt.Sprintf("%s is not readable by its owner (mode %04o)", name, mode.Perm())
	}
	if mode.Perm()&0o007 != 0 {
		return fmt.Sprintf("%s has other bits (mode %04o)", name, mode.Perm())
	}
	return ""
}

func decodedLen(raw []byte) (int, error) {
	b, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(raw)))
	if err != nil {
		return 0, fmt.Errorf("key file is not valid base64: %v", err)
	}
	return len(b), nil
}

func contains(hay []string, needle string) bool {
	for _, s := range hay {
		if s == needle {
			return true
		}
	}
	return false
}

func errorsIsNotFound(err error) bool { return errors.Is(err, fs.ErrNotExist) }

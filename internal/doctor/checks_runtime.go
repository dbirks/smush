package doctor

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/dbirks/smush/internal/httpx"
)

// engineInfo is the parsed engines/quickjs/VERSION pin file.
type engineInfo struct {
	Name    string
	Tag     string
	URL     string
	SHA256  string
	License string
}

var sha256Pattern = regexp.MustCompile(`^[a-f0-9]{64}$`)

// engineCheck reports the pinned QuickJS-NG version and digest (O-01 "engine"). The native amalgamation
// is fetched on demand, so a missing VERSION file (an installed binary without the checkout nearby) is a
// skip, not a failure; a present but malformed pin is a failure because every build gate trusts it.
func (e *env) engineCheck() Check {
	path, _ := e.engineVersionPath()
	raw, err := e.fs.ReadFile(path)
	if err != nil {
		if errorsIsNotFound(err) {
			return check("engine", "QuickJS-NG engine pin", StatusSkip,
				fmt.Sprintf("%s not found", path),
				"Run doctor from the Smush checkout, or record the engine pin beside the instance; scripts/fetch-quickjs.sh trusts engines/quickjs/VERSION.")
		}
		return check("engine", "QuickJS-NG engine pin", StatusFail, err.Error(),
			"Make "+path+" readable by the smush user.")
	}
	inf, problems := parseEngineVersion(string(raw))
	if len(problems) > 0 {
		return check("engine", "QuickJS-NG engine pin", StatusFail,
			strings.Join(problems, "; ")+" in "+path,
			"Restore the pin file from the repository; the keys are name, tag, url, sha256 and license.")
	}
	detail := fmt.Sprintf("%s %s sha256:%s license %s", inf.Name, inf.Tag, short(inf.SHA256), inf.License)
	if fetched, msg, mismatch := e.fetchedEngine(path, inf.SHA256); fetched {
		detail += msg
		if mismatch {
			return check("engine", "QuickJS-NG engine pin", StatusWarn, detail,
				"Re-run scripts/fetch-quickjs.sh: the fetched amalgamation does not match the pin this build trusts.")
		}
	}
	if e.opts.EngineProbe != nil {
		status, probeDetail := e.opts.EngineProbe()
		if status != StatusOK {
			return check("engine", "QuickJS-NG engine pin", status, detail+"; "+probeDetail,
				"Rebuild the binary (make build); the embedded engine must match the pin.")
		}
		detail += "; " + probeDetail
	}
	return check("engine", "QuickJS-NG engine pin", StatusOK, detail, "")
}

// engineVersionPath resolves the pin file: the explicit option, then <repo root>/engines/quickjs/VERSION,
// then the bare relative path.
func (e *env) engineVersionPath() (string, bool) {
	if e.opts.EngineVersionFile != "" {
		return e.opts.EngineVersionFile, true
	}
	if e.repoRoot != "" {
		return filepath.Join(e.repoRoot, "engines", "quickjs", "VERSION"), false
	}
	return filepath.Join("engines", "quickjs", "VERSION"), false
}

// fetchedEngine reports whether the pinned amalgamation is present and matches the digest marker
// scripts/fetch-quickjs.sh writes.
func (e *env) fetchedEngine(versionFile, want string) (found bool, detail string, mismatch bool) {
	marker := filepath.Join(filepath.Dir(versionFile), "src", ".sha256")
	raw, err := e.fs.ReadFile(marker)
	if err != nil {
		return false, "", false
	}
	got := strings.TrimSpace(string(raw))
	if got == want {
		return true, "; fetched sources match the pin", false
	}
	return true, fmt.Sprintf("; fetched sources carry sha256:%s, not the pin", short(got)), true
}

func parseEngineVersion(s string) (engineInfo, []string) {
	values := map[string]string{}
	for _, line := range strings.Split(s, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		values[strings.TrimSpace(k)] = strings.TrimSpace(v)
	}
	inf := engineInfo{
		Name: values["name"], Tag: values["tag"], URL: values["url"],
		SHA256: strings.ToLower(values["sha256"]), License: values["license"],
	}
	var problems []string
	if inf.Name == "" {
		problems = append(problems, "missing name")
	}
	if inf.Tag == "" {
		problems = append(problems, "missing tag")
	}
	if inf.SHA256 == "" {
		problems = append(problems, "missing sha256")
	} else if !sha256Pattern.MatchString(inf.SHA256) {
		problems = append(problems, "sha256 is not 64 hex characters")
	} else if _, err := hex.DecodeString(inf.SHA256); err != nil {
		problems = append(problems, "sha256 does not decode")
	}
	if inf.License == "" {
		problems = append(problems, "missing license")
	}
	if inf.URL != "" && !strings.HasPrefix(inf.URL, "https://") {
		problems = append(problems, "url must be https")
	}
	return inf, problems
}

// problemMessage strips the httpx code prefix so details read as sentences.
func problemMessage(err error) string {
	var p *httpx.Problem
	if errors.As(err, &p) && p != nil {
		return firstLine(p.Message)
	}
	return firstLine(err.Error())
}

func short(s string) string {
	if len(s) > 12 {
		return s[:12]
	}
	return s
}

// ociCheck reports whether rootless Podman can host OCI backends. The OCI driver is optional, so this
// check never fails the base server: an absent runtime is a skip with the install remedy (O-01).
func (e *env) ociCheck(ctx context.Context) Check {
	err := e.oci(ctx)
	if err == nil {
		bin, lookErr := e.lookPath("podman")
		if lookErr != nil {
			bin = "configured OCI binary"
		}
		return check("oci", "OCI backend runtime", StatusOK, "rootless podman available ("+bin+")", "")
	}
	msg := problemMessage(err)
	if strings.Contains(msg, "not found") || strings.Contains(msg, "no such file") {
		if _, dockerErr := e.lookPath("docker"); dockerErr == nil {
			return check("oci", "OCI backend runtime", StatusSkip,
				"podman not found; docker is present but the OCI driver only speaks rootless podman",
				"Install podman and run it rootless for the smush user, or leave OCI backends unused; the base server works without it.")
		}
		return check("oci", "OCI backend runtime", StatusSkip, "podman not found",
			"Install podman and run it rootless for the smush user to enable OCI backends; the base server works without it.")
	}
	return check("oci", "OCI backend runtime", StatusWarn, msg,
		"Configure rootless podman for the smush user (see https://github.com/containers/podman/blob/main/docs/source/tutorials.md); OCI backends stay unavailable until then.")
}

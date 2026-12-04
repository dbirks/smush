package version

import (
	"strings"
	"testing"
)

// isHex reports a plausible `git rev-parse --short` stamp (only Commit is stamped by `make build`).
func isHex(s string) bool {
	if len(s) < 7 {
		return false
	}
	for _, r := range s {
		switch {
		case r >= '0' && r <= '9', r >= 'a' && r <= 'f', r >= 'A' && r <= 'F':
		default:
			return false
		}
	}
	return true
}

func TestVersionInfoFields(t *testing.T) {
	info := Info()

	wantKeys := []string{"version", "commit", "protocolVersion", "sdkVersion", "runtimeVersion"}
	if len(info) != len(wantKeys) {
		t.Fatalf("Info() returned %d keys, want %d (%v)", len(info), len(wantKeys), wantKeys)
	}
	for _, k := range wantKeys {
		if _, ok := info[k]; !ok {
			t.Fatalf("Info() missing key %q (keys: %v)", k, keysOf(info))
		}
	}

	str := func(key string) string {
		t.Helper()
		v, ok := info[key].(string)
		if !ok {
			t.Fatalf("Info()[%q] = %#v, want string", key, info[key])
		}
		if strings.TrimSpace(v) == "" {
			t.Fatalf("Info()[%q] is empty", key)
		}
		return v
	}

	// Every field must agree with the corresponding package variable.
	for key, src := range map[string]string{
		"version":        Version,
		"commit":         Commit,
		"sdkVersion":     SDKVersion,
		"runtimeVersion": RuntimeVersion,
	} {
		if got := str(key); got != src {
			t.Fatalf("Info()[%q] = %q, package variable is %q", key, got, src)
		}
	}
	proto, ok := info["protocolVersion"].(int)
	if !ok {
		t.Fatalf("Info()[%q] = %#v, want int", "protocolVersion", info["protocolVersion"])
	}
	if proto != ProtocolVersion {
		t.Fatalf("Info()[protocolVersion] = %d, package variable is %d", proto, ProtocolVersion)
	}

	// Defaults observed by `go test`: only `make build` passes -X, and it stamps Commit only.
	if Version != "0.1.0-dev" {
		t.Errorf("default Version = %q, want %q", Version, "0.1.0-dev")
	}
	if SDKVersion != "0.1.0" {
		t.Errorf("default SDKVersion = %q, want %q", SDKVersion, "0.1.0")
	}
	if RuntimeVersion != "1.0.0" {
		t.Errorf("default RuntimeVersion = %q, want %q", RuntimeVersion, "1.0.0")
	}
	if ProtocolVersion != 1 {
		t.Errorf("default ProtocolVersion = %d, want 1", ProtocolVersion)
	}
	switch {
	case Commit == "unknown":
	case isHex(Commit):
		t.Skipf("Commit was stamped via -X (%q); default assertion only valid for unstamped builds", Commit)
	default:
		t.Errorf("default Commit = %q, want %q or a hex sha stamp", Commit, "unknown")
	}

	// The wire payload must also carry the unstamped identity as reported by the API/info path.
	if got := str("version"); !strings.Contains(got, "0.1.0") {
		t.Fatalf("Info()[version] = %q, want it to derive from the 0.1.0 series default", got)
	}

	// Info() builds a fresh map: callers (api/info, doctor) must not be able to corrupt each other.
	info["version"] = "tampered"
	info["extra"] = true
	fresh := Info()
	if len(fresh) != len(wantKeys) {
		t.Fatalf("Info() leaked caller mutation: %v", keysOf(fresh))
	}
	if got, _ := fresh["version"].(string); got != Version {
		t.Fatalf("Info() after mutation returned version %q, want %q", got, Version)
	}
}

func keysOf(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

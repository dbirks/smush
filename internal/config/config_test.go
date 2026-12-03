package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeServerFile(t *testing.T, p Paths, body string) {
	t.Helper()
	if err := p.Ensure(); err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	if err := os.WriteFile(filepath.Join(p.Config, ServerFile), []byte(body), 0600); err != nil {
		t.Fatalf("write server.toml: %v", err)
	}
}

func tempPaths(t *testing.T) Paths {
	t.Helper()
	root := filepath.Join(t.TempDir(), "inst")
	return Paths{
		Config: filepath.Join(root, "config"),
		Data:   filepath.Join(root, "data"),
		Cache:  filepath.Join(root, "cache"),
	}
}

func TestLoadServerMissingFile(t *testing.T) {
	p := tempPaths(t)
	got, err := LoadServer(p)
	if err != nil {
		t.Fatalf("LoadServer: %v", err)
	}
	if want := DefaultServer(); got != want {
		t.Fatalf("LoadServer = %+v, want defaults %+v", got, want)
	}
	if got.Listen != DefaultListen || got.PreviewListen != "127.0.0.1:8081" || got.LogLevel != "info" {
		t.Fatalf("defaults = %+v", got)
	}
	if err := got.Validate(); err != nil {
		t.Fatalf("defaults must validate: %v", err)
	}
}

func TestLoadServerPartialFile(t *testing.T) {
	p := tempPaths(t)
	writeServerFile(t, p, "listen = \"0.0.0.0:8443\"\ntls_cert = \"/etc/smush/tls.pem\"\ntls_key = \"/etc/smush/tls-key.pem\"\npublic_url = \"https://10.0.0.54:8443\"\n")
	got, err := LoadServer(p)
	if err != nil {
		t.Fatalf("LoadServer: %v", err)
	}
	if got.Listen != "0.0.0.0:8443" || got.TLSCert != "/etc/smush/tls.pem" || got.DevInsecureHTTP {
		t.Fatalf("LoadServer = %+v", got)
	}
	if got.PreviewListen != "0.0.0.0:8444" {
		t.Fatalf("PreviewListen = %q, want the derived 0.0.0.0:8444", got.PreviewListen)
	}
	if got.LogLevel != "info" {
		t.Fatalf("LogLevel = %q, want the default info", got.LogLevel)
	}
	if err := got.Validate(); err != nil {
		t.Fatalf("Validate with TLS: %v", err)
	}
}

func TestLoadServerUnknownKey(t *testing.T) {
	p := tempPaths(t)
	writeServerFile(t, p, "listen = \"127.0.0.1:8080\"\nnot_a_setting = 1\n")
	if _, err := LoadServer(p); err == nil {
		t.Fatal("LoadServer accepted an unknown key")
	}
}

func TestLoadServerBadTOML(t *testing.T) {
	p := tempPaths(t)
	writeServerFile(t, p, "listen = \n")
	if _, err := LoadServer(p); err == nil {
		t.Fatal("LoadServer accepted malformed TOML")
	}
}

func TestValidateLoopbackAndLAN(t *testing.T) {
	for _, tc := range []struct {
		name    string
		srv     Server
		wantErr bool
	}{
		{"loopback no tls", Server{Listen: "127.0.0.1:8080", PreviewListen: "127.0.0.1:8081", LogLevel: "info"}, false},
		{"localhost no tls", Server{Listen: "localhost:8080", PreviewListen: "localhost:8081"}, false},
		{"ipv6 loopback no tls", Server{Listen: "[::1]:8080", PreviewListen: "[::1]:8081"}, false},
		{"lan with tls", Server{Listen: "0.0.0.0:8443", PreviewListen: "0.0.0.0:8444", TLSCert: "c", TLSKey: "k"}, false},
		{"lan without tls", Server{Listen: "0.0.0.0:8443", PreviewListen: "0.0.0.0:8444"}, true},
		{"wildcard empty host", Server{Listen: ":8443", PreviewListen: ":8444"}, true},
		{"lan ip without tls", Server{Listen: "10.0.0.54:8443", PreviewListen: "10.0.0.54:8444"}, true},
		{"lan with dev insecure http", Server{Listen: "0.0.0.0:8443", PreviewListen: "0.0.0.0:8444", DevInsecureHTTP: true}, false},
		{"cert without key", Server{Listen: "0.0.0.0:8443", PreviewListen: "0.0.0.0:8444", TLSCert: "c"}, true},
		{"bad listen", Server{Listen: "nonsense", PreviewListen: "127.0.0.1:8081"}, true},
		{"empty listen uses the loopback default", Server{}, false},
		{"lan without tls, preview unset", Server{Listen: "0.0.0.0:8443"}, true},
		{"loopback, preview unset", Server{Listen: "127.0.0.1:9999"}, false},
		{"bad log level", Server{Listen: "127.0.0.1:8080", PreviewListen: "127.0.0.1:8081", LogLevel: "shout"}, true},
		{"bad public url", Server{Listen: "127.0.0.1:8080", PreviewListen: "127.0.0.1:8081", PublicURL: "ftp://x"}, true},
		{"public url creds", Server{Listen: "127.0.0.1:8080", PreviewListen: "127.0.0.1:8081", PublicURL: "https://a:b@host"}, true},
		{"http public url dev", Server{Listen: "0.0.0.0:8080", PreviewListen: "0.0.0.0:8081", PublicURL: "http://10.0.0.54:8080", DevInsecureHTTP: true}, false},
		// M1-R-010: the preview origin is held to the same rule as the control origin.
		{"loopback listen, lan preview", Server{Listen: "127.0.0.1:8080", PreviewListen: "0.0.0.0:8081"}, true},
		{"loopback listen, lan preview with tls", Server{Listen: "127.0.0.1:8443", PreviewListen: "10.0.0.54:8444", TLSCert: "c", TLSKey: "k"}, false},
		{"loopback listen, lan preview dev insecure", Server{Listen: "127.0.0.1:8080", PreviewListen: "0.0.0.0:8081", DevInsecureHTTP: true}, false},
		{"loopback listen, wildcard preview", Server{Listen: "127.0.0.1:8080", PreviewListen: ":8081"}, true},
		{"loopback listen, ipv6 loopback preview", Server{Listen: "127.0.0.1:8080", PreviewListen: "[::1]:8081"}, false},
		{"lan listen, loopback preview without tls", Server{Listen: "0.0.0.0:8443", PreviewListen: "127.0.0.1:8081"}, true},
		{"bad preview listen", Server{Listen: "127.0.0.1:8080", PreviewListen: "nonsense"}, true},
	} {
		err := tc.srv.Validate()
		if tc.wantErr && err == nil {
			t.Errorf("%s: Validate() = nil, want error", tc.name)
		}
		if !tc.wantErr && err != nil {
			t.Errorf("%s: Validate() = %v, want nil", tc.name, err)
		}
	}
}

func TestValidateRemedyText(t *testing.T) {
	err := Server{Listen: "0.0.0.0:8443", PreviewListen: "0.0.0.0:8444"}.Validate()
	if err == nil {
		t.Fatal("Validate() = nil, want an error")
	}
	msg := err.Error()
	for _, want := range []string{"tls_cert", "tls_key", "dev_insecure_http"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("error %q does not mention %s", msg, want)
		}
	}
}

// TestValidatePreviewRemedyText pins M1-R-010: a cleartext non-loopback preview bind is refused and
// the error says which address and how to allow it.
func TestValidatePreviewRemedyText(t *testing.T) {
	err := Server{Listen: "127.0.0.1:8080", PreviewListen: "0.0.0.0:8081"}.Validate()
	if err == nil {
		t.Fatal("Validate() = nil, want an error for a cleartext non-loopback preview_listen")
	}
	msg := err.Error()
	for _, want := range []string{"preview_listen", "0.0.0.0:8081", "tls_cert", "tls_key", "dev_insecure_http"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("error %q does not mention %s", msg, want)
		}
	}
}

func TestDefaultPreviewListen(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"127.0.0.1:8080", "127.0.0.1:8081"},
		{"localhost:8080", "localhost:8081"},
		{"0.0.0.0:8443", "0.0.0.0:8444"},
		{"[::1]:8080", "[::1]:8081"},
		{":8080", "0.0.0.0:8081"},
	} {
		got, err := DefaultPreviewListen(tc.in)
		if err != nil {
			t.Fatalf("DefaultPreviewListen(%q): %v", tc.in, err)
		}
		if got != tc.want {
			t.Fatalf("DefaultPreviewListen(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
	for _, bad := range []string{"", "127.0.0.1", "example.com:http", "127.0.0.1:65535", "127.0.0.1:0"} {
		if _, err := DefaultPreviewListen(bad); err == nil {
			t.Fatalf("DefaultPreviewListen(%q) succeeded, want error", bad)
		}
	}
}

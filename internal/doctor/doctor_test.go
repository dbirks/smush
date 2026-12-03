package doctor

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestHealth(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) }))
	checks := Run(context.Background(), Options{Home: t.TempDir(), Server: srv.URL})
	srv.Close()
	found := false
	for _, c := range checks {
		if c.ID == "health" {
			found = true
			if c.Status != "ok" {
				t.Fatal(c)
			}
		}
	}
	if !found {
		t.Fatal("missing health")
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()
	checks = Run(context.Background(), Options{Home: t.TempDir(), Server: "http://" + addr})
	for _, c := range checks {
		if c.ID == "health" {
			if c.Status != "fail" || c.Remedy == "" {
				t.Fatal(c)
			}
			return
		}
	}
	t.Fatal("missing health")
}

package wasm

import (
	"crypto/rand"
	"reflect"
	"testing"

	"github.com/fastschema/qjs"
)

// QuickJS's Math.random uses wall time and the guest has no Web Crypto API.
// Inspect wazero's pinned module configuration directly instead.
func TestWASIModuleConfigUsesCryptoRand(t *testing.T) {
	cfg := reflect.ValueOf(qjs.NewWASIModuleConfig()).Elem()
	source := cfg.FieldByName("randSource")
	if !source.IsValid() || source.IsNil() || !source.Elem().Equal(reflect.ValueOf(rand.Reader)) {
		t.Fatal("WASI module configuration does not use crypto/rand.Reader")
	}
}

package wasm

import (
	"context"
	"testing"
)

func TestFreshGuestsRandomSequencesDiffer(t *testing.T) {
	var sequences [2]string
	for i := range sequences {
		g, err := newGuestUnreported(context.Background(), probeConfig())
		if err != nil {
			t.Fatal(err)
		}
		v, err := g.eval("random", `JSON.stringify(Array.from({length: 16}, () => Math.random()))`)
		if err != nil {
			g.close()
			t.Fatal(err)
		}
		sequences[i] = v.String()
		g.freeSafe(v)
		g.close()
	}
	if sequences[0] == sequences[1] {
		t.Fatal("fresh guests produced identical Math.random sequences")
	}
}

package releases

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"testing"

	"github.com/dbirks/smush/internal/testutil"
)

func TestRotationStatementsSurviveInterruptedResponse(t *testing.T) {
	ctx := context.Background()
	db := newDB(t)
	dir := t.TempDir() + "/keys"
	clock := testutil.NewClock()
	s := NewSigner(db, dir, clock.Now)
	oldID, oldPub, err := s.EnsureKey(ctx)
	if err != nil {
		t.Fatal(err)
	}
	interrupted := errors.New("interrupted after commit")
	s.afterRotationCommit = func() error { return interrupted }
	if _, _, err := s.Rotate(ctx); !errors.Is(err, interrupted) {
		t.Fatalf("Rotate error = %v", err)
	}

	restarted := NewSigner(db, dir, clock.Now)
	chain, err := restarted.RotationStatements(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(chain) != 1 {
		t.Fatalf("chain length = %d", len(chain))
	}
	newID, newPub := verifyRotation(t, chain[0], oldID, oldPub)
	if _, _, err := restarted.Rotate(ctx); err != nil {
		t.Fatal(err)
	}
	chain, err = restarted.RotationStatements(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(chain) != 2 {
		t.Fatalf("chain length = %d", len(chain))
	}
	firstID, firstPub := verifyRotation(t, chain[0], oldID, oldPub)
	if firstID != newID || !firstPub.Equal(newPub) {
		t.Fatal("first rotation changed")
	}
	lastID, _ := verifyRotation(t, chain[1], firstID, firstPub)
	active, err := restarted.ActiveKeyID(ctx)
	if err != nil || lastID != active {
		t.Fatalf("active key = %q, error = %v, want %q", active, err, lastID)
	}
}

func verifyRotation(t *testing.T, statement RotationStatement, oldID string, oldPub ed25519.PublicKey) (string, ed25519.PublicKey) {
	t.Helper()
	sig, err := base64.StdEncoding.DecodeString(statement.Signature)
	if err != nil || !ed25519.Verify(oldPub, statement.Statement, sig) {
		t.Fatalf("invalid signature: %v", err)
	}
	var payload struct {
		PreviousKeyID string `json:"previousKeyId"`
		NewKeyID      string `json:"newKeyId"`
		NewPublicKey  string `json:"newPublicKey"`
		NotBefore     string `json:"notBefore"`
	}
	if err := json.Unmarshal(statement.Statement, &payload); err != nil {
		t.Fatal(err)
	}
	pub, err := base64.StdEncoding.DecodeString(payload.NewPublicKey)
	if err != nil || len(pub) != ed25519.PublicKeySize || payload.PreviousKeyID != oldID || payload.NewKeyID != KeyID(pub) || payload.NotBefore == "" {
		t.Fatalf("invalid rotation payload: %+v, %v", payload, err)
	}
	return payload.NewKeyID, ed25519.PublicKey(pub)
}

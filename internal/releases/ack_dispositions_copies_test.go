package releases

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// The AC-11 ack-conflict disposition table (RR39-009) is one file that the Android and Apple suites
// each run against their own implementation. The two hosts only agree while the three copies are the
// same bytes, and the table is only worth sharing while it still covers every (sent × live) pair.
var ackDispositionCopies = []string{
	"protocol/fixtures/ack-conflict-dispositions.json",
	"clients/android/app/src/test/resources/ack-conflict-dispositions.json",
	"clients/apple/Packages/SmushCore/Tests/SmushCoreTests/Resources/ack-conflict-dispositions.json",
}

func TestAckDispositionVectorCopiesAreIdenticalAndComplete(t *testing.T) {
	read := func(rel string) []byte {
		b, err := os.ReadFile(filepath.Join("..", "..", filepath.FromSlash(rel)))
		if err != nil {
			t.Fatalf("read %s: %v", rel, err)
		}
		return b
	}
	proto := read(ackDispositionCopies[0])
	for _, rel := range ackDispositionCopies[1:] {
		if !bytes.Equal(proto, read(rel)) {
			t.Fatalf("%s and %s differ; re-copy the protocol file over the host copy", ackDispositionCopies[0], rel)
		}
	}

	var vectors []struct {
		Name          string  `json:"name"`
		Sent          string  `json:"sent"`
		CurrentStatus *string `json:"currentStatus"`
		Want          string  `json:"want"`
	}
	if err := json.Unmarshal(proto, &vectors); err != nil {
		t.Fatalf("%s is not the shape the hosts parse: %v", ackDispositionCopies[0], err)
	}
	statuses := []string{"queued", "downloading", "activating", "healthy", "failed", "blocked", "rolled_back"}
	known := map[string]bool{}
	for _, s := range statuses {
		known[s] = true
	}
	wants := map[string]bool{"terminal": true, "superseded": true, "backoff": true, "unsupported": true}
	// pairs maps (sent × live) to the want the first vector for that cell pinned; a repeat of the
	// same cell with a different want is a self-contradictory table (RR45-003), which the hosts would
	// each fail on but which the cheap cross-host gate must see too.
	pairs := map[string]string{}
	// vectorByPair remembers the first vector per cell so the failure can name both of them.
	vectorByPair := map[string]string{}
	names := map[string]bool{}
	for _, v := range vectors {
		if v.Name == "" || names[v.Name] {
			t.Fatalf("vector name %q is empty or duplicated", v.Name)
		}
		names[v.Name] = true
		if !known[v.Sent] || !wants[v.Want] {
			t.Fatalf("vector %s: sent %q or want %q outside the contract", v.Name, v.Sent, v.Want)
		}
		live := "<missing>"
		if v.CurrentStatus != nil {
			live = *v.CurrentStatus
			if !known[live] {
				live = "<unknown>"
			}
		}
		if (live == "<missing>" || live == "<unknown>") && v.Want != "unsupported" {
			t.Fatalf("vector %s: an unusable currentStatus must be unsupported (ADR-0032), got %s", v.Name, v.Want)
		}
		pair := v.Sent + "|" + live
		if want, seen := pairs[pair]; seen {
			if want != v.Want {
				t.Fatalf("vectors %s and %s give contradicting wants for %s/%s: %s vs %s",
					vectorByPair[pair], v.Name, v.Sent, live, want, v.Want)
			}
		} else {
			pairs[pair] = v.Want
			vectorByPair[pair] = v.Name
		}
	}
	for _, sent := range statuses {
		for _, live := range append(append([]string{}, statuses...), "<missing>", "<unknown>") {
			if _, ok := pairs[sent+"|"+live]; !ok {
				t.Errorf("no vector for sent=%s currentStatus=%s", sent, live)
			}
		}
	}
}

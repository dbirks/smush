package releases

// The ack-conflict disposition table is one document with three carriers: the protocol copy is the
// source of truth, the Android test-resources copy feeds
// clients/android/app/src/test/kotlin/com/smush/app/AckConflictDispositionVectorsTest.kt, and the Apple
// test-resources copy feeds AckConflictDispositionVectorsTests.swift. Each host reads its own bundled
// copy and the copies are replicated rather than generated, so this test is what keeps the three from
// drifting apart. ADR-0032 fixes the two special buckets: an ack conflict whose currentStatus is
// absent/null, or whose value this table does not list, is UNSUPPORTED — a host may not guess a
// disposition for a status it cannot interpret.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

const (
	// ackDispositionMissingBucket is the pseudo-status for a conflict that carried no currentStatus
	// at all — an absent key and a JSON null are the same situation to a host.
	ackDispositionMissingBucket = "<missing>"
	// ackDispositionUnknownBucket is the pseudo-status for a currentStatus outside the known set.
	ackDispositionUnknownBucket = "<unknown>"
	// ackDispositionUnsupported is the only disposition either pseudo-status may map to.
	ackDispositionUnsupported = "unsupported"
)

// ackDispositionStatuses are the deployment statuses the protocol knows about today.
var ackDispositionStatuses = []string{
	"queued", "downloading", "activating", "healthy", "failed", "blocked", "rolled_back",
}

// ackDispositionWants are the dispositions a host may report for a conflicting ack.
var ackDispositionWants = []string{"terminal", "superseded", "backoff", "unsupported"}

// ackDispositionCopies lists the three repo-relative carriers, protocol copy first.
var ackDispositionCopies = []string{
	"protocol/fixtures/ack-conflict-dispositions.json",
	"clients/android/app/src/test/resources/ack-conflict-dispositions.json",
	"clients/apple/Packages/SmushCore/Tests/SmushCoreTests/Resources/ack-conflict-dispositions.json",
}

// ackDispositionVector is one row of the table. CurrentStatus is a pointer so an absent key and a JSON
// null both fall in the <missing> bucket, and so any other JSON type is a decode failure rather than an
// accidentally empty status.
type ackDispositionVector struct {
	Name          string  `json:"name"`
	Sent          string  `json:"sent"`
	CurrentStatus *string `json:"currentStatus"`
	Want          string  `json:"want"`
}

// bucket is the live-status half of the vector's pair key.
func (v ackDispositionVector) bucket() string {
	if v.CurrentStatus == nil {
		return ackDispositionMissingBucket
	}
	for _, s := range ackDispositionStatuses {
		if s == *v.CurrentStatus {
			return s
		}
	}
	return ackDispositionUnknownBucket
}

// pair names the (sent × live) situation the vector answers.
func (v ackDispositionVector) pair() string { return v.Sent + " vs " + v.bucket() }

// label identifies the vector in a finding message; an unnamed row falls back to its index.
func (v ackDispositionVector) label(i int) string {
	if strings.TrimSpace(v.Name) != "" {
		return v.Name
	}
	return fmt.Sprintf("vector #%d", i)
}

// ackDispositionRepoRoot resolves the work-tree root from this package's directory.
func ackDispositionRepoRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatalf("resolve repo root: %v", err)
	}
	return root
}

// ackDispositionReadTable decodes one copy of the table. Unknown keys are rejected so a typo in the
// fixture ("expects" for "want") surfaces as a decode failure instead of a hole in coverage.
func ackDispositionReadTable(raw []byte) ([]ackDispositionVector, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var vectors []ackDispositionVector
	if err := dec.Decode(&vectors); err != nil {
		return nil, fmt.Errorf("decode disposition table: %w", err)
	}
	if extra, err := dec.Token(); err != io.EOF {
		return nil, fmt.Errorf("disposition table has trailing JSON content (token %v, err %v)", extra, err)
	}
	if len(vectors) == 0 {
		return nil, errors.New("disposition table is empty")
	}
	return vectors, nil
}

// ackDispositionFindings checks the table's content against the contract and returns every violation,
// sorted, so one run reports all of them.
func ackDispositionFindings(vectors []ackDispositionVector) []string {
	statusSet := make(map[string]bool, len(ackDispositionStatuses))
	for _, s := range ackDispositionStatuses {
		statusSet[s] = true
	}
	wantSet := make(map[string]bool, len(ackDispositionWants))
	for _, w := range ackDispositionWants {
		wantSet[w] = true
	}

	var out []string
	byName := make(map[string]int, len(vectors))
	first := make(map[string]int, len(vectors)) // pair key -> index of the first vector answering it

	for i, v := range vectors {
		label := v.label(i)

		if strings.TrimSpace(v.Name) == "" {
			out = append(out, fmt.Sprintf("%s: name is empty", label))
		} else if prev, dup := byName[v.Name]; dup {
			out = append(out, fmt.Sprintf("%s: name is reused by vector #%d", label, prev))
		} else {
			byName[v.Name] = i
		}

		if !statusSet[v.Sent] {
			out = append(out, fmt.Sprintf("%s: sent status %q is not one of %s",
				label, v.Sent, strings.Join(ackDispositionStatuses, ", ")))
		}
		if !wantSet[v.Want] {
			out = append(out, fmt.Sprintf("%s: want %q is not one of %s",
				label, v.Want, strings.Join(ackDispositionWants, ", ")))
		}

		bucket := v.bucket()
		if (bucket == ackDispositionMissingBucket || bucket == ackDispositionUnknownBucket) &&
			v.Want != ackDispositionUnsupported {
			out = append(out, fmt.Sprintf("%s: %s must want %q (ADR-0032: an unreadable currentStatus is never interpreted), got %q",
				label, v.pair(), ackDispositionUnsupported, v.Want))
		}

		key := v.pair()
		prev, seen := first[key]
		if !seen {
			first[key] = i
			continue
		}
		if vectors[prev].Want != v.Want {
			out = append(out, fmt.Sprintf("%s is answered twice with contradicting wants: %s says %q, %s says %q",
				key, vectors[prev].label(prev), vectors[prev].Want, label, v.Want))
		}
		// An identical repeat is allowed: it says nothing the first vector did not.
	}

	// Coverage: every sent status against every live bucket, including the two pseudo-buckets.
	buckets := append(append([]string{}, ackDispositionStatuses...),
		ackDispositionMissingBucket, ackDispositionUnknownBucket)
	var holes []string
	for _, sent := range ackDispositionStatuses {
		for _, b := range buckets {
			if _, ok := first[sent+" vs "+b]; !ok {
				holes = append(holes, sent+" vs "+b)
			}
		}
	}
	if len(holes) > 0 {
		sort.Strings(holes)
		out = append(out, fmt.Sprintf("no disposition vector for %d pair(s): %s", len(holes), strings.Join(holes, ", ")))
	}

	sort.Strings(out)
	return out
}

// ackDispositionValidate reads the three copies under root and reports, as one error, every copy that
// is not byte-identical, an undecodable table, and every contract violation in it.
func ackDispositionValidate(root string) error {
	protocol, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(ackDispositionCopies[0])))
	if err != nil {
		return fmt.Errorf("read protocol copy: %w", err)
	}
	var problems []string
	for _, rel := range ackDispositionCopies[1:] {
		b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
		if err != nil {
			problems = append(problems, fmt.Sprintf("read %s: %v", rel, err))
			continue
		}
		if !bytes.Equal(protocol, b) {
			problems = append(problems, fmt.Sprintf("%s is not a byte-identical copy of %s", rel, ackDispositionCopies[0]))
		}
	}
	vectors, err := ackDispositionReadTable(protocol)
	if err != nil {
		return errors.Join(append([]error{err}, toErrors(problems)...)...)
	}
	problems = append(problems, ackDispositionFindings(vectors)...)
	if len(problems) > 0 {
		return errors.New(strings.Join(problems, "\n"))
	}
	return nil
}

func toErrors(findings []string) []error {
	out := make([]error, 0, len(findings))
	for _, f := range findings {
		out = append(out, errors.New(f))
	}
	return out
}

func TestAckDispositionVectorCopiesAreIdenticalAndComplete(t *testing.T) {
	root := ackDispositionRepoRoot(t)
	if err := ackDispositionValidate(root); err != nil {
		t.Fatalf("the ack conflict disposition table is not usable by all three carriers:\n%s", err)
	}

	// Sanity on size: the contract needs one vector per (sent × bucket) pair, i.e. 7 statuses ×
	// (7 statuses + <missing> + <unknown>). Anything smaller cannot have covered the matrix.
	protocol, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(ackDispositionCopies[0])))
	if err != nil {
		t.Fatal(err)
	}
	vectors := ackDispositionMustRead(t, protocol)
	if want := len(ackDispositionStatuses) * (len(ackDispositionStatuses) + 2); len(vectors) < want {
		t.Errorf("disposition table has %d vectors, want at least %d", len(vectors), want)
	}
}

// TestAckDispositionTableAcceptsBothMissingSpellings pins the decoding rule behind the <missing>
// bucket: the table uses both an absent key and a JSON null, and both must reach the same bucket.
func TestAckDispositionTableAcceptsBothMissingSpellings(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(ackDispositionRepoRoot(t), filepath.FromSlash(ackDispositionCopies[0])))
	if err != nil {
		t.Fatal(err)
	}
	var rows []map[string]json.RawMessage
	if err := json.Unmarshal(raw, &rows); err != nil {
		t.Fatal(err)
	}
	absent, null := 0, 0
	for _, row := range rows {
		status, ok := row["currentStatus"]
		switch {
		case !ok:
			absent++
		case string(status) == "null":
			null++
		}
	}
	if absent == 0 || null == 0 {
		t.Fatalf("table should exercise both missing spellings, found %d absent keys and %d nulls", absent, null)
	}
	for _, v := range ackDispositionMustRead(t, raw) {
		if v.bucket() != ackDispositionMissingBucket {
			continue
		}
		if v.Want != ackDispositionUnsupported {
			t.Errorf("%s: <missing> wants %q, want %q", v.Name, v.Want, ackDispositionUnsupported)
		}
	}
}

// TestAckDispositionCopiesNegativeCases probes the checker itself. Each broken state below must be
// reported; the untouched table, replicated into a scratch tree, must be accepted. No tracked fixture
// is ever written — every mutation happens in a throw-away tree under t.TempDir().
func TestAckDispositionCopiesNegativeCases(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(ackDispositionRepoRoot(t), filepath.FromSlash(ackDispositionCopies[0])))
	if err != nil {
		t.Fatal(err)
	}

	// The harness has to accept the real table before its rejections mean anything, and it has to
	// accept a table that simply repeats a pair with the same answer.
	pristine := ackDispositionTree(t, raw)
	if err := ackDispositionValidate(pristine); err != nil {
		t.Fatalf("untouched copy of the real table was rejected:\n%s", err)
	}
	repeat := ackDispositionMustRead(t, raw)
	dupe := repeat[0]
	dupe.Name = dupe.Name + "-again"
	if err := ackDispositionValidate(ackDispositionTree(t, ackDispositionWrite(t, append(repeat, dupe)...))); err != nil {
		t.Fatalf("identical repeat of a pair was rejected:\n%s", err)
	}

	// The failure message for a contradicting pair has to name both vectors; this is the pair the
	// probe below duplicates.
	firstName := ackDispositionMustRead(t, raw)[0].Name

	for _, tc := range []struct {
		name        string
		mutate      func(t *testing.T, raw []byte) []byte // content mutation
		driftCopy   string                                // or drift one carrier instead
		wantPhrases []string                              // each must appear in the reported error
	}{
		{
			name:        "carrier drift",
			driftCopy:   ackDispositionCopies[1],
			wantPhrases: []string{ackDispositionCopies[1], ackDispositionCopies[0]},
		},
		{
			name: "dropped pair leaves a coverage hole",
			mutate: func(t *testing.T, raw []byte) []byte {
				vectors := ackDispositionMustRead(t, raw)
				drop := -1
				for i, v := range vectors {
					if v.pair() == "queued vs healthy" {
						drop = i
					}
				}
				if drop < 0 {
					t.Fatal("fixture lost the queued vs healthy vector")
				}
				return ackDispositionWrite(t, append(vectors[:drop], vectors[drop+1:]...)...)
			},
			wantPhrases: []string{"no disposition vector", "queued vs healthy"},
		},
		{
			name: "missing-status rule flipped",
			mutate: func(t *testing.T, raw []byte) []byte {
				vectors := ackDispositionMustRead(t, raw)
				flips := 0
				for i, v := range vectors {
					if v.bucket() == ackDispositionMissingBucket {
						vectors[i].Want = "backoff"
						flips++
					}
				}
				if flips == 0 {
					t.Fatal("fixture has no <missing> vectors to flip")
				}
				return ackDispositionWrite(t, vectors...)
			},
			wantPhrases: []string{ackDispositionMissingBucket, "unsupported"},
		},
		{
			name: "unknown-status rule flipped",
			mutate: func(t *testing.T, raw []byte) []byte {
				vectors := ackDispositionMustRead(t, raw)
				flips := 0
				for i, v := range vectors {
					if v.bucket() == ackDispositionUnknownBucket {
						vectors[i].Want = "terminal"
						flips++
					}
				}
				if flips == 0 {
					t.Fatal("fixture has no <unknown> vectors to flip")
				}
				return ackDispositionWrite(t, vectors...)
			},
			wantPhrases: []string{ackDispositionUnknownBucket, "unsupported"},
		},
		{
			name: "contradicting duplicate pair",
			mutate: func(t *testing.T, raw []byte) []byte {
				vectors := ackDispositionMustRead(t, raw)
				dupe := vectors[0]
				dupe.Name = dupe.Name + "-again"
				dupe.Want = ackDispositionOtherWant(dupe.Want)
				return ackDispositionWrite(t, append(vectors, dupe)...)
			},
			// The failure has to name both of the vectors that contradict each other.
			wantPhrases: []string{"contradicting wants", firstName, firstName + "-again"},
		},
		{
			name: "unknown sent status",
			mutate: func(t *testing.T, raw []byte) []byte {
				vectors := ackDispositionMustRead(t, raw)
				vectors[0].Sent = "synchronising"
				return ackDispositionWrite(t, vectors...)
			},
			wantPhrases: []string{"synchronising"},
		},
		{
			name: "unknown want",
			mutate: func(t *testing.T, raw []byte) []byte {
				vectors := ackDispositionMustRead(t, raw)
				vectors[0].Want = "retry-immediately"
				return ackDispositionWrite(t, vectors...)
			},
			wantPhrases: []string{"retry-immediately"},
		},
		{
			name: "duplicate name",
			mutate: func(t *testing.T, raw []byte) []byte {
				vectors := ackDispositionMustRead(t, raw)
				vectors[1].Name = vectors[0].Name
				return ackDispositionWrite(t, vectors...)
			},
			wantPhrases: []string{"name is reused"},
		},
		{
			name: "empty name",
			mutate: func(t *testing.T, raw []byte) []byte {
				vectors := ackDispositionMustRead(t, raw)
				vectors[0].Name = "   "
				return ackDispositionWrite(t, vectors...)
			},
			wantPhrases: []string{"name is empty"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tree := ackDispositionTree(t, raw)
			if tc.mutate != nil {
				// Replicate the mutated table to every carrier so only the content rule can fire.
				ackDispositionOverwrite(t, tree, tc.mutate(t, raw))
			}
			if tc.driftCopy != "" {
				path := filepath.Join(tree, filepath.FromSlash(tc.driftCopy))
				b, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				// One trailing space: byte drift, still valid JSON.
				if err := os.WriteFile(path, append(b, ' '), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			failure := ackDispositionValidate(tree)
			if failure == nil {
				t.Fatalf("broken fixture state (%s) was accepted", tc.name)
			}
			for _, phrase := range tc.wantPhrases {
				if !strings.Contains(failure.Error(), phrase) {
					t.Fatalf("error for %s does not mention %q:\n%s", tc.name, phrase, failure)
				}
			}
		})
	}
}

// ackDispositionTree builds a scratch work tree carrying raw at all three carrier paths.
func ackDispositionTree(t *testing.T, raw []byte) string {
	t.Helper()
	root := t.TempDir()
	ackDispositionOverwrite(t, root, raw)
	return root
}

// ackDispositionOverwrite writes raw to every carrier path under root.
func ackDispositionOverwrite(t *testing.T, root string, raw []byte) {
	t.Helper()
	for _, rel := range ackDispositionCopies {
		path := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func ackDispositionMustRead(t *testing.T, raw []byte) []ackDispositionVector {
	t.Helper()
	vectors, err := ackDispositionReadTable(raw)
	if err != nil {
		t.Fatal(err)
	}
	return vectors
}

func ackDispositionWrite(t *testing.T, vectors ...ackDispositionVector) []byte {
	t.Helper()
	raw, err := json.MarshalIndent(vectors, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return append(raw, '\n')
}

// ackDispositionOtherWant returns any disposition but the one given.
func ackDispositionOtherWant(want string) string {
	for _, w := range ackDispositionWants {
		if w != want {
			return w
		}
	}
	return ackDispositionUnsupported
}

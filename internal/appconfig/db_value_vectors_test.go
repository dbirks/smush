package appconfig

import (
	"bytes"
	"encoding/json"
	"testing"
)

// dbValueVectorsPath and its host copies are the ADR-0037 "one value contract, every host"
// fixture: the preview fake and the @smush/testing fakes read the protocol copy, the Android core
// suite reads the one under clients/android/core/src/test/resources, the Apple suite the one under
// clients/apple/Packages/SmushCore/Tests/SmushCoreTests/Resources, and the Android instrumented port
// suite the one it ships to the device as an androidTest asset. The five suites only agree while all
// four files are the same bytes, which is what this test asserts; it mirrors
// TestSharedConfigSchemaVectorsCopiesAreIdentical above (and reuses its repoFile helper, which
// Fatals when a tracked copy is missing).
const (
	protoDbVectorsPath   = "protocol/fixtures/db-value-vectors.json"
	androidDbVectorsPath = "clients/android/core/src/test/resources/db-value-vectors.json"
	appleDbVectorsPath   = "clients/apple/Packages/SmushCore/Tests/SmushCoreTests/Resources/db-value-vectors.json"
	// The ADR-0037 device leg (rereview-39 RR39-001): DbValueVectorsPortInstrumentedTest runs this copy
	// through AppCollectionsSqlite on the emulator, so it has to be the same contract bytes too.
	androidPortDbVectorsPath = "clients/android/app/src/androidTest/assets/db-value-vectors.json"
)

// TestSharedDbValueVectorsCopiesAreIdentical keeps ADR-0037's cross-host claim honest: a regex edit
// in one host has to fail CI in the others, and that only holds while every host runs the same
// vector file. All four copies must exist (repoFile Fatals on a missing one) and be byte-identical.
func TestSharedDbValueVectorsCopiesAreIdentical(t *testing.T) {
	proto := repoFile(t, protoDbVectorsPath)
	android := repoFile(t, androidDbVectorsPath)
	apple := repoFile(t, appleDbVectorsPath)
	androidPort := repoFile(t, androidPortDbVectorsPath)
	if !bytes.Equal(proto, android) {
		t.Fatalf("%s and %s differ; re-copy the protocol file over the Android one", protoDbVectorsPath, androidDbVectorsPath)
	}
	if !bytes.Equal(proto, apple) {
		t.Fatalf("%s and %s differ; re-copy the protocol file over the Apple one", protoDbVectorsPath, appleDbVectorsPath)
	}
	if !bytes.Equal(proto, androidPort) {
		t.Fatalf("%s and %s differ; re-copy the protocol file over the Android instrumented port copy",
			protoDbVectorsPath, androidPortDbVectorsPath)
	}

	// The copies being identical is worth little if the file itself went vacuous: pin that it still
	// parses, still carries vectors for every ADR-0037 rule, and still covers the three db write
	// surfaces plus the declaration call.
	var doc struct {
		Note    string `json:"note"`
		Vectors []struct {
			ID     string `json:"id"`
			Rule   int    `json:"rule"`
			Op     string `json:"op"`
			Args   any    `json:"args"`
			Expect any    `json:"expect"`
		} `json:"vectors"`
	}
	if err := json.Unmarshal(proto, &doc); err != nil {
		t.Fatalf("%s is not the JSON shape the hosts parse: %v", protoDbVectorsPath, err)
	}
	if doc.Note == "" {
		t.Fatalf("%s lost the note that documents the expansion convention", protoDbVectorsPath)
	}
	byRule := map[int]int{}
	byOp := map[string]int{}
	seen := map[string]bool{}
	for _, v := range doc.Vectors {
		if v.ID == "" || v.Args == nil || v.Expect == nil {
			t.Fatalf("vector %+v is missing id/args/expect", v)
		}
		if seen[v.ID] {
			t.Fatalf("vector id %q appears twice; every verdict must be pinned once", v.ID)
		}
		seen[v.ID] = true
		if v.Rule < 1 || v.Rule > 6 {
			t.Fatalf("vector %q names rule %d, outside ADR-0037 rules 1-6", v.ID, v.Rule)
		}
		byRule[v.Rule]++
		byOp[v.Op]++
	}
	for rule := 1; rule <= 6; rule++ {
		if byRule[rule] == 0 {
			t.Fatalf("%s pins no vector for rule %d", protoDbVectorsPath, rule)
		}
	}
	for _, op := range []string{"insert", "update", "query", "createCollection"} {
		if byOp[op] == 0 {
			t.Fatalf("%s pins no %s vector", protoDbVectorsPath, op)
		}
	}
}

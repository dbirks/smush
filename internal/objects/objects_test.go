package objects

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/testutil"
)

func newStore(t *testing.T) (*Store, *sql.DB, *testutil.Clock) {
	t.Helper()
	db := testutil.DB(t)
	clk := testutil.NewClock()
	s, err := New(filepath.Join(t.TempDir(), "objects"), db, clk.Now)
	if err != nil {
		t.Fatal(err)
	}
	return s, db, clk
}

func wantCode(t *testing.T, err error, code string) {
	t.Helper()
	if err == nil {
		t.Fatalf("want %s error, got nil", code)
	}
	var p *httpx.Problem
	if !errors.As(err, &p) {
		t.Fatalf("want *httpx.Problem %s, got %T %v", code, err, err)
	}
	if p.Code != code {
		t.Fatalf("want code %s, got %s (%v)", code, p.Code, err)
	}
}

func content(t *testing.T, s *Store, hash string) []byte {
	t.Helper()
	rc, size, err := s.Open(context.Background(), hash)
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	b, err := io.ReadAll(rc)
	if err != nil {
		t.Fatal(err)
	}
	if int64(len(b)) != size {
		t.Fatalf("size=%d read=%d", size, len(b))
	}
	return b
}

func TestPutOpenRoundtrip(t *testing.T) {
	ctx := context.Background()
	s, db, _ := newStore(t)

	body := []byte("smush object payload\n")
	sum := sha256.Sum256(body)
	want := "sha256:" + hex.EncodeToString(sum[:])

	got, size, err := s.Put(ctx, bytes.NewReader(body), "text/plain")
	if err != nil {
		t.Fatal(err)
	}
	if got != want || size != int64(len(body)) {
		t.Fatalf("put=%s,%d want=%s,%d", got, size, want, len(body))
	}
	if !bytes.Equal(content(t, s, got), body) {
		t.Fatal("roundtrip mismatch")
	}
	// bucket layout: sha256/<first two hex>/<hex>
	path := s.Path(got)
	if want2 := filepath.Join(s.Dir(), "sha256", want[len("sha256:"):len("sha256:")+2], want[len("sha256:"):]); path != want2 {
		t.Fatalf("path=%s want=%s", path, want2)
	}
	mode, err := os.Stat(s.Dir())
	if err != nil {
		t.Fatal(err)
	}
	if mode.Mode().Perm() != 0o700 {
		t.Fatalf("dir mode=%v want 700", mode.Mode().Perm())
	}
	var (
		stored int64
		media  string
		refs   int64
	)
	if err := db.QueryRow(`SELECT size, media_type, refcount FROM objects WHERE hash = ?`, got).
		Scan(&stored, &media, &refs); err != nil {
		t.Fatal(err)
	}
	if stored != int64(len(body)) || media != "text/plain" || refs != 0 {
		t.Fatalf("row=%d %q refs=%d", stored, media, refs)
	}

	// ReadAll agrees, and QUOTA fires below the object size.
	b, err := s.ReadAll(ctx, got, 1024)
	if err != nil || !bytes.Equal(b, body) {
		t.Fatalf("readall=%q,%v", b, err)
	}
	if _, err := s.ReadAll(ctx, got, 4); err == nil {
		t.Fatal("want QUOTA for undersized ReadAll")
	} else {
		wantCode(t, err, httpx.CodeQuota)
	}
	if err := s.Verify(ctx, got); err != nil {
		t.Fatalf("verify: %v", err)
	}
}

func TestPutEmptyDefaultsMediaType(t *testing.T) {
	ctx := context.Background()
	s, db, _ := newStore(t)
	hash, err := s.PutBytes(ctx, []byte(""), "")
	if err != nil {
		t.Fatal(err)
	}
	if hash != Hash(nil) {
		t.Fatalf("hash=%s want %s", hash, Hash(nil))
	}
	var media string
	if err := db.QueryRow(`SELECT media_type FROM objects WHERE hash = ?`, hash).Scan(&media); err != nil {
		t.Fatal(err)
	}
	if media != "application/octet-stream" {
		t.Fatalf("media=%q", media)
	}
}

func TestPutIdempotent(t *testing.T) {
	ctx := context.Background()
	s, db, clk := newStore(t)

	body := []byte("repeat me")
	h1, _, err := s.Put(ctx, bytes.NewReader(body), "text/plain")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Ref(ctx, nil, h1); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(s.Path(h1))
	if err != nil {
		t.Fatal(err)
	}
	clk.Advance(time.Hour)

	h2, size, err := s.Put(ctx, bytes.NewReader(body), "text/plain")
	if err != nil {
		t.Fatal(err)
	}
	if h2 != h1 || size != int64(len(body)) {
		t.Fatalf("second put=%s,%d want %s,%d", h2, size, h1, len(body))
	}
	after, err := os.Stat(s.Path(h1))
	if err != nil {
		t.Fatal(err)
	}
	if !before.ModTime().Equal(after.ModTime()) {
		t.Fatalf("existing object was rewritten: %v -> %v", before.ModTime(), after.ModTime())
	}
	// no duplicate row, refcount untouched by the re-Put
	var n, refs int
	if err := db.QueryRow(`SELECT count(*), max(refcount) FROM objects WHERE hash = ?`, h1).Scan(&n, &refs); err != nil {
		t.Fatal(err)
	}
	if n != 1 || refs != 1 {
		t.Fatalf("rows=%d refs=%d want 1/1", n, refs)
	}
}

func TestPutSizeLimit(t *testing.T) {
	ctx := context.Background()
	s, db, _ := newStore(t)
	s.MaxObjectBytes = 16

	over := io.MultiReader(bytes.NewReader(bytes.Repeat([]byte("x"), 20)), strings.NewReader(""))
	_, _, err := s.Put(ctx, over, "text/plain")
	wantCode(t, err, httpx.CodeQuota)

	entries, err := os.ReadDir(filepath.Join(s.Dir(), "tmp"))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("oversized temp file left behind: %v", entries)
	}
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM objects`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("rows=%d err=%v want 0", n, err)
	}

	// exactly at the limit still works
	if _, size, err := s.Put(ctx, bytes.NewReader(bytes.Repeat([]byte("y"), 16)), "text/plain"); err != nil || size != 16 {
		t.Fatalf("at-limit put=%d,%v", size, err)
	}
}

func TestHashFormatRejected(t *testing.T) {
	ctx := context.Background()
	s, _, _ := newStore(t)
	bad := []string{"", "sha256:", "sha256:zzzz", "sha256:" + strings.Repeat("a", 63),
		"sha256:" + strings.Repeat("A", 64), "md5:" + strings.Repeat("a", 32), "sha512:" + strings.Repeat("a", 128)}
	for _, h := range bad {
		if _, _, err := s.Open(ctx, h); err == nil {
			t.Fatalf("Open(%q) accepted", h)
		} else {
			wantCode(t, err, httpx.CodeInvalidArgument)
		}
		if _, err := s.ReadAll(ctx, h, 10); err == nil {
			t.Fatalf("ReadAll(%q) accepted", h)
		} else {
			wantCode(t, err, httpx.CodeInvalidArgument)
		}
		if err := s.Verify(ctx, h); err == nil {
			t.Fatalf("Verify(%q) accepted", h)
		} else {
			wantCode(t, err, httpx.CodeInvalidArgument)
		}
		if err := s.Ref(ctx, nil, h); err == nil {
			t.Fatalf("Ref(%q) accepted", h)
		} else {
			wantCode(t, err, httpx.CodeInvalidArgument)
		}
		if err := s.Unref(ctx, nil, h); err == nil {
			t.Fatalf("Unref(%q) accepted", h)
		} else {
			wantCode(t, err, httpx.CodeInvalidArgument)
		}
	}
}

func TestOpenNotFound(t *testing.T) {
	ctx := context.Background()
	s, _, _ := newStore(t)
	missing := "sha256:" + strings.Repeat("f", 64)
	if _, _, err := s.Open(ctx, missing); err != nil {
		wantCode(t, err, httpx.CodeNotFound)
	} else {
		t.Fatal("want NOT_FOUND")
	}
	if err := s.Verify(ctx, missing); err != nil {
		wantCode(t, err, httpx.CodeNotFound)
	} else {
		t.Fatal("want NOT_FOUND from Verify")
	}
	if err := s.Ref(ctx, nil, missing); err != nil {
		wantCode(t, err, httpx.CodeNotFound)
	} else {
		t.Fatal("want NOT_FOUND from Ref of unknown object")
	}
}

func TestVerifyDetectsCorruption(t *testing.T) {
	ctx := context.Background()
	s, _, _ := newStore(t)
	hash, err := s.PutBytes(ctx, []byte("original bytes"), "text/plain")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.Path(hash), []byte("tampered bytes!"), 0o600); err != nil {
		t.Fatal(err)
	}
	err = s.Verify(ctx, hash)
	if err == nil {
		t.Fatal("want corruption error")
	}
	wantCode(t, err, httpx.CodeInternal)
	if !strings.Contains(err.Error(), "verification") {
		t.Fatalf("unexpected message: %v", err)
	}
}

func TestRefUnrefInTx(t *testing.T) {
	ctx := context.Background()
	s, db, _ := newStore(t)
	hash, err := s.PutBytes(ctx, []byte("referenced"), "text/plain")
	if err != nil {
		t.Fatal(err)
	}

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Ref(ctx, tx, hash); err != nil {
		t.Fatal(err)
	}
	if n, err := s.Refcount(ctx, hash); err != nil || n != 0 {
		t.Fatalf("uncommitted refcount=%d,%v want 0", n, err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if n, err := s.Refcount(ctx, hash); err != nil || n != 0 {
		t.Fatalf("after rollback refcount=%d,%v want 0", n, err)
	}

	for i := 0; i < 3; i++ {
		if err := s.Ref(ctx, nil, hash); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 5; i++ {
		if err := s.Unref(ctx, nil, hash); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := s.Refcount(ctx, hash); err != nil || n != 0 {
		t.Fatalf("refcount=%d,%v want 0 (never below zero)", n, err)
	}
	var lastRef sql.NullString
	if err := db.QueryRow(`SELECT last_ref_at FROM objects WHERE hash = ?`, hash).Scan(&lastRef); err != nil {
		t.Fatal(err)
	}
	if !lastRef.Valid || lastRef.String == "" {
		t.Fatal("Ref did not stamp last_ref_at")
	}
}

func TestConcurrentPutSameContent(t *testing.T) {
	ctx := context.Background()
	s, db, _ := newStore(t)
	body := bytes.Repeat([]byte("concurrent"), 5000) // > one write buffer
	want := Hash(body)

	const writers = 10
	var wg sync.WaitGroup
	errs := make(chan error, writers*2)
	for i := 0; i < writers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for j := 0; j < 2; j++ {
				hash, size, err := s.Put(ctx, bytes.NewReader(body), "application/octet-stream")
				if err != nil {
					errs <- fmt.Errorf("writer %d: %w", i, err)
					return
				}
				if hash != want || size != int64(len(body)) {
					errs <- fmt.Errorf("writer %d: got %s/%d want %s/%d", i, hash, size, want, len(body))
					return
				}
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}

	if !bytes.Equal(content(t, s, want), body) {
		t.Fatal("published content is not the full body")
	}
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM objects WHERE hash = ?`, want).Scan(&n); err != nil || n != 1 {
		t.Fatalf("rows=%d err=%v want 1", n, err)
	}
	entries, err := os.ReadDir(filepath.Join(s.Dir(), "tmp"))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("temp files left: %v", entries)
	}
}

func TestNewRejectsBadArgs(t *testing.T) {
	db := testutil.DB(t)
	if _, err := New("", db, nil); err == nil {
		t.Fatal("want error for empty dir")
	}
	dir := filepath.Join(t.TempDir(), "objects")
	s, err := New(dir, db, nil)
	if err != nil {
		t.Fatal(err)
	}
	if s.Dir() != dir {
		t.Fatalf("dir=%s", s.Dir())
	}
	// nil clock falls back to wall time and Put still works
	if _, err := s.PutBytes(context.Background(), []byte("x"), "text/plain"); err != nil {
		t.Fatal(err)
	}
	if _, err := New(dir, nil, nil); err == nil {
		t.Fatal("want error for nil db")
	}
}

package testutil

import "testing"

func TestDB(t *testing.T) {
	db := DB(t)
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type='table'`).Scan(&n); err != nil || n < 20 {
		t.Fatalf("tables=%d err=%v", n, err)
	}
}

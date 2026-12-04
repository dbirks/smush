package wasm

import "time"

// SetWallTimeForTest overrides the wall budget past the BE-02 hard maximum that New clamps to.
// It exists only in test builds (export_test.go), for tests whose subject is another limit and that
// must not be decided by the clock on a slow -race runner (TestMemBombContained).
func SetWallTimeForTest(d *Driver, w time.Duration) { d.limits.WallTime = w }

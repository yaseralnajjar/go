// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package noder

import "testing"

func TestSummaryQueue(t *testing.T) {
	var q summaryQueue
	var seen string
	q.depth++
	q.depth++
	q.check(func() { seen += "a"; q.check(func() { seen += "b" }) })
	q.finishType()
	q.check(func() { seen += "c" })
	if seen != "" {
		t.Fatalf("premature validation %q", seen)
	}
	q.finishType()
	q.check(func() { seen += "d" })
	if seen != "abcd" || len(q.pending) != 0 {
		t.Fatalf("validation order %q, pending %d", seen, len(q.pending))
	}
}

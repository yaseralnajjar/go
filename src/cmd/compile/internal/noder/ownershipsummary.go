// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package noder

// Decoding one underlying type can recursively discover another named
// type whose methods refer back to the unfinished declaration. Checking
// a summary may need field offsets, pointer data and the method set.
// Validate the whole group once all underlying types and methods are
// available, before any caller can consume a summary.
var summaryReads summaryQueue

type summaryQueue struct {
	depth   int
	pending []func()
}

func (q *summaryQueue) check(validate func()) {
	if q.depth == 0 {
		validate()
		return
	}
	q.pending = append(q.pending, validate)
}

func (q *summaryQueue) finishType() {
	q.depth--
	if q.depth != 0 {
		return
	}
	checks := q.pending
	q.pending = nil
	for _, validate := range checks {
		validate()
	}
}

// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build tcpqueued

package frame

type Stats struct {
	Processed *[4]int
	Finished  *int
	Next      *Stats
}

type Service struct{ Reads, Writes *Stats }

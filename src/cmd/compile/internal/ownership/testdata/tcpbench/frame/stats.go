// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build tcpqueued

package frame

type Stats struct {
	Processed []int
	Finished  *int
	Next      *Stats
}

type Service struct{ Reads, Writes *Stats }

// Both sets of workers contribute to the same storage. Follow the
// reader link again after rotation to recover the previous counters.
func (s *Service) PreviousCounts() []int {
	previous := s.Reads.Next
	return previous.Counts()
}

func (s *Stats) Counts() []int { return s.Processed }

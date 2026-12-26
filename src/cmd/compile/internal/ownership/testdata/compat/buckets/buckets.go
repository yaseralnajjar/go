// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package buckets

type Count struct {
	Bytes  int
	Digest uint64
}

type Pair struct {
	Left, Right Count
}

//go:noinline
func Left(p *Pair) *Count { return &p.Left }

//go:noinline
func Right(p *Pair) *Count { return &p.Right }

//go:noinline
func Total(p *Pair) *int { return &p.Right.Bytes }

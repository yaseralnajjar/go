// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
	"encoding/binary"
	"errors"
	"maps"
	"slices"
	"strings"
)

// A writer has one row per mutable pointer-key map. Its sorted indices
// identify the pointer arguments the table may retain. An empty row
// permits deletion, clear and insertion of nil. A reader has no row.
func validKeySummary(sig *types.Type, fact *ir.OwnershipSummary) bool {
	rows := fact.RetainedKeys
	for i, p := range sig.Params() {
		keys, writer := rows[i]
		if !identityMap(p.Type) {
			if writer {
				return false
			}
			continue
		}
		if sig.Recv() != nil || !borrowFormal(p) || writer == readsParam(fact.ReadOnly, i) {
			return false
		}
		last := -1
		for _, j := range keys {
			if j <= last || j >= sig.NumParams() {
				return false
			}
			key := sig.Param(j)
			if !borrowFormal(key) || !types.IdenticalStrict(p.Type.Key(), key.Type) {
				return false
			}
			last = j
		}
	}
	for i := range rows {
		if i < 0 || i >= sig.NumParams() {
			return false
		}
	}
	return true
}

// Ordinary summaries have no extension. A nonempty extension starts
// with a row count, followed by strictly increasing map and key indices.
func appendKeySummary(buf []byte, rows map[int][]int) []byte {
	if len(rows) == 0 {
		return buf
	}
	buf = binary.AppendUvarint(buf, uint64(len(rows)))
	for _, i := range slices.Sorted(maps.Keys(rows)) {
		buf = binary.AppendUvarint(buf, uint64(i))
		buf = binary.AppendUvarint(buf, uint64(len(rows[i])))
		for _, j := range rows[i] {
			buf = binary.AppendUvarint(buf, uint64(j))
		}
	}
	return buf
}

func readKeySummary(r *strings.Reader, arity int) (map[int][]int, error) {
	if r.Len() == 0 {
		return nil, nil
	}
	count, ok := summaryUint(r)
	if !ok || count == 0 || count > uint64(arity) || count > uint64(r.Len()/2) {
		return nil, errors.New("invalid pointer-key map count")
	}
	rows := make(map[int][]int)
	last := -1
	for range count {
		m, ok := summaryUint(r)
		if !ok || m >= uint64(arity) || int(m) <= last {
			return nil, errors.New("invalid pointer-key map index")
		}
		last = int(m)
		n, ok := summaryUint(r)
		if !ok || n >= uint64(arity) || n > uint64(r.Len()) {
			return nil, errors.New("invalid retained key count")
		}
		var keys []int
		for range n {
			j, ok := summaryUint(r)
			if !ok || j >= uint64(arity) || j == m || len(keys) > 0 && int(j) <= keys[len(keys)-1] {
				return nil, errors.New("invalid retained key index")
			}
			keys = append(keys, int(j))
		}
		rows[last] = keys
	}
	if r.Len() != 0 {
		return nil, errors.New("trailing pointer-key map effects")
	}
	return rows, nil
}

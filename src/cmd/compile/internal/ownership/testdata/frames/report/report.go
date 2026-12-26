// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package report

type Progress struct {
	Total int
	Last  int
	Err   error
}

func (p *Progress) Record(n int, err error) {
	p.Total += n
	p.Last, p.Err = n, err
}

// Checksum copies the selected byte range before computing a byte sum.
// The caller catches reversed ranges and continues with the next slot.
func Checksum(low, high int, data []byte) int {
	if low < 0 || high > len(data) {
		return -1
	}
	part := data[low:high]
	payload := make([]byte, len(part))
	copy(payload, part)
	sum := 0
	for _, c := range payload {
		sum += int(c)
	}
	return sum
}

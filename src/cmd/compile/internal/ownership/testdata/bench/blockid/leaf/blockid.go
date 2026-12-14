// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package leaf

import "errors"

type ID [16]byte

// Parse accepts a fixed-width ASCII label and folds it to lowercase.
func Parse(s string) (ID, error) {
	var id ID
	if len(s) != len(id) {
		return id, errors.New("length")
	}
	for i := range id {
		c := s[i]
		if 'A' <= c && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c < 'a' || c > 'z' {
			return ID{}, errors.New("character")
		}
		id[i] = c
	}
	return id, nil
}

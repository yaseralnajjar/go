// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build !goownership.claims

package live

const counting = false

// ownlive returns 0, since ordinary Go does not count objects.
func ownlive() (objects, bytes int64) { return 0, 0 }

func ownkept() (objects, bytes int64) { return 0, 0 }

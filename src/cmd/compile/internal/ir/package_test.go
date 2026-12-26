// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ir

import "testing"

func TestPackageOwnership(t *testing.T) {
	if NewPackage(false).PackageOwnership != nil {
		t.Fatal("ordinary compilation allocated ownership state")
	}
	a, b := NewPackage(true), NewPackage(true)
	if a.PackageOwnership == nil || b.PackageOwnership == nil {
		t.Fatal("missing ownership state")
	}
	if a.PackageOwnership == b.PackageOwnership {
		t.Fatal("distinct packages share ownership state")
	}
}

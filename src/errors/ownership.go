// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership.std

package errors

// Is reports whether err matches target. The ownership compiler permits
// nil, comparable messages and system errors. It checks both arguments
// and includes the target-specific Errno matches at the call site.
func Is(err, target error) bool {
	return err == target
}

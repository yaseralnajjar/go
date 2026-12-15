// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership.std

package errors

// Is reports whether err matches target. The ownership compiler permits
// only nil and comparable, unwrapped messages without a custom Is method.
// It checks both arguments and lowers this comparison at the call site.
func Is(err, target error) bool {
	return err == target
}

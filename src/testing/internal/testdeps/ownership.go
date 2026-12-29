// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership.std

// Package testdeps provides process operations for the generated test main.
package testdeps

// HasArgs reports whether a standalone test executable received arguments.
//
//go:noescape
func HasArgs() bool

// Fail requests exit status 1 after normal runtime teardown.
//
//go:noescape
func Fail()

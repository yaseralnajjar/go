// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership.std

// Package testing supports sequential tests run by go test -ownership.
package testing

// T records the outcome of one test.
type T struct {
	failed bool
}

// Fail marks the test as failed but continues execution.
func (t *T) Fail() { t.failed = true }

// Failed reports whether the test has failed.
func (t *T) Failed() bool { return t.failed }

// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build !goownership.nogc

package pprof

// nogc reports whether the runtime is built without a garbage collector.
const nogc = false

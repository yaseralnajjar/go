// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership.std

// Package ownership provides compile-time obligations for the checked
// standard library.
package ownership

// Unsupported marks a path that specialization must eliminate. Use
// panic(Unsupported("reason")) in the default case of a type switch.
// The compiler reports the reason if any such branch remains. There is
// no runtime implementation of this operation.
type Unsupported string

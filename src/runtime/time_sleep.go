// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build !goownership.std

package runtime

import _ "unsafe" // for go:linkname

// Checked programs use a separate scheduler. Keep their time.Sleep
// symbol independent of the ordinary runtime timer implementation.
//
//go:linkname timeSleep time.Sleep

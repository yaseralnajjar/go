// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership.std || goownership

// Package stringslite supplies the internal/stringslite operations for
// checked callers. Outside the runtime there is no bootstrap dependency
// cycle, so the full strings implementation can be shared directly.
package stringslite

import "strings"

func HasPrefix(s, prefix string) bool                        { return strings.HasPrefix(s, prefix) }
func HasSuffix(s, suffix string) bool                        { return strings.HasSuffix(s, suffix) }
func IndexByte(s string, c byte) int                         { return strings.IndexByte(s, c) }
func Index(s, substr string) int                             { return strings.Index(s, substr) }
func Cut(s, sep string) (before, after string, found bool)   { return strings.Cut(s, sep) }
func CutPrefix(s, prefix string) (after string, found bool)  { return strings.CutPrefix(s, prefix) }
func CutSuffix(s, suffix string) (before string, found bool) { return strings.CutSuffix(s, suffix) }
func TrimPrefix(s, prefix string) string                     { return strings.TrimPrefix(s, prefix) }
func TrimSuffix(s, suffix string) string                     { return strings.TrimSuffix(s, suffix) }
func Clone(s string) string                                  { return strings.Clone(s) }

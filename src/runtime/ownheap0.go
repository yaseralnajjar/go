// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// The tag goownership.heap without goownership.nogc selects neither this file nor
// ownheap.go, so that the runtime does not compile. A collector would not find
// the pointers in objects from ownalloc.

//go:build !goownership.heap

package runtime

import "unsafe"

// ownheap is false in a runtime in which mallocgc has a heap of its own.
const ownheap = false

type ownCounts struct{}
type ownWait struct{}
type ownG struct{}

// Because ownheap is false, none of these functions should be called. They have
// no body for the same reasons as those in nogc0.go.

func isown(s *mspan) bool
func ownmalloc(size uintptr, typ *_type) unsafe.Pointer
func ownnewstruct(typ *_type) unsafe.Pointer
func ownrelease(p unsafe.Pointer)
func ownkeep(p unsafe.Pointer)
func ownkeepall()
func ownclearkept(s *mspan, i uintptr)
func owncount(c *ownCounts, class uint8, alloc bool)
func ownflushcounts(c *ownCounts, class uint8)
func ownflushallcounts()
func owncountlarge(size uintptr, alloc bool)
func owncountrecord(n int64)
func owncountspan(n int64)
func ownendproc()
func ownchanmem(mem uintptr) uintptr
func ownmarkchan(c *hchan)
func ownnewtimer() *timeTimer
func ownretiretimer(t *timer)
func ownretirewait(id int32)
func ownreclaimall() bool
func owntrimtimers()
func ownlockchan(sg *sudog, lastc *hchan) *hchan
func ownselectdone(lockorder []uint16, nsends int) (casi int, success bool, releasetime int64, elemsize uintptr)
func ownsudoghi(sg *sudog, stk stack) uintptr
func ownchanof(sg *sudog) *hchan
func ownunlink(sg *sudog)
func owndropselects(q *waitq)
func ownnotifylock(notify *uint32) *mutex

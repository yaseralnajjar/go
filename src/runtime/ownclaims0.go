// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// The tag goownership.claims has no effect without the other two. Claims are on
// objects from ownalloc.

//go:build !goownership.nogc || !goownership.heap || !goownership.claims

package runtime

import "unsafe"

// ownclaims is false in a runtime in which each object has at most one owner.
const ownclaims = false

// These are only here so that the code under ownclaims compiles.
const (
	ownPermanent = 0
	ownDead      = 0
	ownFree      = 0
)

type ownOlds struct{}
type ownOldChunk struct{}
type ownPanic struct{}
type ownP struct{}

// Because ownclaims is false, none of these functions should be called. They have
// no body for the same reasons as those in nogc0.go. None can be a method, since the
// linker keeps the methods of a type that a program uses by reflection.

func ownspanobjects(elemsize, nbytes uintptr) uintptr
func owninitclaims(s *mspan)
func ownfreeclaims(s *mspan)
func ownusepages(p, npages uintptr, used bool)
func ownword(s *mspan, i uintptr) *uintptr
func ownpointers(s *mspan, i uintptr) typePointers
func ownnewobject(p unsafe.Pointer, size uintptr, typ *_type)
func ownretain(p unsafe.Pointer)
func ownclaimed(p unsafe.Pointer) unsafe.Pointer
func ownendframe(f Frame)
func owncaller(pcs []uintptr) (pc uintptr, file string, line int)
func ownstore(slot *unsafe.Pointer, p unsafe.Pointer)
func ownbulk(dst, src, size uintptr, typ *_type)
func ownbulksrc(dst, src, size uintptr, typ *_type)
func owngiveup(p, lo, hi uintptr)
func owndrain()
func ownstop()
func ownpreempt(gp *g)
func ownabandon(gp *g)
func ownsetproc(newg *g, fn *funcval)
func ownstartdefer(p *_panic, fn func())
func ownenddefer(p *_panic)
func ownendpanic(p *_panic)
func ownpanictext(err any, text string)
func ownunwind(gp *g, pc, sp, to uintptr)
func ownadjustframe(frame *stkframe, adjinfo *adjustinfo)
func ownadjustreturns(gp *g, adjinfo *adjustinfo)
func ownendcoro()
func ownreleasechan(c *hchan)
func ownretaincleanup(c cleanupFn)
func ownreleasecleanup(c cleanupFn)
func ownwatch(p unsafe.Pointer)
func ownstrong(u unsafe.Pointer) unsafe.Pointer
func ownleave(p unsafe.Pointer)
func ownjoinbag(p unsafe.Pointer)
func ownshift(typ *_type, dst, src, size uintptr) bool
func ownpin(p *pinner, ptr unsafe.Pointer)
func ownunpin(p *pinner)
func ownreleasetimerarg(t *timer)
func ownnewfunctimer() *timeTimer
func ownjointimer(t *timeTimer, arg any)
func ownhasclaim(t *timer) bool
func owngrowtimers(ts *timers)
func ownswapptr(slot *unsafe.Pointer, new unsafe.Pointer, result bool) unsafe.Pointer
func owncasptr(slot *unsafe.Pointer, old, new unsafe.Pointer) bool
func ownpublisholds(o *ownOlds)
func owntakeolds() *ownOldChunk
func ownfreeolds(list *ownOldChunk)
func ownoldswait(now int64) int64
func ownstartreclaimer()
func ownwakereclaimer()

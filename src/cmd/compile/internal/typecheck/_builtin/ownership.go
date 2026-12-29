// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Run go generate in cmd/compile/internal/typecheck after editing.

//go:build ignore

package runtime

import "unsafe"

// Freestanding ownership runtime (linux/amd64).
func ownershipAlloc(size uintptr) *any
func ownershipFree(ptr *any, size uintptr)
func ownershipPointerMapValue(m *any, id uint64) *any
func ownershipIntPointerMapLoad(m *any, key uint64) *any
func ownershipIntPointerMapStore(m *any, key uint64, p *any, size uintptr)
func ownershipIntPointerMapDelete(m *any, key uint64, size uintptr)
func ownershipIntPointerMapClear(m *any, size uintptr)
func ownershipStringPointerMapLoad(m *any, key string) *any
func ownershipStringPointerMapStore(m *any, key string, p *any, literal bool, size uintptr)
func ownershipStringPointerMapDelete(m *any, key string, size uintptr)
func ownershipStringPointerMapClear(m *any, size uintptr)
func ownershipIntMapLoad(m *any, key uint64) (uint64, bool)
func ownershipIntMapNext(m *any, cursor uintptr) (uintptr, uint64, uint64)
func ownershipIntMapStore(m *any, key, value uint64)
func ownershipIntMapDelete(m *any, key uint64)
func ownershipIntMapClear(m *any)
func ownershipIntMapCopy(dst, src *any)
func ownershipStringMapLoad(m *any, key string) (uint64, bool)
func ownershipStringMapNext(m *any, cursor uintptr) (uintptr, string, uint64)
func ownershipStringMapAdd(m *any, key string, delta uint64, literal bool)
func ownershipStringMapStore(m *any, key string, value uint64, literal bool)
func ownershipStringMapDelete(m *any, key string)
func ownershipStringMapClear(m *any)
func ownershipRunInits()
func ownershipStackCheck()
func ownershipConcat(parts []string) string
func ownershipBytesString(b []byte) string
func ownershipFreeString(s string)
func ownershipPrintLock()
func ownershipPrintUnlock()
func ownershipWrite(s string)
func ownershipWriteln(s string)
func ownershipWriteInt(v uint64, signed, newline bool)
func ownershipWriteBool(v, newline bool)
func ownershipTestArgs() bool
func ownershipTestFail()
func ownershipFatal()
func ownershipSharedChan(index, count, capacity, elemBytes uintptr) unsafe.Pointer
func ownershipRegister(channel unsafe.Pointer, index int, sending bool, value uint64, payload unsafe.Pointer)
func ownershipAwait() (int, bool)
func ownershipChoose(ready uint64) int
func ownershipChanReady(channel unsafe.Pointer, sending bool) bool
func ownershipChanInfo(channel unsafe.Pointer, capacity bool) int
func ownershipWorkerID() int
func ownershipCycleStacks(active bool)
func ownershipSpawn(compute bool, entry, mask int)
func ownershipClose(c unsafe.Pointer, pointer bool)
func ownershipDrainPointer(c unsafe.Pointer) (*any, bool)
func ownershipReceive(c unsafe.Pointer) (uint64, bool, bool)
func ownershipExchange(c unsafe.Pointer, value uint64, sending bool) (uint64, bool)
func ownershipWorkerExchange(c unsafe.Pointer, value uint64, sending bool) (uint64, bool)
func ownershipExchangePointer(channel unsafe.Pointer, value *any, sending bool) (*any, bool)
func ownershipWorkerExchangePointer(channel unsafe.Pointer, value *any, sending bool) (*any, bool)
func ownershipFloat32Bits(x float32) uint64
func ownershipFloat64Bits(x float64) uint64
func ownershipFloat32Value(bits uint64) float32
func ownershipFloat64Value(bits uint64) float64
func ownershipReplacePointer(dst []any, i int, value any, size uintptr)
func ownershipDropPointers(dst []any, size uintptr)
func ownershipDropRows(dst []any, width uintptr)
func ownershipAppendSlice(dst []any, src *any, n int, width uintptr, storage *any) []any
func ownershipMakeSlice(length, capacity int, width uintptr) []any
func ownershipCloneSlice(s []any, width uintptr, nilBase bool) []any
func ownershipErrnoText(n int, table string) string
func ownershipOpenFD(dirfd int, path string, flags int, mode uint32, errors string) (int, string, string)
func ownershipCloseFD(fd int, errors string) (string, string)
func ownershipPreadFD(fd int, p []any, offset int64, errors string) (int, string, string)
func ownershipPwriteFD(fd int, p []any, offset int64, errors string) (int, string, string)
func ownershipRecvFD(fd int, p []any, errors string) (int, string, string)
func ownershipSendFD(fd int, p []any, errors string) (int, string, string)
func ownershipReadFD(fd int, p []any, errors string) (int, string, string)
func ownershipWriteFD(fd int, p []any, errors string) (int, string, string)
func ownershipMutexLock(state *uint32)
func ownershipMutexUnlock(state *uint32)
func ownershipRWMutexLock(state *uint32, try bool) bool
func ownershipRWMutexRLock(state *uint32, try bool) bool
func ownershipRWMutexUnlock(state *uint32)
func ownershipRWMutexRUnlock(state *uint32)
func ownershipCompute() bool
func ownershipYield() bool
func ownershipQuantum() bool
func ownershipDelay(ns int64, deadline uint64)
func ownershipSleep(ns int64, deadline uint64) bool
func ownershipSpawnChild(tag, ordinal, count int, first, second uint64, terminal bool, tail []uint64) bool
func ownershipChildArg(i, count int) uint64
func ownershipTakeString(b []byte, storage *any) string
func ownershipTakePointer(src []any) any
func ownershipSwapPointers(dst []any, i, j int)
func ownershipStoreString(dst []string, i int, s string)
func ownershipFreeList(a []string)

func ownershipIntPointerMapPin(m *any, key uint64, size uintptr) *any
func ownershipStringPointerMapPin(m *any, key string, size uintptr) *any
func ownershipGrowSlice(old *any, newLen, oldCap, num int, width uintptr, storage *any, pointers bool, bufferLimit int) []any
func ownershipMoveSlice(s []any, from, to *any, width uintptr) []any
func ownershipReturnSlice(s []any, storage *any, width uintptr) []any
func ownershipSendSlice(channel unsafe.Pointer, s []any, storage *any, width uintptr) bool
func ownershipReceiveSlice(channel unsafe.Pointer, storage *any, width uintptr, cancelled, received *bool) []any
func ownershipOfferSlice(channel unsafe.Pointer, s []any, storage *any, width uintptr) unsafe.Pointer
func ownershipRunesString(r []int32) string
func ownershipFstatFD(fd int, stat *any, errors string) (string, string)
func ownershipDupFD(oldfd int, errors string) (int, string, string)
func ownershipDup2FD(oldfd, newfd int, errors string) (string, string)
func ownershipDup3FD(oldfd, newfd, flags int, errors string) (string, string)
func ownershipSocketFD(domain, typ, proto int, errors string) (int, string, string)
func ownershipSocketpairFD(domain, typ, proto int, errors string) ([2]int, string, string)
func ownershipFcntlFD(fd, cmd, arg int, errors string) (int, string, string)
func ownershipRecvfromFD(fd int, p []any, flags int, errors string) (int, uint32, [112]byte, string, string)
func ownershipAccept4FD(fd, flags int, errors string) (int, uint32, [112]byte, string, string)
func ownershipGetsocknameFD(fd int, errors string) ([112]byte, string, string)
func ownershipGetpeernameFD(fd int, errors string) ([112]byte, string, string)
func ownershipListenFD(fd, backlog int, errors string) (string, string)
func ownershipShutdownFD(fd, how int, errors string) (string, string)
func ownershipGetsockoptIntFD(fd, level, opt int, errors string) (int, string, string)
func ownershipSetsockoptIntFD(fd, level, opt, value int, errors string) (string, string)

func ownershipEpollCreate1FD(flag int, errors string) (int, string, string)
func ownershipEpollCtlFD(epfd, op, fd int, event *any, errors string) (string, string)
func ownershipEpollWaitFD(epfd int, events []any, msec int, errors string) (int, string, string)
func ownershipSelectFD(nfd int, r, w, e, timeout *any, errors string) (int, string, string)
func ownershipSetsockoptTimevalFD(fd, level, opt int, tv *any, errors string) (string, string)
func ownershipBindInet4FD(fd int, addr *any, errors string) (string, string)
func ownershipConnectInet4FD(fd int, addr *any, errors string) (string, string)
func ownershipBindInet6FD(fd int, addr *any, errors string) (string, string)
func ownershipConnectInet6FD(fd int, addr *any, errors string) (string, string)
func ownershipDeadline(ns int64) uint64
func ownershipPipe2FD(flags int, errors string) ([2]int, string, string)
func ownershipSeekFD(fd int, off int64, whence int, errors string) (int64, string, string)
func ownershipFtruncateFD(fd int, length int64, errors string) (string, string)
func ownershipFallocateFD(fd int, mode uint32, off, length int64, errors string) (string, string)
func ownershipFsyncFD(fd int, errors string) (string, string)
func ownershipFdatasyncFD(fd int, errors string) (string, string)
func ownershipSyncFileRangeFD(fd int, off, length int64, flags int, errors string) (string, string)
func ownershipSendfileFD(outfd, infd int, offset *any, count int, errors string) (int, string, string)
func ownershipSpliceFD(rfd int, roff *any, wfd int, woff *any, length, flags int, errors string) (int64, string, string)
func ownershipTeeFD(rfd, wfd, length, flags int, errors string) (int64, string, string)
func ownershipJoinChildren(channel unsafe.Pointer) bool
func ownershipReadTime() (int64, int64, int64)
func ownershipNow() uint64
func ownershipChildLoop(first, last int)
func ownershipTimerClaim(signal unsafe.Pointer, outcome int) bool
func ownershipTimerWait(signal unsafe.Pointer, deadline uint64) bool
func ownershipSignalLink(parent, child unsafe.Pointer)
func ownershipSignalDeadline(signal unsafe.Pointer, tick uint64, inherited bool, expiry int) uint64
func ownershipSignalCause(signal unsafe.Pointer) int
func ownershipChildCause(signal unsafe.Pointer, deadline uint64, outcome int) int

func ownershipSysGetpid() int
func ownershipSysGetppid() int
func ownershipSysGettid() int
func ownershipSysGetuid() int
func ownershipSysGeteuid() int
func ownershipSysGetgid() int
func ownershipSysGetegid() int
func ownershipGetpgidFD(pid int, table string) (int, string, string)
func ownershipGetpriorityFD(which, who int, table string) (int, string, string)
func ownershipSetrlimitFD(resource int, rlim *any, table string) (string, string)
func ownershipGetrlimitFD(resource int, rlim *any, table string) (string, string)
func ownershipGetrusageFD(who int, rusage *any, table string) (string, string)
func ownershipSysinfoFD(info *any, table string) (string, string)
func ownershipUnameFD(buf *any, table string) (string, string)

func ownershipLocalCause(deadline uint64, outcome int) int

func ownershipStandardPollable(fd int) bool
func ownershipSigpipe()
func ownershipPollTicket() uint64
func ownershipPollWait(fd, mode int, ns int64, ticket uint64) int
func ownershipPollNotify(fd, mode int)

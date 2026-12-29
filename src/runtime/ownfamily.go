// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership.nogc && goownership.heap && goownership.claims

// Families: objects that refer to each other in cycles.
//
// Counts alone never free a cycle. So the compiler tells the runtime about types whose
// objects belong to another one, such as an element that has a pointer to its list. The
// fields that say this are the paths of an object. An object with a path that refers to
// x is in the family of x. If x has none, it becomes the anchor of a new one.
//
// Whoever has a member can reach the anchor. So a family lives as long as anybody
// outside has any of its members, and when that ends, all of them are dead, whatever
// they refer to. There is no search for that. A claim is internal if it is that of a
// slot in a member of the same family, and external otherwise. The family has the
// number of members with external claims.
//
// # Members
//
// An object of a type with paths is a member from its birth until its death, also while
// none of its paths leads anywhere. Then it is alone. Other objects become members when
// a path leads to them.
//
// Some paths are weak, because the compiler does not know whether what they refer to
// can be in a cycle. An object that only has weak paths does not become a member unless
// one of them leads to a member or to an object that can be one.
//
// The array of a slice, the storage of a map, and a variable of a closure have no fields.
// They are containers: if they become members, any of their slots can have a path.
//
// The upper half of the word of a member is the number of its cell, which has all else
// that is to know about it. The lower half is ownClaim times the number of external
// claims, plus ownMember. So they are taken and given up like claims on ordinary
// objects, by the same instruction, which need not know what the object is before. Only
// the first and the last external claim change more than the word. This happens under
// the lock of the family, and before the function that changes the word returns
// (see ownsettle). A new claim needs another claim or a loan, and that ends at an
// external claim on some member which the family knows about. So the family cannot die
// meanwhile.
//
// # Classes
//
// The class of a claim depends on the object that has the slot, and on the families of
// both. So the counts are right whatever the compiler believes, and a bad choice of
// paths frees nothing too early.
//
// A claim of a slot is counted as what its class is now, or as an external one. The
// latter happens if the slot is older than the membership. Then the family may live too
// long, but it cannot die too early. When a member gets into another family, its slots
// are looked at again. This needs all stores of members into them to be made under the
// lock, so it is only done for objects that are members from their birth, and a store
// into a slot of a member writes the slot itself, before the program does. Only a slot
// that is no path can change without the lock, from and to something that is no member
// (see ownplainstore).
//
// # Two families
//
// A response belongs to its connection and to its request, and the connection can have
// many requests, one after the other. So a family can be a hub with spokes, and a member
// can be in the hub, in one of the spokes, or in both.
//
//   - A spoke lives while it has members with external claims, or while the hub lives
//     and has a claim on one of its members.
//   - The hub lives while it has members with external claims, or while a spoke that has
//     such members has a claim on a member of the hub.
//
// All is protected by the lock of the hub. If the families of two paths cannot be made a
// hub and its spoke, the second path does not count.
//
// # Changes
//
// If a path of a member is overwritten, its families change, and so do those of the
// members whose paths lead through it. If no family is left, they become a new one
// together.
//
// A member can have paths to more families than two. Those count first that close a ring
// of paths, because the others cannot free that ring (see ownCell.close).
//
// Most often, a goroutine takes a claim on a member again soon after it has given up the
// last one. So it only remembers the member at first, and changes the family when it
// stops (see ownsettlelater).
//
// # Locks
//
// The root of a cell says which lock protects it. It only changes under that lock. A
// thread can have the locks of two hubs, first that with the lower address, and then
// that of a member that is alone.

package runtime

import (
	"internal/abi"
	"internal/goarch"
	"internal/runtime/atomic"
	"internal/runtime/sys"
	"unsafe"
)

const (
	ownMember = 2 // in the lowest two bits of the word

	ownMemberShift = 4 * goarch.PtrSize // the number of the cell is above
	ownMemberMask  = 1<<ownMemberShift - 1
	ownMemberNone  = ownMember            // the lower half without external claims
	ownMemberOne   = ownMember + ownClaim // with one

	ownIsRecord = 4 // in an address in the list of dead objects: it is that of an ownRecord

	ownCellChunk = 256
	ownCellLimit = min(1<<14, 1<<(ownMemberShift-3)/ownCellChunk) // chunks

	ownPathMax = 4 // paths of an object that count at the same time

	// ownFamilyMerge is the largest number of members of a hub that can become a spoke.
	ownFamilyMerge = 64
	// ownFamilySearch is the largest number of members of a family in which regain looks
	// for holders.
	ownFamilySearch = 512
	// ownFamilyBatch is the number of members of a dead family that die at once.
	ownFamilyBatch = 64
	// ownPathSteps limits the search for a cycle of paths.
	ownPathSteps = 32
	// ownRejoinDepth limits that for another path of an orphan.
	ownRejoinDepth = 6
	// ownLinkTries is the number of times that ownlink starts again if other threads
	// change the families of the two objects.
	ownLinkTries = 16
)

// Classes of claims on a member, by the object that has the slot.
const (
	ownFromHub   = iota // a member of the hub that is not in the spoke of the target
	ownFromSpoke        // a member of the spoke of the target that is not in the hub
	ownInternal         // a member of all the families of the target
	ownExternal         // else, and claims that are not those of slots
)

// An ownRecord is the start of an ownFam or an ownCell.
type ownRecord struct {
	next   uintptr // in the list of dead objects
	family bool
}

// ownFams are the hub and the spoke of a member. Each can be nil.
type ownFams [2]*ownFam

type ownFam struct {
	_      sys.NotInHeap
	rec    ownRecord
	lock   mutex   // of a hub, for itself, its spokes, and all of their cells
	hub    *ownFam // nil for a hub
	free   *ownFam
	first  [2]*ownCell // members that are not dead, by ownCell.fam index
	size   int         // the number of them
	roots  int         // those of them without paths: the anchor, and orphans
	refs   int         // cells of any state, spokes, and the list of dead objects
	ext    int         // members with external claims
	live   int         // for a hub: spokes that keep it alive
	spokes int         // for a hub
	in     int         // for a spoke: claims of the hub
	out    int         // for a spoke: claims on the hub
	both   int         // for a spoke: members that are in the hub too
	waits  uint64      // for a spoke: a path that needs it to leave the hub, like a holder; see retry
	lends  bool        // for a spoke: counts in live
	late   bool        // its anchor is a late one, see ownCell.late
	listed bool        // in a list of dead objects, but only for retry
	dead   bool
	owned  bool     // a spoke that a member has got for itself, see separate
	owner  *ownCell // that member, or nil if it has gone
	born   int64    // as that of its first anchor
}

// States of a cell.
const (
	ownCellAlive = iota
	ownCellTaken // in a list, and is going to give up its slots
	ownCellShell // has given them up, but others have claims on it
	ownCellDone  // in a list, and only has to be freed
)

type ownCell struct {
	_    sys.NotInHeap
	rec  ownRecord
	root *ownFam // atomic; whose lock protects the cell: the hub, or one of ownCells.alone
	fam  ownFams
	own  *ownFam // a spoke of which it is the anchor although it has paths, see separate
	link [2]struct{ next, prev *ownCell }

	at   uintptr // address of the word
	base uintptr // the object
	id   uintptr
	gen  uint32 // atomic; how often the cell has been used
	born int64  // the number of members that there had been before

	// Bit i is set if word i of the object is a path, or a weak one. This is known at the
	// birth, see ownjoin. A container has none here. The bits in spares are for words that
	// become weak paths if a store closes a ring.
	paths, weaks, spares uint64

	path [ownPathMax]uintptr  // the slots of the paths that count, see pathfor
	up   [ownPathMax]*ownCell // the members to which they lead; if nil, path can be anything
	deps *ownCell             // those that have this one in up
	dep  [ownPathMax]struct{ next, prev *ownCell }

	// Some slots of members that refer to this one, see ownCell.slot. They are set without
	// a lock, and only say where to look.
	holders [4]uint64
	witness uint64 // atomic; a member to which this one leads, like a holder; see learn
	lost    uint64 // for an orphan: the member to which its last path led, like a holder
	more    uint8  // atomic; there may be others, in members with unnoted
	unnoted uint8  // atomic; a slot of this one may be missing in the holders of another

	n     [ownExternal]int
	known bool // a member from its birth, so all stores to its slots were made under the lock
	bag   bool // a container: any slot can be path[0], see pathfor
	loose bool // for regroup: the claims of slots in others are external
	// For rejoin, and never true outside of it: this one looks for a path.
	lonely bool
	// The witness is from a slot of this one, see learn.
	firsthand bool
	shares    bool  // it must not have a spoke of its own again, see separate; for a container, see families
	keeps     bool  // it is in a ring in its spoke, which it must not leave for the hub, see openspares
	orphan    bool  // a goroutine remembers that it has lost its last path, see orphaned
	fixed     bool  // has a finalizer, and is always alone
	watched   bool  // there is a weak pointer
	anchor    bool  // weak paths can lead to it although it has no family
	child     bool  // one of its paths leads to its parent, which has a collection of such objects
	late      bool  // an anchor only because of what a store has done, not from its birth
	weak      uint8 // bit i is set if path[i] is weak
	ring      uint8 // bit i is set if up[i] is in a ring, see close
	state     uint8

	// counted says that the families count the member as one with external claims. That
	// is so if there are any. See also ownsettlelater.
	counted atomic.Bool

	// For regroup.
	queued    bool
	moved     bool
	nextQueue *ownCell // also links the free cells
	nextMoved *ownCell
}

//go:nosplit
func (c *ownCell) word() *uintptr { return (*uintptr)(unsafe.Pointer(c.at)) }

// ownCells has the cells by their numbers, and records that are free. A record is never
// used for anything else, so that a lock that somebody finds through an old word is
// still a lock.
var ownCells struct {
	lock   mutex
	chunks [ownCellLimit]*[ownCellChunk]ownCell
	n      uintptr // number 0 is not used
	cells  *ownCell
	fams   *ownFam
	alone  [64]ownFam // the roots of cells without a family; only the locks are used

	// For tests.
	joined, refused, linked, partly, left, sealed, kept atomic.Int64
}

// ownnewcell returns a cell for the object that p points into, which is alone. It
// returns nil if there are too many.
func ownnewcell(p uintptr) *ownCell {
	x := &ownCells
	lock(&x.lock)
	c := x.cells
	if c != nil {
		x.cells = c.nextQueue
	} else {
		if x.n%ownCellChunk == 0 {
			if x.n/ownCellChunk == ownCellLimit {
				unlock(&x.lock)
				return nil
			}
			b := (*[ownCellChunk]ownCell)(persistentalloc(unsafe.Sizeof([ownCellChunk]ownCell{}), 64, &memstats.other_sys))
			atomic.StorepNoWB(unsafe.Pointer(&x.chunks[x.n/ownCellChunk]), unsafe.Pointer(b))
			x.n = max(x.n, 1)
		}
		c = &x.chunks[x.n/ownCellChunk][x.n%ownCellChunk]
		c.id = x.n
		x.n++
	}
	unlock(&x.lock)
	c.rec, c.born = ownRecord{}, x.joined.Load()
	c.fam, c.path, c.up = ownFams{}, [ownPathMax]uintptr{}, [ownPathMax]*ownCell{}
	c.paths, c.weaks, c.spares = 0, 0, 0
	c.own, c.deps, c.nextQueue = nil, nil, nil
	c.n, c.holders, c.witness, c.more, c.unnoted = [ownExternal]int{}, [4]uint64{}, 0, 0, 0
	c.known, c.firsthand, c.bag, c.loose, c.fixed, c.watched, c.state = false, false, false, false, false, false, ownCellAlive
	c.anchor, c.child, c.late, c.shares, c.keeps, c.orphan, c.weak, c.ring = false, false, false, false, false, false, 0, 0
	c.counted.Store(false)
	// In this order, so that ownholder does not take it for the one that it was.
	atomic.Store(&c.gen, c.gen+1)
	c.base = spanOfUnchecked(p).objBase(p)
	atomic.Storeuintptr(&c.at, uintptr(unsafe.Pointer(ownfind(p))))
	c.setroot(c.alone())
	return c
}

func (c *ownCell) free() {
	c.disown()
	c.at = 0
	lock(&ownCells.lock)
	c.nextQueue = ownCells.cells
	ownCells.cells = c
	unlock(&ownCells.lock)
}

// alone returns the root of c while it has no family.
func (c *ownCell) alone() *ownFam { return &ownCells.alone[c.id%uintptr(len(ownCells.alone))] }

// isalone reports whether f is not a family, but the root of members without one.
func (f *ownFam) isalone() bool {
	return uintptr(unsafe.Pointer(f))-uintptr(unsafe.Pointer(&ownCells.alone)) < unsafe.Sizeof(ownCells.alone)
}

func (c *ownCell) setroot(f *ownFam) {
	atomic.StorepNoWB(unsafe.Pointer(&c.root), unsafe.Pointer(f))
}

func ownnewfam() *ownFam {
	x := &ownCells
	lock(&x.lock)
	f := x.fams
	if f != nil {
		x.fams = f.free
	}
	unlock(&x.lock)
	if f == nil {
		f = (*ownFam)(persistentalloc(unsafe.Sizeof(*f), 64, &memstats.other_sys))
	}
	// Not the lock. Somebody may still have it, but finds out that the family is not the
	// one they are looking for, and does not wait for another lock before that.
	f.rec = ownRecord{family: true}
	f.hub, f.free, f.first = nil, nil, [2]*ownCell{}
	f.size, f.roots, f.refs, f.ext, f.live, f.spokes, f.in, f.out, f.both, f.waits = 0, 0, 0, 0, 0, 0, 0, 0, 0, 0
	f.lends, f.late, f.listed, f.dead, f.owned, f.owner = false, false, false, false, false, nil
	return f
}

// unref is called with the lock of the hub, which stays usable.
func (f *ownFam) unref(gp *g) {
	for f != nil {
		if f.refs--; f.refs != 0 {
			f.retry(gp)
			return
		}
		hub := f.hub
		if hub != nil {
			hub.spokes--
		}
		lock(&ownCells.lock)
		f.free = ownCells.fams
		ownCells.fams = f
		unlock(&ownCells.lock)
		f = hub
	}
}

// owncellof returns the cell for the value n of a word, or nil if it is not that of a
// member.
//
//go:nosplit
func owncellof(n uintptr) *ownCell {
	if n&ownPermanent != ownMember {
		return nil
	}
	id := n >> ownMemberShift
	if id/ownCellChunk >= ownCellLimit {
		return nil // the word is something else by now
	}
	chunk := (*[ownCellChunk]ownCell)(atomic.Loadp(unsafe.Pointer(&ownCells.chunks[id/ownCellChunk])))
	if chunk == nil {
		return nil
	}
	return &chunk[id%ownCellChunk]
}

//go:nosplit
func ownismember(word *uintptr) bool {
	return word != nil && atomic.Loaduintptr(word)&ownPermanent == ownMember
}

// ownlockcell returns the cell for the given word, and locks its root. If the object is
// not a member any more, it returns nil. The memory of the word may be in use for
// something else then.
func ownlockcell(word *uintptr) (*ownCell, *ownFam) {
	for {
		c := owncellof(atomic.Loaduintptr(word))
		if c == nil {
			return nil, nil
		}
		root := (*ownFam)(atomic.Loadp(unsafe.Pointer(&c.root)))
		if root == nil {
			return nil, nil // the word is something else by now
		}
		lock(&root.lock)
		if c.holds(word, root) {
			return c, root
		}
		unlock(&root.lock)
	}
}

// holds reports whether c is the cell for the given word, and has the given root, which
// is locked.
func (c *ownCell) holds(word *uintptr, root *ownFam) bool {
	return (*ownFam)(atomic.Loadp(unsafe.Pointer(&c.root))) == root && c.word() == word && owncellof(atomic.Loaduintptr(word)) == c
}

// ownpeer returns the cell for the given word if it has the given root, which is locked.
func ownpeer(word *uintptr, root *ownFam) *ownCell {
	if c := owncellof(atomic.Loaduintptr(word)); c != nil && c.holds(word, root) {
		return c
	}
	return nil
}

// Classes.

// class returns the class of a claim on t of a slot in s, which has the same root.
func (s *ownCell) class(t *ownCell) int {
	same := s.fam[1] != nil && s.fam[1] == t.fam[1]
	switch {
	case t.fam == (ownFams{}):
		// It has lost its family in a regroup that is not finished.
	case s.fam[0] != nil && (same || t.fam[1] == nil):
		return ownInternal
	case s.fam[0] != nil:
		return ownFromHub
	case same:
		return ownFromSpoke
	}
	return ownExternal
}

// counts returns the class as which such a claim has been counted. If there are others
// in the class, it is not certain which one this was, but it does not matter: the sum is
// the same, and there can only be too many external ones.
func (s *ownCell) counts(t *ownCell) int {
	if k := s.class(t); k != ownExternal && t.n[k] != 0 {
		return k
	}
	return ownExternal
}

// add changes the number of claims of class k, which is not ownExternal.
func (t *ownCell) add(k, d int) {
	t.n[k] += d
	if q := t.fam[1]; q != nil {
		if k == ownFromHub {
			q.in += d
		}
		if k == ownFromSpoke && t.fam[0] != nil {
			q.out += d
			q.lend()
		}
	}
}

// loosen makes a claim of class k an external one.
func (t *ownCell) loosen(k int, gp *g) {
	atomic.Xadduintptr(t.word(), ownClaim)
	t.count(true)
	t.add(k, -1)
	t.fam[1].retry(gp)
}

// lend must be called when f.ext or f.out has changed.
func (f *ownFam) lend() {
	if f.hub == nil {
		return
	}
	if lends := f.ext > 0 && f.out > 0; lends != f.lends {
		f.lends = lends
		if lends {
			f.hub.live++
		} else {
			f.hub.live--
		}
	}
}

// count tells the families whether t has external claims.
func (t *ownCell) count(has bool) {
	if has == t.counted.Load() {
		return
	}
	t.counted.Store(has)
	d := 1
	if !has {
		d = -1
	}
	for _, f := range t.fam {
		if f != nil {
			f.ext += d
			f.lend()
		}
	}
}

// claimed reports whether there are external claims on t.
func (t *ownCell) claimed() bool {
	return atomic.Loaduintptr(t.word())&ownMemberMask != ownMemberNone
}

// settle does what follows from a change of the claims on t.
func (t *ownCell) settle(gp *g) {
	t.count(t.claimed())
	if !t.counted.Load() && t.claimed() {
		// ownaddslow may have been faster, and have seen that t was still counted.
		t.count(true)
	}
	t.fam.settle(gp)
	if t.counted.Load() || t.n != [ownExternal]int{} {
		return
	}
	switch t.state {
	case ownCellAlive:
		t.die(gp)
	case ownCellShell:
		t.state = ownCellDone
		t.rec.list(gp)
	}
}

// settle finds out if the families are dead. The hub can die with its last spoke that
// kept it alive, and a spoke with the hub.
func (fam *ownFams) settle(gp *g) {
	hub, spoke := fam[0], fam[1]
	if spoke != nil {
		spoke.settle(gp)
		spoke.retry(gp)
		if hub == nil {
			hub = spoke.hub
		}
	}
	if hub != nil {
		hub.settle(gp)
		if hub.dead && spoke != nil {
			spoke.settle(gp)
		}
	}
}

func (f *ownFam) settle(gp *g) {
	if f.dead || f.ext != 0 || f.live != 0 || f.in != 0 && !f.hub.dead {
		return
	}
	f.dead = true
	ownCells.sealed.Add(1)
	if !f.listed {
		f.refs++
		f.rec.list(gp)
	}
}

// list puts the record on the list of dead objects of gp.
func (r *ownRecord) list(gp *g) {
	r.next = gp.own.drop
	gp.own.drop = uintptr(unsafe.Pointer(r)) | ownIsRecord
}

// ownuserg returns the goroutine that has the list of dead objects. See ownsubslow.
func ownuserg() *g {
	gp := getg()
	if curg := gp.m.curg; curg != nil {
		return curg
	}
	return gp
}

// ownsettle is called after the external claims on the object with the given word have
// gone from none to one or the other way round. If others were faster, there is nothing
// left to do, and the object may even be gone.
//
//go:nosplit
//go:noinline
func ownsettle(p uintptr, word *uintptr, retain bool) {
	systemstack(func() {
		c, root := ownlockcell(word)
		if c == nil {
			return
		}
		if retain && c.state != ownCellAlive {
			ownbadclaim(p, "ownretain: object is dead")
		}
		c.settle(ownuserg())
		unlock(&root.lock)
	})
}

// ownDowns has members whose external claims have ended, but which their families still
// count.
type ownDowns struct {
	n, next uint8
	words   [ownDownsMax]uintptr // addresses of words; the first n are in use
}

const ownDownsMax = 8 // a power of 2

// ownsettlelater is called instead of ownsettle after the last external claim on the
// member c has ended. word is its word. Most often, the goroutine is going to take the
// next one soon, for example because it calls one method of the member after the other.
// Then neither of the two has to change the family.
//
// So the goroutine only remembers the member. The family counts it meanwhile, and lives.
// The goroutine calls ownsettle for the members when it stops for any reason, when there
// are too many, and when all that keep a family could be among them.
//
//go:nosplit
func ownsettlelater(word *uintptr, c *ownCell) {
	gp := getg().m.curg
	if gp == nil {
		ownsettle(0, word, false)
		return
	}
	d := &gp.own.downs
	// Others may change the member at the same time, or free it. If this is wrong, it is
	// settled too early, or at the next stop.
	if hub, spoke := c.fam[0], c.fam[1]; hub != nil && d.canend(hub) || spoke != nil && d.canend(spoke) {
		ownsettledowns(gp, word)
		return
	}
	if c.n == [ownExternal]int{} {
		ownsettle(0, word, false)
		return
	}
	// The stack is short, so there must be no checks of bounds.
	for i, w := range &d.words {
		if i == int(d.n) {
			d.words[i] = uintptr(unsafe.Pointer(word))
			d.n++
			return
		}
		if w == uintptr(unsafe.Pointer(word)) {
			return
		}
	}
	old := &d.words[d.next%ownDownsMax]
	d.next++
	w := (*uintptr)(unsafe.Pointer(*old))
	*old = uintptr(unsafe.Pointer(word))
	if atomic.Loaduintptr(w)&ownMemberMask == ownMemberNone {
		ownsettle(0, w, false)
	}
}

// canend reports whether f could die, or let its hub die, if one more of its members and
// those in d had no external claims any more. See ownFams.settle.
//
//go:nosplit
func (d *ownDowns) canend(f *ownFam) bool {
	n := int(d.n) + 1
	hub := f.hub
	if hub == nil {
		return f.ext <= n && f.live <= n && f.ext <= d.count(f)+1
	}
	return f.ext <= n && f.ext <= d.count(f)+1 && (f.in == 0 || hub.ext <= n && hub.live <= n && hub.ext <= d.count(hub)+1)
}

// count returns how many members of f in d have no external claim now.
//
//go:nosplit
func (d *ownDowns) count(f *ownFam) (n int) {
	for i, w := range &d.words {
		if i == int(d.n) {
			break
		}
		x := atomic.Loaduintptr((*uintptr)(unsafe.Pointer(w)))
		if c := owncellof(x); c != nil && x&ownMemberMask == ownMemberNone && (c.fam[0] == f || c.fam[1] == f) {
			n++
		}
	}
	return n
}

// ownstop must be called before the goroutine stops, and before it takes a lock with which
// it is going to stop. It frees what the goroutine is the last one to have.
//
//go:nosplit
func ownstop() {
	for {
		gp := getg()
		some := (gp.own.downs.n != 0 || gp.own.orphans.n != 0) && canPreemptM(gp.m)
		if some {
			if gp.own.orphans.n != 0 {
				ownsettleorphans(gp)
			}
			ownsettledowns(gp, nil)
		}
		owndrain()
		if !some {
			return
		}
		// The dead objects can have had the last claims on other members.
	}
}

// ownpreempt is ownstop for gp, which the scheduler has stopped. It could go on for a long
// time without a call of owndrain, so this frees some of the dead objects.
//
//go:systemstack
func ownpreempt(gp *g) {
	ownsettleorphans(gp)
	if gp.own.downs.n != 0 {
		ownsettledowns(gp, nil)
	}
	for range 4 {
		if gp.own.drop == 0 || !owndropbatch(gp) {
			break
		}
	}
}

// ownsettledowns settles the members in gp.own.downs, and then the one with the given
// word, if any. It must be called by gp, or for it.
//
//go:nosplit
//go:noinline
func ownsettledowns(gp *g, last *uintptr) {
	systemstack(func() {
		for d := &gp.own.downs; d.n != 0; {
			d.n--
			ownsettledown(gp, (*uintptr)(unsafe.Pointer(d.words[d.n%ownDownsMax])))
		}
		if last != nil {
			ownsettledown(gp, last)
		}
	})
}

// ownsettledown does for gp what ownsettle does. If there is a claim again, there is
// nothing to do. Somebody else settles the member when that ends.
//
//go:systemstack
func ownsettledown(gp *g, word *uintptr) {
	if atomic.Loaduintptr(word)&ownMemberMask != ownMemberNone {
		return
	}
	if c, root := ownlockcell(word); c != nil {
		c.settle(gp)
		unlock(&root.lock)
	}
}

// Orphans.

// ownOrphans has members that have lost their last path, but are still in their families.
type ownOrphans struct {
	n     uint8
	words [ownOrphansMax]uintptr // addresses of words; the first n are in use, the oldest first
}

const ownOrphansMax = 8

// orphaned is called instead of regroup if c has just lost its last path, and others depend
// on it. All of them would have to leave the family. But most often, the program is about to
// rotate a tree, or to move a part of a list, and one of its next stores connects c again. So
// the goroutine only remembers c, which stays in its family. That cannot do harm, since the
// family lives longer. When the goroutine stops, or if there are too many, c finds another
// path, becomes the anchor, or leaves. up is the member to which the path led.
func (c *ownCell) orphaned(up *ownCell, l *ownlater) {
	c.orphan, c.lost = true, up.slot(up.base)
	x := &l.gp.own.orphans
	if x.n == ownOrphansMax {
		l.orphan = uintptr(unsafe.Pointer(x.take()))
	}
	x.words[x.n] = c.at
	x.n++
}

// take removes the oldest one.
func (x *ownOrphans) take() (word *uintptr) {
	word = (*uintptr)(unsafe.Pointer(x.words[0]))
	copy(x.words[:], x.words[1:])
	x.n--
	return word
}

// settleorphan ends the time in which c is an orphan. c has the given root, which is locked,
// but may have another one afterwards.
func (c *ownCell) settleorphan(root *ownFam, l *ownlater) {
	c.orphan = false
	if c.state != ownCellAlive || c.fam.dead() {
		return
	}
	found := false
	for depth := 0; depth < ownRejoinDepth && !found; depth++ {
		steps := ownPathSteps
		found = c.rejoin(root, depth, &steps)
	}
	if !found {
		c.reopen(0, l)
		if c.succeed(root, l) {
			return
		}
	}
	c.regroup(root, l)
}

// rejoin finds a path for c, which has none, to a member with the same families. If such a
// member t has a path to c, but could have another one instead, it gets that one, and c gets
// a path to t. An element of a list that has a new neighbor needs this, for example. It
// reports whether c has a path now. Up to depth members in a row can change their paths.
// steps is as for leads.
func (c *ownCell) rejoin(root *ownFam, depth int, steps *int) (found bool) {
	c.lonely = true
	found = c.rejoin1(root, depth, steps)
	c.lonely = false
	return found
}

func (c *ownCell) rejoin1(root *ownFam, depth int, steps *int) bool {
	for paths := c.paths; paths != 0; paths &= paths - 1 {
		slot := (*uintptr)(unsafe.Pointer(c.base + uintptr(sys.TrailingZeros64(paths))*goarch.PtrSize))
		t := c.other(*slot)
		if t == nil || t.root != root || t.fam != c.fam || t.lonely {
			continue
		}
		if *steps--; *steps < 0 {
			return false
		}
		if c.canlink(t) {
			if i := c.pathfor(slot, *slot); i >= 0 {
				c.linkto(i, t)
				return true
			}
			continue
		}
		at := -1
		for i, up := range t.up {
			if up == c {
				at = i
			}
		}
		if at < 0 || depth == 0 {
			continue
		}
		back, weak, ring := t.path[at], t.weak, t.ring
		t.unlink(at)
		if t.up != [ownPathMax]*ownCell{} || t.rejoin(root, depth-1, steps) {
			// The paths that t has left can lead to other families.
			if t.families() == c.fam && c.canlink(t) {
				if i := c.pathfor(slot, *slot); i >= 0 {
					c.linkto(i, t)
					return true
				}
			}
		}
		if t.up[at] == nil { // c has no path, so this closes no cycle
			t.path[at], t.weak, t.ring = back, t.weak&^(1<<at)|weak&(1<<at), t.ring|ring&(1<<at)
			t.linkto(at, c)
		}
	}
	return false
}

// succeed makes the orphan c the anchor of its family if all others depend on it now, and
// reports whether it has done so. Then none of them has to move. This is so after the first
// element of a list has been removed, for example. That one leaves the family if it is still
// there.
func (c *ownCell) succeed(root *ownFam, l *ownlater) bool {
	fam := c.fam
	f := fam[0]
	if f == nil {
		f = fam[1]
	} else if fam[1] != nil {
		return false
	}
	if f == nil || f.owned || c.deps == nil {
		return false
	}
	if up, _ := ownholder(c.lost); up != nil && up != c && up.root == root && up.fam == fam && up.state == ownCellAlive &&
		!up.orphan && up.deps == nil && up.up == [ownPathMax]*ownCell{} {
		up.regroup(root, l)
		if f.dead {
			return true
		}
	}
	if f.roots != 1 {
		return false
	}
	// As in split, c must be in a cycle with others.
	found := false
	c.slots(root, func(t *ownCell) { found = found || t.fam == fam })
	if found {
		f.late, f.born = c.late || !c.anchor, c.born
	}
	return found
}

// ownsettleorphans does that for the orphans of gp. It must be called by gp, or for it.
//
//go:nosplit
//go:noinline
func ownsettleorphans(gp *g) {
	systemstack(func() {
		// The oldest first. If the elements of a list are removed from its start, each of them
		// is an orphan until the next one is.
		for x := &gp.own.orphans; x.n != 0; {
			ownsettleorphan(gp, x.take())
		}
	})
}

func ownsettleorphan(gp *g, word *uintptr) {
	c, root := ownlockcell(word)
	if c == nil {
		return
	}
	l := ownlater{gp: gp}
	if c.orphan {
		c.settleorphan(root, &l)
	}
	unlock(&root.lock)
	l.do()
}

// Slots.

// ownlater has what must wait until the locks are released.
type ownlater struct {
	gp *g // has the list of dead objects

	n     int
	words [2]uintptr // addresses of words for ownsettle
	gives [2]uintptr // if not 0, a pointer whose claim ends before that, see owngiveback

	// Paths for ownrelink. If there are too many, families may live too long.
	nlinks int
	links  [8]struct{ word, slot uintptr }

	orphan uintptr // address of a word for ownsettleorphan
}

func (l *ownlater) settle(word *uintptr) {
	l.words[l.n], l.gives[l.n] = uintptr(unsafe.Pointer(word)), 0
	l.n++
}

func (l *ownlater) relink(word, slot uintptr) {
	if l.nlinks == len(l.links) {
		ownCells.partly.Add(1)
		return
	}
	l.links[l.nlinks].word, l.links[l.nlinks].slot = word, slot
	l.nlinks++
}

// some reports whether there is something to do.
func (l *ownlater) some() bool { return l.n != 0 || l.nlinks != 0 || l.orphan != 0 }

func (l *ownlater) do() {
	for steps := 0; l.n != 0 || l.nlinks != 0; steps++ {
		if l.n != 0 {
			// In the same order. If a slot has changed from one member of a family to another
			// one, the family must know about the new claim before it hears that the old one
			// has ended, or it dies.
			for i := range l.n {
				w := (*uintptr)(unsafe.Pointer(l.words[i]))
				if p := l.gives[i]; p != 0 {
					n, ok := owntrysub(w)
					if ok {
						continue
					}
					if n&ownPermanent != ownMember {
						ownsubslow(w, p, n)
						continue
					}
					if n&ownMemberMask != ownMemberNone {
						continue
					}
				}
				ownsettle(0, w, false)
			}
			l.n = 0
			continue
		}
		l.nlinks--
		if steps < 4*len(l.links) {
			x := l.links[l.nlinks]
			ownrelink((*uintptr)(unsafe.Pointer(x.word)), (*uintptr)(unsafe.Pointer(x.slot)), l)
		}
	}
	if l.orphan != 0 {
		ownsettleorphan(l.gp, (*uintptr)(unsafe.Pointer(l.orphan)))
		l.orphan = 0
	}
}

// ownhold takes an external claim on the object with the word w, which p points into.
// Nobody can give up the last claim on it meanwhile. root is a locked root.
func ownhold(root *ownFam, p uintptr, w *uintptr, l *ownlater) {
	n, ok := owntryadd(w)
	if ok {
		return
	}
	if n&ownPermanent != ownMember {
		ownaddslow(p, w, n)
	} else if n&ownMemberMask == ownMemberOne {
		l.settlenow(root, w)
	}
}

// owngiveback gives up an external claim.
func owngiveback(root *ownFam, p uintptr, w *uintptr, l *ownlater) {
	if ownismember(w) && ownpeer(w, root) == nil {
		// Its family only finds out in l.do about a claim that takes the place of this one.
		// Until then, nobody else must be able to give up the last one that it knows.
		l.words[l.n], l.gives[l.n] = uintptr(unsafe.Pointer(w)), p
		l.n++
		return
	}
	n, ok := owntrysub(w)
	if ok {
		return
	}
	if n&ownPermanent != ownMember {
		ownsubslow(w, p, n)
	} else if n&ownMemberMask == ownMemberNone {
		l.settlenow(root, w)
	}
}

// settlenow does what ownsettle does, now if the member has the given root, which is
// locked, and else later.
func (l *ownlater) settlenow(root *ownFam, w *uintptr) {
	if t := ownpeer(w, root); t != nil {
		t.settle(l.gp)
	} else {
		l.settle(w)
	}
}

// retain takes the claim of a slot in s on the object that p points into. If moved is
// set, the caller has an external claim and gives it up. root is the locked root of s.
func (s *ownCell) retain(root *ownFam, p uintptr, moved bool, l *ownlater) {
	w := ownfind(p)
	if w == nil {
		return
	}
	internal := w == s.word()
	if !internal {
		if t := ownpeer(w, root); t != nil {
			if k := s.class(t); k != ownExternal {
				if t.state != ownCellAlive {
					ownbadclaim(p, "ownstore: object is dead")
				}
				t.add(k, 1)
				internal = true
			}
		}
	}
	if internal && moved {
		owngiveback(root, p, w, l)
	} else if !internal && !moved {
		ownhold(root, p, w, l)
	}
}

// release gives up the claim of a slot in s on the object that p points into.
func (s *ownCell) release(root *ownFam, p uintptr, l *ownlater) {
	w := ownfind(p)
	if w == nil || w == s.word() {
		return
	}
	if t := ownpeer(w, root); t != nil {
		if k := s.counts(t); k != ownExternal {
			t.add(k, -1)
			t.settle(l.gp)
			return
		}
	}
	owngiveback(root, p, w, l)
}

// detach makes the claim of a slot in s on the object that p points into an external one.
func (s *ownCell) detach(root *ownFam, p uintptr, gp *g) {
	w := ownfind(p)
	if w == nil || w == s.word() {
		return
	}
	if t := ownpeer(w, root); t != nil {
		if k := s.counts(t); k != ownExternal {
			t.loosen(k, gp)
		}
	}
}

// store changes a slot in s from old to new. moved is as for retain. Afterwards, s may
// have another root.
func (s *ownCell) store(root *ownFam, slot *uintptr, old, new uintptr, moved bool, l *ownlater) {
	s.retain(root, new, moved, l)
	s.renote(slot, old, new)
	i := s.pathfor(slot, new)
	if i < 0 {
		*slot = new
		s.forget(old)
		t := s.other(new)
		if t != nil {
			if s.fam == (ownFams{}) && s.recall(false, l) {
				// If this store has closed a ring, those that lead to s are in it. Their
				// types may not have said so.
				s.setanchor()
			}
			s.learn(slot, t)
			s.closes(slot, t, l)
		}
		// The claim on old has the class that it had until now, so it must end before s can
		// get into other families.
		s.release(root, old, l)
		if t != nil {
			s.separate(t, l)
		}
		return
	}
	// The object of old must not die while s still depends on it.
	s.detach(root, old, l.gp)
	*slot = new
	self := s.word()
	s.forget(old)
	if t := s.other(new); t != nil {
		s.learn(slot, t)
		s.closes(slot, t, l)
	}
	s.changed(root, i, l)
	if w := ownfind(old); w != nil && w != self {
		owngiveback(root, old, w, l)
	}
}

// Witnesses.
//
// A value that a program puts into the context of a request, or an owner that the wrapper
// of a reader has, is behind a spare path. Whoever has the context or the wrapper leads to
// it, however many others there are between. So each member keeps one such object as its
// witness, and those that refer to it by a path take over the witness when they get the
// pointer. If the witness of t is s when s gets a pointer to t, this closes a ring. Nobody
// has to walk along the paths to see that.
//
// A witness is only a hint, like the holders. It can be missing if there are others, and it
// can be wrong after a path has changed. Then a family is larger than it has to be.

// learn is called when the given slot of c gets a pointer to t. An object to which c refers
// itself is a better witness than that of another one, and an anchor is better than others.
func (c *ownCell) learn(slot *uintptr, t *ownCell) {
	x := uint64(0)
	if c.isspare(slot) {
		if old, _ := ownholder(c.witness); old != nil && (c.firsthand && (old.anchor || !t.anchor) || !c.firsthand && old.born > t.born) {
			return
		}
		x = t.slot(t.base)
		c.firsthand = true
	} else if c.paths&c.bit(slot) != 0 {
		x = atomic.Load64(&t.witness)
		if c.firsthand {
			// The younger one is better. A session in the context of a request is as old as
			// the request, but the state of its TLS connection is not.
			h, _ := ownholder(x)
			if old, _ := ownholder(c.witness); h == nil || h == c || old != nil && old.born >= h.born {
				return
			}
			c.firsthand = false
		}
	}
	if x != 0 && x != c.slot(c.base) {
		atomic.Store64(&c.witness, x)
	}
}

// forget is called when c is about to lose a pointer to old.
func (c *ownCell) forget(old uintptr) {
	if c.firsthand {
		if t := c.other(old); t != nil && t.slot(t.base) == c.witness {
			atomic.Store64(&c.witness, 0)
			c.firsthand = false
		}
	}
}

// closes is called when the given slot of s has got a pointer to t. If that closes a ring
// by the witness of t, the spare paths in the ring count from now on. The witness gets a
// path to the one that leads to it, so it goes into the spoke that is there already. But if
// there is none, and the witness is an anchor without a family, such as a request whose
// body refers to the response, the ring gets a spoke of its own. It would live as long as
// the connection in the hub of the response.
func (s *ownCell) closes(slot *uintptr, t *ownCell, l *ownlater) {
	h, _ := ownholder(atomic.Load64(&t.witness))
	if h == nil {
		return
	}
	// The last one that is added comes first.
	if h == s {
		// Without the lock of t this can be wrong, but either choice is safe.
		spoke := atomic.Loadp(unsafe.Pointer(&t.fam[1]))
		if spoke == nil && s.anchor && !s.late && s.fam == (ownFams{}) && s.recall(true, l) {
			return
		}
		if !s.attracts() {
			s.setanchor()
		}
		s.recall(true, l)
		l.relink(s.at, uintptr(unsafe.Pointer(slot)))
		return
	}
	for i := range s.holders {
		if d, addr := ownholder(atomic.Load64(&s.holders[i])); d == h {
			if word := atomic.Loaduintptr(&h.at); word != 0 {
				h.recall(true, l)
				l.relink(word, addr)
			}
			return
		}
	}
}

// setanchor makes c an anchor because of what a store has done.
func (c *ownCell) setanchor() {
	c.late = c.late || !c.anchor
	c.anchor = true
}

// Holders.

// renote tells the objects of old and new that a slot in s, which has or had claims on
// both, changes from one to the other.
func (s *ownCell) renote(slot *uintptr, old, new uintptr) {
	if !s.known {
		return
	}
	x := s.slot(uintptr(unsafe.Pointer(slot)))
	if t := s.other(old); t != nil {
		for i := range t.holders {
			if atomic.Load64(&t.holders[i]) == x {
				atomic.Cas64(&t.holders[i], x, 0)
			}
		}
	}
	if t := s.other(new); t != nil {
		t.note(s, x)
	}
}

// A holder is the number of a member, its generation, and that of a word in it. So whether
// the member still exists can be seen at any time, also when its memory is something else.
const (
	ownHolderWords = 12
	ownHolderGens  = 30
)

func (s *ownCell) slot(addr uintptr) uint64 {
	return uint64(s.id)<<(ownHolderGens+ownHolderWords) | uint64(s.gen&(1<<ownHolderGens-1))<<ownHolderWords | uint64((addr-s.base)/goarch.PtrSize)
}

// ownholder returns the member of the holder x, and the address of its slot, or nil if the
// member does not exist any more. Without its lock, the result can be wrong.
func ownholder(x uint64) (s *ownCell, addr uintptr) {
	id := uintptr(x >> (ownHolderGens + ownHolderWords))
	if id == 0 {
		return nil, 0
	}
	s = &ownCells.chunks[id/ownCellChunk][id%ownCellChunk]
	// See ownnewcell for the order.
	if atomic.Loaduintptr(&s.at) == 0 || atomic.Load(&s.gen)&(1<<ownHolderGens-1) != uint32(x>>ownHolderWords)&(1<<ownHolderGens-1) {
		return nil, 0
	}
	return s, s.base + uintptr(x&(1<<ownHolderWords-1))*goarch.PtrSize
}

// other returns the cell of the member that p points into, unless that is s. The caller
// makes sure that it is not freed.
func (s *ownCell) other(p uintptr) *ownCell {
	if w := ownfind(p); w != nil && w != s.word() {
		return owncellof(atomic.Loaduintptr(w))
	}
	return nil
}

// note adds x, a slot in s, to the holders of t. If there are too many, one of them has to
// go. This happens to objects that are used again and again, such as buffers from a pool.
func (t *ownCell) note(s *ownCell, x uint64) {
	for range len(t.holders) {
		at, old := -1, uint64(0)
		for i := range t.holders {
			y := atomic.Load64(&t.holders[i])
			if y == x {
				return
			}
			if y == 0 {
				at, old = i, 0
			}
		}
		if at < 0 {
			at, old = t.worst(s)
		}
		if atomic.Cas64(&t.holders[at], old, x) {
			return
		}
	}
	// Others are faster.
	atomic.Store8(&t.more, 1)
	atomic.Store8(&s.unnoted, 1)
}

// worst returns the holder of t that note can do without, and makes sure that regain still
// finds it. It should be one that has nothing to do with s.
func (t *ownCell) worst(s *ownCell) (at int, x uint64) {
	var d *ownCell
	best := -1
	for i := range t.holders {
		y := atomic.Load64(&t.holders[i])
		o, slot := ownholder(y)
		if o == nil || o.state != ownCellAlive {
			return i, y
		}
		// All of this can change at any time. It is only a guess.
		n := 0
		if atomic.Loadp(unsafe.Pointer(&o.root)) != atomic.Loadp(unsafe.Pointer(&s.root)) {
			n += 2
		}
		if !o.open((*uintptr)(unsafe.Pointer(slot))) {
			n++ // recall does not need it
		}
		if n > best {
			best = n
			at, x, d = i, y, o
		}
	}
	// In this order, and before x goes. See regain.
	atomic.Store8(&t.more, 1)
	atomic.Store8(&d.unnoted, 1)
	return at, x
}

// regain gives claims on c the class that they have. It does so for those of its holders
// that have not moved in a regroup, or only for those in the hub if hub is set. All of
// these claims must be external.
func (c *ownCell) regain(hub bool, gp *g) {
	if !c.counted.Load() {
		return
	}
	found := false
	from := func(s *ownCell) {
		if k := s.class(c); k != ownExternal {
			c.add(k, 1)
			atomic.Xadduintptr(c.word(), ^uintptr(ownClaim-1))
			found = true
		}
	}
	usable := func(s *ownCell) bool {
		return s != c && s.known && s.state == ownCellAlive && !s.moved && !(hub && s.fam[0] == nil)
	}
	// Those that have the root of c do not change now. Others can still go meanwhile, so
	// this function must look at the same ones until its end. No slot may count twice.
	var holders [len(c.holders)]uint64
	for i := range holders {
		holders[i] = atomic.Load64(&c.holders[i])
	}
	for _, x := range holders {
		s, slot := ownholder(x)
		if s == nil {
			continue
		}
		// With its lock, it cannot go away. The first check is done again for that reason.
		if w := (*uintptr)(unsafe.Pointer(atomic.Loaduintptr(&s.at))); w == nil || !s.holds(w, c.root) || s.slot(slot) != x {
			continue
		}
		if usable(s) && ownfind(*(*uintptr)(unsafe.Pointer(slot))) == c.word() {
			from(s)
		}
	}
	if atomic.Load8(&c.more) != 0 {
		// Look for others in the families. A member in both is only seen once.
		for i, f := range c.near() {
			if f == nil {
				continue
			}
			if f.size > ownFamilySearch {
				ownCells.partly.Add(1)
				continue
			}
			for s := f.first[i]; s != nil; s = s.link[i].next {
				if atomic.Load8(&s.unnoted) != 0 && usable(s) && (i == 0 || s.fam[0] == nil) {
					s.eachslot(c.root, func(t *ownCell, addr uintptr) {
						if t != c {
							return
						}
						for _, x := range holders {
							if x == s.slot(addr) {
								return
							}
						}
						if s.steady(addr, c) {
							from(s)
						}
					})
				}
			}
		}
	}
	if found {
		c.settle(gp)
	}
}

// near returns the hub and the spoke whose members can have claims on c that are not
// external.
func (c *ownCell) near() ownFams {
	fam := c.fam
	if fam[0] == nil {
		fam[0] = fam[1].hub
	}
	return fam
}

// ownmemberstore does what ownstore, or ownput if put is set, does for a slot in the
// object with the word self, which was a member. If it is not any more, it does nothing
// and returns false. It also stores p.
//
//go:nosplit
//go:noinline
func ownmemberstore(self *uintptr, slot *uintptr, p uintptr, put bool) (done bool) {
	systemstack(func() {
		s, root := ownlockcell(self)
		if s == nil {
			return
		}
		done = true
		l := ownlater{gp: ownuserg()}
		if old := *slot; put || old != p {
			s.store(root, slot, old, p, put, &l)
		}
		unlock(&root.lock)
		l.do()
	})
	return done
}

// ownplainslot reports whether a store into the given slot, in the member with the word
// self, does not concern any family: the slot is no path, and the objects of the old and
// the new value, whose words are given, are no members. Most stores are like that.
//
//go:nosplit
func ownplainslot(self *uintptr, slot *unsafe.Pointer, new, old *uintptr) bool {
	if ownismember(new) || ownismember(old) {
		return false
	}
	c := owncellof(atomic.Loaduintptr(self))
	return c != nil && !c.bag && c.paths&c.bit((*uintptr)(unsafe.Pointer(slot))) == 0
}

// ownplainstore stores p, whose object has the word new, in such a slot, and gives up the
// claim on the old value. The slot gets an external claim that the caller has. If one of
// the objects has become a member meanwhile, it does nothing and returns false.
//
// It needs no lock. If either object becomes a member from now on, the claims that it has
// already are external. The one of the slot on the old value has to stay so until it ends.
// Only regroup could change it, but that calls ownwaitstore first, after it has seen that
// the object is a member. So either regroup waits here, or this function sees it too.
//
//go:nosplit
func ownplainstore(slot *unsafe.Pointer, p unsafe.Pointer, new *uintptr) bool {
	pp := getg().m.p.ptr()
	if pp == nil {
		return false
	}
	atomic.Xchguintptr(&pp.own.storing, uintptr(unsafe.Pointer(slot)))
	// No locks and no other calls that can wait before storing is 0 again.
	old := uintptr(*slot)
	w := ownfind(old)
	plain := !ownismember(new) && !ownismember(w)
	if plain {
		atomic.StoreReluintptr((*uintptr)(unsafe.Pointer(slot)), uintptr(p))
	}
	atomic.StoreReluintptr(&pp.own.storing, 0)
	if plain && w != nil {
		ownsub(w, old)
	}
	return plain
}

// ownwaitstore waits until nobody is in ownplainstore for the given slot.
func ownwaitstore(slot uintptr) {
	for _, pp := range allp {
		for n := 0; atomic.Loaduintptr(&pp.own.storing) == slot; n++ {
			if n < ownLoadSpins {
				procyield(10)
			} else {
				osyield()
			}
		}
	}
}

// steady reports whether the slot of c at addr still refers to t, and that this is going to
// be so until the lock of the root is released.
func (c *ownCell) steady(addr uintptr, t *ownCell) bool {
	if c.bag || c.paths&c.bit((*uintptr)(unsafe.Pointer(addr))) != 0 {
		return true // only changes with the lock
	}
	ownwaitstore(addr)
	return ownfindquiet(atomic.Loaduintptr((*uintptr)(unsafe.Pointer(addr)))) == t.word()
}

// ownmemberbulk does what ownbulk does for a dst in the object with the word self, which
// was a member. If zero is set, the slots are not initialized. The result is as that of
// ownmemberstore.
//
//go:nosplit
//go:noinline
func ownmemberbulk(self *uintptr, dst, src, size uintptr, typ *_type, zero bool) (done bool) {
	systemstack(func() {
		s, root := ownlockcell(self)
		if s == nil {
			return
		}
		done = true
		slots := ownvalues(typ, dst)
		if typ == nil {
			x := spanOfUnchecked(dst)
			slots = ownpointers(x, x.objIndex(dst)).fastForward(dst-s.base, dst+size)
		}
		// If the memory overlaps, only the caller can copy it. Until that has happened, the
		// slots do not agree with the claims. So nobody must take claims that are external
		// for claims of these slots any more, and the object has no paths. The copies of
		// slices use ownshift instead.
		l := ownlater{gp: ownuserg()}
		overlap := src != 0 && src-dst+size-1 < 2*size-1
		if overlap {
			s.known, s.bag, s.paths, s.spares, s.path = false, false, 0, 0, [ownPathMax]uintptr{}
			if s.up != [ownPathMax]*ownCell{} {
				for i, up := range s.up {
					if up != nil {
						s.unlink(i)
					}
				}
				s.regroup(root, &l)
			}
			unlock(&root.lock)
			l.do()
			if s, root = ownlockcell(self); s == nil {
				throw("ownmove: object has been freed")
			}
		}

		each := func(f func(addr uintptr)) {
			for it := slots; ; {
				var addr uintptr
				if it, addr = it.next(dst + size); addr == 0 {
					return
				}
				f(addr)
				if l.some() || !s.holds(self, root) {
					unlock(&root.lock)
					l.do()
					if s, root = ownlockcell(self); s == nil {
						throw("ownmove: object has been freed")
					}
				}
			}
		}
		if overlap {
			each(func(addr uintptr) {
				p := *(*uintptr)(unsafe.Pointer(addr - dst + src))
				if w := ownfind(p); w != nil && w != self {
					ownhold(root, p, w, &l)
				}
			})
			each(func(addr uintptr) {
				s.release(root, *(*uintptr)(unsafe.Pointer(addr)), &l)
			})
		} else {
			each(func(addr uintptr) {
				slot := (*uintptr)(unsafe.Pointer(addr))
				old, new := uintptr(0), uintptr(0)
				if !zero {
					old = *slot
				}
				if src != 0 {
					new = *(*uintptr)(unsafe.Pointer(addr - dst + src))
				}
				s.store(root, slot, old, new, false, &l)
			})
		}
		unlock(&root.lock)
	})
	return done
}

// ownshift copies size bytes with values of type typ from src to dst if the memory
// overlaps and is in a member. Otherwise it returns false and does nothing.
//
//go:nosplit
//go:noinline
func ownshift(typ *_type, dst, src, size uintptr) (done bool) {
	if src-dst+size-1 >= 2*size-1 {
		return false
	}
	self := ownfind(dst)
	if !ownismember(self) {
		return false
	}
	systemstack(func() {
		s, root := ownlockcell(self)
		if s == nil {
			return
		}
		done = true
		l := ownlater{gp: ownuserg()}
		// The order is that in which no value is overwritten before it has been copied. So
		// each step is a store like others.
		off, step := uintptr(0), typ.Size_
		if src < dst {
			off, step = size-typ.Size_, -typ.Size_
		}
		for range size / typ.Size_ {
			from, to := src+off, dst+off
			end := to // of what has been copied
			for it := ownvalues(typ, to); ; {
				var addr uintptr
				if it, addr = it.next(to + typ.PtrBytes); addr == 0 {
					break
				}
				memmove(unsafe.Pointer(end), unsafe.Pointer(end-to+from), addr-end)
				end = addr + goarch.PtrSize
				slot := (*uintptr)(unsafe.Pointer(addr))
				s.store(root, slot, *slot, *(*uintptr)(unsafe.Pointer(addr - to + from)), false, &l)
				if l.some() || !s.holds(self, root) {
					unlock(&root.lock)
					l.do()
					if s, root = ownlockcell(self); s == nil {
						throw("ownshift: object has been freed")
					}
				}
			}
			memmove(unsafe.Pointer(end), unsafe.Pointer(end-to+from), to+typ.Size_-end)
			off += step
		}
		unlock(&root.lock)
	})
	return done
}

// ownmemberswap is the part of ownswapptr and owncasptr for a slot in the object with
// the word self, which was a member. If cas is set, it only stores new if the slot has
// old. The claim on the old value becomes an external one, which the caller has to give
// up after a grace period.
//
//go:nosplit
//go:noinline
func ownmemberswap(self, slot *uintptr, old, new uintptr, cas bool) (found uintptr, swapped, done bool) {
	systemstack(func() {
		s, root := ownlockcell(self)
		if s == nil {
			return
		}
		done = true
		l := ownlater{gp: ownuserg()}
		// Others can only read the slot now.
		found = atomic.Loaduintptr(slot)
		if swapped = !cas || found == old; swapped {
			s.retain(root, new, false, &l)
			s.renote(slot, found, new)
			s.detach(root, found, l.gp)
			atomic.Storeuintptr(slot, new)
			if i := s.pathfor(slot, new); i >= 0 {
				s.changed(root, i, &l)
			}
		}
		unlock(&root.lock)
		l.do()
	})
	return found, swapped, done
}

// Paths.

// bit returns the bit for the given slot in c.paths and c.weaks, or 0 if there is none.
//
//go:nosplit
func (c *ownCell) bit(slot *uintptr) uint64 {
	return 1 << ((uintptr(unsafe.Pointer(slot)) - c.base) / goarch.PtrSize)
}

// isweak reports whether the path in the given slot is a weak one.
func (c *ownCell) isweak(slot *uintptr) bool {
	return c.bag || c.weaks&c.bit(slot) != 0
}

// isspare reports whether the given slot is a spare path. It becomes a weak one when it has
// to count for the first time.
func (c *ownCell) isspare(slot *uintptr) bool { return c.spares&c.bit(slot) != 0 }

// open reports whether the given slot, which must be in c if that is a container, can be a
// path but does not count.
func (c *ownCell) open(slot *uintptr) bool {
	if c.bag {
		return c.up[0] == nil
	}
	return c.paths&c.bit(slot) != 0 && !c.linked(slot)
}

// linked reports whether the path in the given slot counts.
func (c *ownCell) linked(slot *uintptr) bool {
	for i, path := range c.path {
		if path == uintptr(unsafe.Pointer(slot)) && c.up[i] != nil {
			return true
		}
	}
	return false
}

// pathfor returns the number of the path in the given slot, which is going to be set to p,
// or -1 if there is none that counts, or could do so with p.
//
// An object can have more paths than can count. Weak ones only do if they can lead to a
// family, and leave room for the others.
//
// A container has no field that says to whom it belongs, but any of its elements does:
// whoever has the container has the element too. So it goes with the first element that it
// gets, and when that is removed, with another one.
func (c *ownCell) pathfor(slot *uintptr, p uintptr) int {
	unused := -1
	for i, path := range c.path {
		if c.up[i] == nil {
			unused = i
		} else if path == uintptr(unsafe.Pointer(slot)) {
			return i
		}
	}
	if p == 0 || !c.open(slot) || unused < 0 {
		return -1
	}
	if c.bag {
		c.path[0] = uintptr(unsafe.Pointer(slot))
		return 0
	}
	c.weak &^= 1 << unused
	if c.isweak(slot) {
		room := ownPathMax - sys.OnesCount64(c.paths&^c.weaks)
		for i, up := range c.up {
			if up != nil && c.weak>>i&1 != 0 {
				room--
			}
		}
		if t := c.other(p); room <= 0 || t == nil || !t.attracts() {
			return -1
		}
		c.weak |= 1 << unused
	}
	c.path[unused] = uintptr(unsafe.Pointer(slot))
	return unused
}

// nextpath makes another slot of a container its path. It returns what target does.
func (c *ownCell) nextpath() *uintptr {
	s := spanOfUnchecked(c.base)
	all, limit := ownpointers(s, s.objIndex(c.base)), c.base+s.elemsize
	// First those behind the last one, since containers are often cleared in this order.
	for it := all.fastForward(c.path[0]-c.base, limit); ; {
		var addr uintptr
		if it, addr = it.next(limit); addr == 0 {
			if limit == c.path[0] {
				return nil
			}
			limit = c.path[0]
			it = all.fastForward(0, limit)
			continue
		}
		if w := ownfindquiet(*(*uintptr)(unsafe.Pointer(addr))); w != nil && w != c.word() {
			if t := owncellof(atomic.Loaduintptr(w)); t != nil && t.attracts() {
				c.path[0] = addr
				return w
			}
		}
	}
}

// inbag reports whether c is a container that has the given slot.
func (c *ownCell) inbag(slot *uintptr) bool {
	p := uintptr(unsafe.Pointer(slot))
	if !c.bag || p < c.base {
		return false
	}
	s := spanOfUnchecked(c.base)
	if p-c.base >= s.elemsize {
		return false
	}
	_, addr := ownpointers(s, s.objIndex(c.base)).fastForward(p-c.base, c.base+s.elemsize).next(c.base + s.elemsize)
	return addr == p
}

// target returns the word of the object to which the path i of c refers now.
func (c *ownCell) target(i int) *uintptr {
	return ownfind(*(*uintptr)(unsafe.Pointer(c.path[i])))
}

// changed is called after the path i of c has been overwritten. The claim of the slot on
// the old value is external.
func (c *ownCell) changed(root *ownFam, i int, l *ownlater) {
	w := c.target(i)
	if w == nil && c.bag {
		w = c.nextpath()
	}
	up := c.up[i]
	if up == nil {
		if w != nil {
			l.relink(c.at, c.path[i])
		}
		return
	}
	if up.word() == w {
		return
	}
	ownCells.left.Add(1)
	c.unlink(i)
	if w != nil {
		if t := ownpeer(w, root); t != nil && c.canlink(t) {
			if c.bag && up.own != nil && t.own != nil {
				c.shares = true // it belongs to neither of them, see families
			}
			c.linkto(i, t)
			t.wraps(up, l)
		} else {
			l.relink(c.at, c.path[i])
		}
	}
	c.reopen(c.path[i], l)
	if c.up == [ownPathMax]*ownCell{} && c.deps != nil && c.fam != (ownFams{}) && l.gp.goid != 0 {
		if !c.orphan {
			c.orphaned(up, l)
		}
		return
	}
	c.regroup(root, l)
}

// wraps is called when t takes the place of old in a slot. If one of its paths leads to old,
// it wraps it, as the body of a response that has a timeout wraps the one of the connection.
// Then it belongs into the spoke of old, where the member with the slot is, and not into that
// of the timeout. This looks at the paths of t only.
func (t *ownCell) wraps(old *ownCell, l *ownlater) {
	if old.fam[1] == nil || old.fam[1] == t.fam[1] {
		return
	}
	for i, up := range t.up {
		if up == old {
			t.ring |= 1 << i
			t.regroup(t.root, l)
			return
		}
	}
}

// reopen looks again at the paths of c that do not count, except that in the given slot,
// since c has lost another one.
func (c *ownCell) reopen(except uintptr, l *ownlater) {
	for paths := c.paths; paths != 0; paths &= paths - 1 {
		slot := (*uintptr)(unsafe.Pointer(c.base + uintptr(sys.TrailingZeros64(paths))*goarch.PtrSize))
		if uintptr(unsafe.Pointer(slot)) == except || c.linked(slot) {
			continue
		}
		if t := c.other(*slot); t != nil && t.attracts() || t == nil && !c.isweak(slot) && ownfind(*slot) != nil {
			l.relink(c.at, uintptr(unsafe.Pointer(slot)))
		}
	}
}

// dependent returns which path of d leads to c. The paths of a member never lead to the
// same one.
func (c *ownCell) dependent(d *ownCell) (i int) {
	for d.up[i] != c {
		i++
	}
	return i
}

// linkto makes up the member to which the path i of c leads.
func (c *ownCell) linkto(i int, up *ownCell) {
	c.root1(-1)
	c.dep[i].next, c.dep[i].prev = up.deps, nil
	if d := up.deps; d != nil {
		d.dep[up.dependent(d)].prev = c
	}
	c.up[i] = up
	c.orphan = false
	up.deps = c
}

// unlink ends the path i of c.
func (c *ownCell) unlink(i int) {
	up, l := c.up[i], &c.dep[i]
	if l.prev != nil {
		l.prev.dep[up.dependent(l.prev)].next = l.next
	} else {
		up.deps = l.next
	}
	if l.next != nil {
		l.next.dep[up.dependent(l.next)].prev = l.prev
	}
	l.next, l.prev = nil, nil
	c.up[i] = nil
	c.ring &^= 1 << i
	c.root1(1)
}

// root1 adds d to the number of members without paths in the families of c if c is one.
func (c *ownCell) root1(d int) {
	if c.up != [ownPathMax]*ownCell{} || c.state != ownCellAlive {
		return
	}
	for _, f := range c.fam {
		if f != nil {
			f.roots += d
		}
	}
}

// canlink reports whether a path of c, which has the same root as t, can lead to t.
func (c *ownCell) canlink(t *ownCell) bool {
	if c == t || !c.known || c.fixed || t.fixed || c.state != ownCellAlive || t.state != ownCellAlive || t.fam == (ownFams{}) {
		return false
	}
	for _, up := range c.up {
		if up == t {
			return false
		}
	}
	// With a cycle of paths, members could not leave their family any more. If that is not
	// certain, it is still better than that they leave it now, since others in the family can
	// refer to them. This is so for each element that is cut out of a long list.
	steps := ownPathSteps
	return c.deps == nil || !t.leads(c, &steps) || steps < 0 && t.fam == c.fam
}

// leads reports whether the paths of t lead to c, or that it needs too many steps to
// find out.
func (t *ownCell) leads(c *ownCell, steps *int) bool {
	if *steps--; t == c || t.lonely || *steps < 0 {
		return true
	}
	for _, up := range t.up {
		if up != nil && up.leads(c, steps) {
			return true
		}
	}
	return false
}

// families returns the families to which the paths of c lead. Those that are in a ring come
// first, and then the one in which c is already. The spokes that members have themselves come
// last, and the youngest of them first. See separate.
func (c *ownCell) families() (fam ownFams) {
	add := func(paths uint8, same bool) {
		for i, up := range c.up {
			if up == nil || paths>>i&1 == 0 || same && up.fam[1] != c.fam[1] {
				continue
			}
			for i, f := range up.fam {
				if f != nil && f.owned {
					continue // see below
				}
				if fam[i] == nil {
					fam[i] = f
				} else if f != nil && fam[i] != f {
					ownCells.partly.Add(1)
				}
			}
		}
	}
	add(c.ring, true)
	add(c.ring, false)
	add(^c.ring, true)
	add(^c.ring, false)
	if fam[1] == nil {
		fam[1] = c.own
		for _, up := range c.up {
			if up == nil {
				continue
			}
			if c.bag && c.shares && fam[0] != nil {
				// A queue whose first element has a spoke of its own, for example. It would go
				// from one such spoke to the next, with all of its slots. This must not ask for
				// up.own, since nobody looks at c again when only that changes.
				continue
			}
			if f := up.fam[1]; f != nil && f.owned && (fam[1] == nil || f.born > fam[1].born) {
				fam[1] = f
			}
		}
	}
	return fam
}

// close is called when a path of c could lead to t, but t leads to c already. So there is
// a ring of objects. They must be in one family, or they never die. The paths by which t
// leads to c become more important than others. steps is as for leads.
func (t *ownCell) close(c *ownCell, root *ownFam, steps *int, l *ownlater) bool {
	if t == c {
		return true
	}
	if *steps--; *steps < 0 {
		return false
	}
	for i, up := range t.up {
		if up != nil && up.close(c, root, steps, l) {
			if t.ring>>i&1 == 0 {
				t.ring |= 1 << i
				t.regroup(root, l)
				t.prefer(l)
			}
			return true
		}
	}
	return false
}

// regroup must be called when a path of c has changed. It finds the new families of c
// and of those whose paths go through it. c has the given root, which is locked, but may
// have another one afterwards.
func (c *ownCell) regroup(root *ownFam, l *ownlater) {
	if c.deps == nil && c.state == ownCellAlive {
		if fam := c.families(); fam == c.fam {
			return
		} else if fam != (ownFams{}) {
			c.enter(fam, l.gp) // the same as below for a single member
			return
		}
	}
	var moved *ownCell
	c.queued = true
	last := c
	for x := c; x != nil; {
		if fam := x.families(); x.state == ownCellAlive && fam != x.fam {
			if !x.moved {
				x.moved, x.loose = true, false
				x.nextMoved = moved
				moved = x
				// The class of the claims of its slots can change, so all of them are
				// external for now.
				x.loosenslots(l.gp)
			}
			x.move(fam, l.gp)
			for d := x.deps; d != nil; {
				i := x.dependent(d)
				next := d.dep[i].next
				if d.fam.dead() {
					d.unlink(i) // it stays there
				} else if !d.queued {
					d.queued = true
					last.nextQueue = d
					last = d
				}
				d = next
			}
		}
		next := x.nextQueue
		x.nextQueue, x.queued = nil, false
		x = next
	}

	// Those without a family get new ones.
	var hubs *ownFam
	if c.moved && c.fam == (ownFams{}) {
		for x := moved; x != nil; x = x.nextMoved {
			if x.fam != (ownFams{}) {
				continue
			}
			for d := x.deps; d != nil; {
				i := x.dependent(d)
				next := d.dep[i].next
				if d.fam != (ownFams{}) {
					d.unlink(i)
					l.relink(d.at, d.path[i])
				}
				d = next
			}
		}
		hubs = c.split(root, l)
	}

	for x := moved; x != nil; x = x.nextMoved {
		if x.fam != (ownFams{}) && x.known {
			x.tighten(l.gp)
		}
	}
	for x := moved; x != nil; x = x.nextMoved {
		if x.fam != (ownFams{}) && x.loose {
			x.regain(false, l.gp)
		}
	}
	var alone *ownCell
	for x := moved; x != nil; {
		next := x.nextMoved
		x.nextMoved, x.moved = nil, false
		if x.fam == (ownFams{}) {
			x.nextMoved = alone
			alone = x
		}
		x = next
	}
	// From here on, others can change those that have another root.
	for f := hubs; f != nil; {
		next := f.free
		f.free = nil
		f.settle(l.gp)
		unlock(&f.lock)
		f = next
	}
	for x := alone; x != nil; {
		next := x.nextMoved
		x.nextMoved = nil
		if f := x.alone(); f != root {
			lock(&f.lock)
			x.setroot(f)
			unlock(&f.lock)
		}
		x = next
	}
}

// split makes new families of c, which has no path any more, and of the members that
// depend on it. None of them has a family now. It returns the families, which are locked,
// linked by ownFam.free. Members that are in none are alone from now on, but still have
// the old root.
func (c *ownCell) split(root *ownFam, l *ownlater) (hubs *ownFam) {
	for first := c; first != nil; {
		x := first
		first, x.nextQueue = x.nextQueue, nil
		if !x.leadsBack(root) {
			// It is in no cycle with those that depend on it, and can live much longer than
			// they do, such as a buffer that is in a pool now. See recall.
			for d := x.deps; d != nil; d = x.deps {
				d.unlink(x.dependent(d))
				if d.up == [ownPathMax]*ownCell{} {
					d.nextQueue = first
					first = d
				}
			}
			continue
		}
		hub := ownnewfam()
		lock(&hub.lock)
		hub.late, hub.born = x.late || !x.anchor, x.born
		hub.free = hubs
		hubs = hub
		x.queued = true
		last := x
		for x != nil {
			x.move(ownFams{hub}, l.gp)
			x.setroot(hub)
			for d := x.deps; d != nil; d = d.dep[x.dependent(d)].next {
				if d.fam == (ownFams{}) && !d.queued {
					d.queued = true
					last.nextQueue = d
					last = d
				}
			}
			next := x.nextQueue
			x.nextQueue, x.queued = nil, false
			x = next
		}
		for x := hub.first[0]; x != nil; x = x.link[0].next {
			for i, up := range x.up {
				if up != nil && up.fam == (ownFams{}) {
					x.unlink(i)
					l.relink(x.at, x.path[i])
				}
			}
		}
	}
	return hubs
}

// leadsBack reports whether x, which has the given root, refers to a member that has lost
// its family in the same regroup.
func (x *ownCell) leadsBack(root *ownFam) (found bool) {
	if x.deps != nil {
		x.slots(root, func(t *ownCell) {
			if t.moved && t.fam == (ownFams{}) {
				found = true
			}
		})
	}
	return found
}

// recall is called when c, which was alone, gets a family or a reference to another member.
// Paths that lead to c may not have counted until now, and spare paths may have to do so if
// that is set. It reports whether there are any.
func (c *ownCell) recall(spare bool, l *ownlater) (found bool) {
	for i := range c.holders {
		d, addr := ownholder(atomic.Load64(&c.holders[i]))
		if d == nil || d == c {
			continue
		}
		// Without its lock this can be wrong, but ownrelink looks again.
		slot := (*uintptr)(unsafe.Pointer(addr))
		if word := atomic.Loaduintptr(&d.at); word != 0 && (d.open(slot) || spare && d.isspare(slot)) {
			l.relink(word, addr)
			found = true
		}
	}
	return found
}

// openspares is called when c, which is only in a spoke, is in a ring with a member that is in
// the hub too, such as a subscriber with the function that takes it off its bus. If c refers
// to the hub itself, by a spare path, that claim would be an external one, and keep the hub.
func (c *ownCell) openspares(l *ownlater) {
	for spares := c.spares; spares != 0; spares &= spares - 1 {
		slot := c.base + uintptr(sys.TrailingZeros64(spares))*goarch.PtrSize
		w := ownfindquiet(atomic.Loaduintptr((*uintptr)(unsafe.Pointer(slot))))
		if w == nil || w == c.word() {
			continue
		}
		if t := ownpeer(w, c.root); t != nil && t.fam[0] != nil {
			c.keeps = true
			l.relink(c.at, slot) // looks at the slot again
		}
	}
}

// slots calls f for each slot of c that refers to another member with the same root.
func (c *ownCell) slots(root *ownFam, f func(t *ownCell)) {
	c.eachslot(root, func(t *ownCell, _ uintptr) { f(t) })
}

// eachslot is slots for an f that also needs the address of the slot.
func (c *ownCell) eachslot(root *ownFam, f func(t *ownCell, addr uintptr)) {
	s := spanOfUnchecked(c.base)
	it := ownpointers(s, s.objIndex(c.base))
	for {
		var addr uintptr
		if it, addr = it.next(c.base + s.elemsize); addr == 0 {
			return
		}
		if w := ownfindquiet(*(*uintptr)(unsafe.Pointer(addr))); w != nil && w != c.word() {
			if t := ownpeer(w, root); t != nil {
				f(t, addr)
			}
		}
	}
}

// ownfindquiet is ownfind for a slot that may still have its value from before an
// ownmove, whose object may be free.
func ownfindquiet(p uintptr) *uintptr {
	s := spanOf(p)
	if s == nil || !isown(s) || p < s.base() || p >= s.limit {
		return nil
	}
	// Somebody may free the span meanwhile. A record for claims stays one, or is at least
	// memory. Whether the word is that of a member is checked by the caller.
	words := atomic.Loadp(unsafe.Pointer(&s.gcmarkBits))
	i := s.objIndex(p)
	if words == nil || i >= uintptr(s.nelems) {
		return nil
	}
	return (*uintptr)(add(words, i*goarch.PtrSize))
}

// tighten gives the claims of the slots of c, all of which are external, the class that
// they have.
func (c *ownCell) tighten(gp *g) {
	c.eachslot(c.root, func(t *ownCell, addr uintptr) {
		if k := c.class(t); k != ownExternal && c.steady(addr, t) {
			t.add(k, 1)
			if atomic.Xadduintptr(t.word(), ^uintptr(ownClaim-1))&ownMemberMask == ownMemberNone {
				t.settle(gp)
			}
		}
	})
}

// move changes the families of c to fam.
func (c *ownCell) move(fam ownFams, gp *g) {
	// Claims of others keep a class if it is certain that it is theirs now.
	to := [ownExternal]int{ownExternal, ownExternal, ownExternal}
	old := c.fam
	switch {
	case fam[1] != nil && fam[1] == old[1]:
		to = [...]int{ownFromHub: ownFromHub, ownFromSpoke: ownFromSpoke, ownInternal: ownInternal}
	case fam[0] != nil && fam[1] == nil && old[1] != nil:
		to = [...]int{ownFromHub: ownInternal, ownFromSpoke: ownExternal, ownInternal: ownInternal}
	default:
		c.loose = true
	}

	n, counted := c.n, c.counted.Load()
	for k := range n {
		c.add(k, -n[k])
	}
	c.count(false)
	c.unlist()
	c.fam, c.orphan = fam, false
	if fam[1] != c.own {
		c.disown() // and all others leave it too
	}
	for _, f := range fam {
		if f != nil {
			f.refs++
		}
	}
	c.list()
	external := 0
	for k := range n {
		if to[k] == ownExternal {
			external += n[k]
		} else {
			c.add(to[k], n[k])
		}
	}
	if external != 0 {
		atomic.Xadduintptr(c.word(), uintptr(external)*ownClaim)
	}
	c.count(counted || external != 0)
	old.leave(gp)
}

// leave is called when a member with these families has left them.
func (fam *ownFams) leave(gp *g) {
	fam.settle(gp)
	fam[1].unref(gp)
	fam[0].unref(gp)
}

// list adds c to the members of its families, and unlist removes it.
func (c *ownCell) list() {
	c.root1(1)
	for i, f := range c.fam {
		if f != nil {
			c.link[i].prev, c.link[i].next = nil, f.first[i]
			if f.first[i] != nil {
				f.first[i].link[i].prev = c
			}
			f.first[i] = c
			f.size++
		}
	}
	if c.fam[0] != nil && c.fam[1] != nil {
		c.fam[1].both++
	}
}

func (c *ownCell) unlist() {
	c.root1(-1)
	for i, f := range c.fam {
		if f == nil {
			continue
		}
		l := &c.link[i]
		if l.prev != nil {
			l.prev.link[i].next = l.next
		} else {
			f.first[i] = l.next
		}
		if l.next != nil {
			l.next.link[i].prev = l.prev
		}
		l.prev, l.next = nil, nil
		f.size--
	}
	if c.fam[0] != nil && c.fam[1] != nil {
		c.fam[1].both--
	}
}

// Death.

// die makes c, on which there are no claims, a dead ordinary object.
func (c *ownCell) die(gp *g) {
	c.loosenslots(gp)
	c.unlinkall()
	c.unlist()
	fam, word, base := c.fam, c.word(), c.base
	n := uintptr(0) // one claim
	if c.watched {
		n = ownWatched
	}
	atomic.Storeuintptr(word, n)
	c.free()
	ownsub(word, base)
	fam.leave(gp)
}

// unlinkall ends the paths of c, and those that lead to it, whose members are dead too.
func (c *ownCell) unlinkall() {
	for i, up := range c.up {
		if up != nil {
			c.unlink(i)
		}
	}
	for d := c.deps; d != nil; d = c.deps {
		d.unlink(c.dependent(d))
	}
}

// owndroprecord does what owndropobject does for a record in the list of dead objects.
//
//go:systemstack
func owndroprecord(gp *g, r *ownRecord) (work int) {
	if r.family {
		return (*ownFam)(unsafe.Pointer(r)).drop(gp)
	}
	return (*ownCell)(unsafe.Pointer(r)).drop(gp)
}

// drop puts the members of a dead family on the list of gp. If f is only there for retry, it
// looks at the path that waits.
func (f *ownFam) drop(gp *g) (work int) {
	root := f
	if f.hub != nil {
		root = f.hub // does not change while f is in a list, see canleave
	}
	lock(&root.lock)
	if !f.dead {
		s, slot := ownholder(f.waits)
		f.waits, f.listed = 0, false
		f.unref(gp)
		unlock(&root.lock)
		if s != nil {
			// As in recall, ownrelink finds out if this is wrong by now.
			if word := atomic.Loaduintptr(&s.at); word != 0 {
				l := ownlater{gp: gp}
				l.relink(word, slot)
				l.do()
			}
		}
		return 1
	}
	for i := range f.first {
		for f.first[i] != nil && work < ownFamilyBatch {
			c := f.first[i]
			c.unlist()
			c.state = ownCellTaken
			c.rec.list(gp)
			work++
		}
	}
	if f.first != [2]*ownCell{} {
		f.rec.list(gp)
	} else {
		f.unref(gp)
	}
	unlock(&root.lock)
	return work + 1
}

// drop gives up the slots of a member of a dead family. When nobody has claims on it any
// more, it frees the object.
func (c *ownCell) drop(gp *g) (work int) {
	s := spanOfUnchecked(c.base)
	i, p := s.objIndex(c.base), unsafe.Pointer(c.base)
	root := c.root // does not change any more
	if c.state == ownCellTaken {
		if s.getPinnerBits() != nil && isPinned(p) {
			ownbadrelease(p, "ownrelease: object is pinned")
		}
		if s.specials != nil {
			if ownhasfinalizer(s, c.base) {
				// SetFinalizer was called while the family died, so by a program that
				// does not have the object.
				ownCells.kept.Add(1)
				return 1
			}
			ownendspecials(s, i, p)
		}
		it := ownpointers(s, i)
		for {
			var addr uintptr
			if it, addr = it.next(c.base + s.elemsize); addr == 0 {
				break
			}
			work++
			if old := *(*uintptr)(unsafe.Pointer(addr)); old != 0 {
				l := ownlater{gp: gp}
				lock(&root.lock)
				c.release(root, old, &l)
				unlock(&root.lock)
				l.do()
			}
		}
		lock(&root.lock)
		c.state = ownCellShell
		c.settle(gp)
		unlock(&root.lock)
		return work + 1
	}
	mark := uint32(0)
	if s.elemsize >= ownMinMarked {
		word, shift := s.ownmark(i)
		mark = atomic.Load(word) >> shift & ownReleased
	}
	if mark == 0 {
		ownbeforefree(p, s.elemsize)
	}
	word := c.word()
	lock(&root.lock)
	c.unlinkall()
	fam := c.fam
	c.free()
	fam[1].unref(gp)
	fam[0].unref(gp)
	unlock(&root.lock)
	if mark != 0 {
		// It is a timer that is not pending, but a heap may still have it.
		*word = ownDead
		(*timeTimer)(p).arg = nil // has no claim any more
		m, shift := s.ownmark(i)
		atomic.Or32(m, ownReleased<<shift)
		ownreleasemarked(p, s.elemsize, mark)
		return 2
	}
	ownfreedead(s, i, p)
	return 2
}

// Finalizers and weak pointers.

func ownhasfinalizer(s *mspan, base uintptr) (found bool) {
	lock(&s.speciallock)
	for sp := s.specials; sp != nil; sp = sp.next {
		if off := s.base() + sp.offset - base; off < s.elemsize && sp.kind == _KindSpecialFinalizer {
			found = true
		}
	}
	unlock(&s.speciallock)
	return found
}

// ownleave is called when the object at p has got a finalizer. From now on, it is alone.
// A finalizer for an object in a cycle need not run, but members of a family need not be
// in a cycle.
func ownleave(p unsafe.Pointer) {
	word := ownfind(uintptr(p))
	if !ownismember(word) {
		return
	}
	systemstack(func() {
		c, root := ownlockcell(word)
		if c == nil {
			return
		}
		l := ownlater{gp: ownuserg()}
		c.fixed = true
		for i, up := range c.up {
			if up != nil {
				c.unlink(i)
			}
		}
		for d := c.deps; d != nil; d = c.deps {
			d.unlink(c.dependent(d))
			d.regroup(root, &l)
		}
		c.regroup(root, &l)
		unlock(&root.lock)
		l.do()
	})
}

// ownmemberwatch is ownwatch for an object that was a member. It returns false if it is
// not one any more.
func ownmemberwatch(word *uintptr) (done bool) {
	systemstack(func() {
		c, root := ownlockcell(word)
		if c == nil {
			return
		}
		if !c.watched {
			c.watched = true
			ownClaimStats.watched.Add(1)
		}
		unlock(&root.lock)
		done = true
	})
	return done
}

// ownmemberstrong is owntrystrong for an object that was a member.
func ownmemberstrong(word *uintptr) (alive, done bool) {
	systemstack(func() {
		c, root := ownlockcell(word)
		if c == nil {
			return
		}
		done = true
		if alive = c.state == ownCellAlive && !c.fam.dead(); alive {
			atomic.Xadduintptr(word, ownClaim)
			c.count(true)
		}
		unlock(&root.lock)
	})
	return alive, done
}

func (fam *ownFams) dead() bool {
	return fam[0] != nil && fam[0].dead || fam[1] != nil && fam[1].dead
}

// Joining.

// In the word that says which paths are weak. The compiler has the same constants.
const (
	ownWeakChild  = 1 << 61 // the object is in a collection of another one, its parent
	ownWeakLate   = 1 << 62 // one of them can be set after the birth of the object
	ownWeakAnchor = 1 << 63 // weak paths can lead to the object although it has no family
	ownWeakPaths  = ownWeakChild - 1
)

// ownjoin makes the new object at p a member. The bits in paths say which of its first
// words are paths. Nobody else must have p.
//
// The bits in weak say which paths are weak. Such a path only counts if it leads to an
// object that has a family or is known to be an anchor. If an object has no other paths,
// and none of them can count, it is no member. If a bit is not in paths, this path is a
// spare one, which only counts after a store that may have closed a ring. See recall.
//
//go:linkname ownjoin
func ownjoin(p unsafe.Pointer, paths, weak uintptr) {
	if paths&^weak == 0 && (paths|weak)&ownWeakPaths != 0 && !ownweakjoin(uintptr(p), paths, weak, 0, 0) {
		return
	}
	systemstack(func() { ownjoinpaths(uintptr(p), paths, weak, 0, 0) })
}

// ownweakjoin reports whether the new object at p, which only has weak paths, can belong
// to a family. For late and to, see ownjoinlate.
func ownweakjoin(p, paths, weak, late, to uintptr) bool {
	if weak&ownWeakAnchor != 0 {
		return true
	}
	for some := (paths | weak) & ownWeakPaths; some != 0; some &= some - 1 {
		slot := p + uintptr(sys.TrailingZeros64(uint64(some)))*goarch.PtrSize
		q := *(*uintptr)(unsafe.Pointer(slot))
		if slot == late {
			q = to
		}
		if q == 0 {
			if weak&ownWeakLate != 0 && some&-some&paths != 0 {
				return true
			}
			continue
		}
		if word := ownfind(q); word != nil {
			// If that member is alone now, it can get a family later. See recall.
			if ownismember(word) {
				return true
			}
		}
	}
	return false
}

// attracts reports whether weak paths can lead to c.
func (c *ownCell) attracts() bool {
	return c.anchor || !(*ownFam)(atomic.Loadp(unsafe.Pointer(&c.root))).isalone()
}

// ownjoinlate is ownjoin for a caller that is going to set one of the paths, slot, to the
// pointer to. Until then, the family of p can live longer than p needs it.
//
//go:linkname ownjoinlate
func ownjoinlate(p unsafe.Pointer, paths, weak uintptr, slot *unsafe.Pointer, to unsafe.Pointer) {
	if paths&^weak == 0 && !ownweakjoin(uintptr(p), paths, weak, uintptr(unsafe.Pointer(slot)), uintptr(to)) {
		return
	}
	systemstack(func() { ownjoinpaths(uintptr(p), paths, weak, uintptr(unsafe.Pointer(slot)), uintptr(to)) })
}

func ownjoinpaths(p, paths, weak, late, to uintptr) {
	self := ownfind(p)
	if self == nil || !owncanjoin(p, self) {
		ownCells.refused.Add(1)
		return
	}
	c := ownnewcell(p)
	if c == nil {
		ownCells.refused.Add(1)
		return
	}
	c.known = true
	c.paths = uint64(paths) << ((p - c.base) / goarch.PtrSize)
	c.weaks = uint64(paths&weak) << ((p - c.base) / goarch.PtrSize)
	c.spares = uint64(weak&^paths&ownWeakPaths) << ((p - c.base) / goarch.PtrSize)
	c.anchor, c.child = weak&ownWeakAnchor != 0, weak&ownWeakChild != 0
	if !c.mark() {
		c.free()
		ownCells.refused.Add(1)
		return
	}
	ownCells.joined.Add(1)
	s := spanOfUnchecked(p)
	for it := ownpointers(s, s.objIndex(p)); ; {
		var addr uintptr
		if it, addr = it.next(c.base + s.elemsize); addr == 0 {
			break
		}
		if t := c.other(*(*uintptr)(unsafe.Pointer(addr))); t != nil {
			t.note(c, c.slot(addr))
			c.learn((*uintptr)(unsafe.Pointer(addr)), t)
		}
	}
	l := ownlater{gp: ownuserg()}
	for _, some := range [2]uintptr{paths &^ weak, paths & weak} {
		for ; some != 0; some &= some - 1 {
			slot := p + uintptr(sys.TrailingZeros64(uint64(some)))*goarch.PtrSize
			q := *(*uintptr)(unsafe.Pointer(slot))
			if slot == late {
				q = to
			}
			if w := ownfind(q); w != nil && w != self {
				// The claim of the slot, or the loan of the caller, keeps the object of w.
				ownlink(self, w, (*uintptr)(unsafe.Pointer(slot)), q, slot == late, &l)
			}
		}
	}
	l.do()
}

// ownjoinbag makes the new object at p, whose slots are zero, a member that is a
// container. Its path is weak, and weak paths can lead to it.
func ownjoinbag(p unsafe.Pointer) {
	systemstack(func() {
		word := ownfind(uintptr(p))
		if word == nil || !owncanjoin(uintptr(p), word) {
			ownCells.refused.Add(1)
			return
		}
		c := ownnewcell(uintptr(p))
		if c == nil {
			ownCells.refused.Add(1)
			return
		}
		c.known, c.bag, c.anchor, c.weak = true, true, true, 1
		if !c.mark() {
			throw("ownjoinbag: object is not new")
		}
		ownCells.joined.Add(1)
	})
}

// ownjoinmap makes a new map or table a member if the groups of such maps are containers.
//
//go:linkname ownjoinmap
func ownjoinmap(typ *abi.MapType, p unsafe.Pointer, paths uintptr) {
	if typ.Group.TFlag&ownContainer != 0 {
		ownjoin(p, paths, ownWeakAnchor)
	}
}

// ownjoindirectory makes the new directory of a map a container if t, which is one of its
// tables, is a member.
//
//go:linkname ownjoindirectory
func ownjoindirectory(dir, t unsafe.Pointer) {
	if ownismember(ownfind(uintptr(t))) {
		ownjoinbag(dir)
	}
}

// owncanjoin reports whether the ordinary object at p with the given word can become a
// member.
func owncanjoin(p uintptr, word *uintptr) bool {
	s := spanOfUnchecked(p)
	// A holder must have room for the number of the slot. See ownCell.slot.
	return atomic.Loaduintptr(word)&ownPermanent == 0 && s.elemsize <= goarch.PtrSize<<ownHolderWords &&
		!(s.elemsize >= ownMinMarked && s.ownisreleased(s.objIndex(p)))
}

// mark makes the ordinary object of c a member. It reports whether that was possible. It
// is if the caller has a claim, unless somebody else was faster.
func (c *ownCell) mark() bool {
	word := c.word()
	for {
		n := atomic.Loaduintptr(word)
		watched := ownwatched(n)
		if n&ownPermanent != 0 || int(n) < 0 && !watched {
			return false
		}
		claims := n
		if watched {
			claims -= ownWatched
		}
		if claims >= ownMemberMask/2 {
			return false
		}
		c.watched = watched
		c.counted.Store(true)
		if atomic.Casuintptr(word, n, c.id<<ownMemberShift|claims+ownClaim|ownMember) {
			return true
		}
	}
}

// ownadopt makes the ordinary object with the given word, which p points into, a member,
// so that it can become an anchor. Nothing is known about its slots.
func ownadopt(p uintptr, word *uintptr) {
	if !owncanjoin(p, word) {
		return
	}
	c := ownnewcell(p)
	if c == nil {
		return
	}
	base := c.base
	if !c.mark() {
		c.free()
		return
	}
	if s := spanOfUnchecked(p); s.specials != nil && ownhasfinalizer(s, base) {
		ownleave(unsafe.Pointer(base))
	}
}

// ownfound makes the member with the given word, which is alone, the anchor of a new
// family. It returns false if it cannot be one.
func ownfound(word *uintptr, gp *g) bool {
	c, root := ownlockcell(word)
	if c == nil {
		return false
	}
	ok := true
	if root.isalone() {
		if ok = !c.fixed && c.state == ownCellAlive; ok {
			f := ownnewfam()
			// The record of f may have been another family. Somebody who still takes it for
			// that can have its lock, but releases it before they wait for another one. They
			// can also wait for it while they have another lock. So the lock of f must be
			// the last one that this function waits for.
			lock(&f.lock)
			f.late, f.born = c.late, c.born
			c.move(ownFams{f}, gp)
			c.setroot(f)
			unlock(&f.lock)
		}
	}
	unlock(&root.lock)
	return ok
}

// ownlink makes the path in the given slot of the member with the word self lead to the
// object with the word w, which p points into. The caller makes sure that neither is freed.
// late says that the slot does not have the pointer yet.
func ownlink(self, w, slot *uintptr, p uintptr, late bool, l *ownlater) {
	if c := owncellof(atomic.Loaduintptr(self)); c != nil && c.isweak(slot) {
		if y := owncellof(atomic.Loaduintptr(w)); y == nil || !y.attracts() {
			return
		}
	}
	if !ownismember(w) {
		ownadopt(p, w)
	}
	for range ownLinkTries {
		x := owncellof(atomic.Loaduintptr(self))
		y := owncellof(atomic.Loaduintptr(w))
		if x == nil || y == nil {
			return
		}
		f := (*ownFam)(atomic.Loadp(unsafe.Pointer(&x.root)))
		g := (*ownFam)(atomic.Loadp(unsafe.Pointer(&y.root)))
		if g.isalone() {
			if !ownfound(w, l.gp) {
				return
			}
			continue
		}
		if f != g && (x.orphan || y.orphan) {
			// Without a path, attach would take it for the anchor of its family. This needs the
			// locks of members that are alone, so it must be done before the two are locked.
			for _, word := range [...]*uintptr{self, w} {
				if c, root := ownlockcell(word); c != nil {
					if c.orphan {
						c.settleorphan(root, l)
					}
					unlock(&root.lock)
				}
			}
			continue
		}
		// Whoever has one of the locks makes sure that it is the right one before they
		// wait for the other one. See ownnewfam.
		first, second := g, f
		a, b, wa, wb := y, x, w, self
		if !f.isalone() && uintptr(unsafe.Pointer(f)) < uintptr(unsafe.Pointer(g)) {
			first, second = f, g
			a, b, wa, wb = x, y, self, w
		}
		done := false
		lock(&first.lock)
		if a.holds(wa, first) {
			if second != first {
				lock(&second.lock)
			}
			if b.holds(wb, second) {
				done = x.attach(slot, p, y, late, l)
			}
			if second != first {
				unlock(&second.lock)
			}
		}
		unlock(&first.lock)
		if done {
			return
		}
	}
	ownCells.partly.Add(1)
}

// attach is ownlink with the locks of the roots of x and y. It returns false if the
// caller has to try again.
func (x *ownCell) attach(slot *uintptr, p uintptr, y *ownCell, late bool, l *ownlater) (done bool) {
	if !x.open(slot) || x.bag && !x.inbag(slot) || !late && ownfind(*slot) != y.word() || x.fam.dead() || y.fam.dead() {
		return true
	}
	if !x.canlink(y) {
		if x != y && x.deps != nil && x.root == y.root && x.known && y.state == ownCellAlive {
			if x.alike(y) && x.unite(uintptr(unsafe.Pointer(slot)), y, l) {
				return true
			}
			if x.separate(y, l) {
				return true
			}
			if y.yields(x, l) {
				return false // now x can have the path
			}
			steps := ownPathSteps
			y.close(x, x.root, &steps, l)
			if x.fam[0] == nil && y.fam[0] != nil {
				x.openspares(l)
			}
		}
		return true
	}
	if !x.bag && y.fam.late() && !x.fam.late() && (x.fam != (ownFams{}) || x.anchor && !x.late) {
		// If there is a ring, those in it find the family of x. See follow.
		return true
	}
	if x.fam[1] != y.fam[1] && (x.fam[1].canleave() || y.fam[1].canleave()) {
		for _, f := range [...]*ownFam{x.fam[1], y.fam[1]} {
			if f.canleave() {
				f.leavehub(l)
			}
		}
		return false
	}
	if x.root != y.root {
		if x.orphan || y.orphan {
			return false // see ownlink
		}
		if x.deps == nil && x.up != [ownPathMax]*ownCell{} && x.fam.late() && !y.fam.late() && !x.root.canspoke() && !y.root.canspoke() {
			// Hubs with spokes cannot be combined. But x is going to leave its late family,
			// and nobody goes with it, so it does not need the hub. A context with a session
			// is in the late family of the context of its connection, for example.
			x.leavelate()
			x.regroup(x.root, l)
			return false
		}
	}
	i := x.pathfor(slot, p)
	if i < 0 {
		ownCells.partly.Add(1)
		return true
	}
	switch f, g := x.root, y.root; {
	case f == g:
	case f.isalone():
		x.setroot(g)
		x.recall(false, l)
	case x.alike(y) && x.fam == (ownFams{f}) && x.up == [ownPathMax]*ownCell{} && x.deps != nil && f.late == g.late && g.size == 1 && g.isplain():
		// The new root of a tree, for example. It is less work to let y join the family of
		// x, whose anchor it becomes, than the other way round.
		g.spoke(f, l.gp)
		y.enter(ownFams{f}, l.gp)
	case x.deps == nil && x.up == [ownPathMax]*ownCell{}:
		// The anchor of a family without others does not need it.
		x.regroup(f, l)
		return false
	case x.alike(y) && f.isplain() && f.size <= g.size:
		f.spoke(g, l.gp) // of any size, see unite
	case x.alike(y) && g.isplain() && g.size <= f.size:
		g.spoke(f, l.gp)
	case f.canspoke() && (f.below(g) || !g.canspoke() && !x.ofparent()):
		f.spoke(g, l.gp)
	case g.canspoke() && (g.below(f) || f.canspoke() || !y.ofparent()):
		g.spoke(f, l.gp)
	default:
		// If one of them is in a spoke, this can change, see retry. A path of a member is better
		// than one that leads to it. In a ring, there are both.
		if f := x.fam[1]; f != nil {
			f.waits = x.slot(uintptr(unsafe.Pointer(slot)))
		}
		if f := y.fam[1]; f != nil && f.waits == 0 {
			f.waits = x.slot(uintptr(unsafe.Pointer(slot)))
		}
		ownCells.partly.Add(1)
		return true
	}
	ownCells.linked.Add(1)
	var anchor *ownCell
	if x.fam.late() && x.fam != y.fam {
		anchor = x.leavelate()
		if !y.fam.late() {
			// Anchors that refer to x have not entered the late family.
			x.recall(false, l)
		}
	}
	above := -1
	if x.fam != y.fam && x.alike(y) && x.fam.size() <= y.fam.size() {
		above = x.above()
	}
	var own *ownFam
	if f := x.fam[1]; x.keeps && x.fam[0] == nil && f != nil && !f.owned && x.up == [ownPathMax]*ownCell{} && x.anchor && x.own == nil && !x.shares && y.fam[0] != nil && y.fam[1] == nil {
		// x is the anchor of its spoke. With a path to the hub only it would leave it, and all
		// of the ring would be in the hub, which can live much longer. See separate.
		f.owned, f.owner = true, x
		x.own = f
		own = f
	}
	x.keeps = false
	x.linkto(i, y)
	x.turn(above, l)
	if own != nil {
		own.review(l)
	}
	if anchor != nil {
		anchor.follow(y.fam, l)
	}
	if above < 0 {
		x.prefer(l)
	}
	if f := x.fam[1]; f != nil && f.owned && y.fam[1] == nil {
		// If y refers to one that leads to x, this path has closed another ring.
		var back *ownCell
		y.eachslot(y.root, func(t *ownCell, addr uintptr) {
			if back == nil && t.fam == x.fam && y.steady(addr, t) {
				if steps := ownPathSteps; t.leads(y, &steps) && steps >= 0 {
					back = t
				}
			}
		})
		if back != nil {
			y.separate(back, l)
		}
	}
	return true
}

// Rings.

// prefer is called when a path of x has just been made, or has become part of a ring. The
// paths of x can lead to several spokes, but x is only in one of them. If it is in a ring
// with another one, that one is better. If it is in rings with both, all of them belong
// together, and one of the families becomes part of the other.
func (x *ownCell) prefer(l *ownlater) {
	for i := range x.up {
		// This loop can change the paths.
		if up := x.up[i]; up == nil || up.fam[1] == nil || up.fam[1] == x.fam[1] {
			continue
		}
		a, slot, t := x.ringof(i)
		if a == nil && x.ring>>i&1 == 0 {
			continue
		}
		switch j := x.inring(); {
		case j < 0 && a != nil && x.fam[1] != nil && x.n[ownFromSpoke]+x.n[ownInternal] != 0:
			// Others in the spoke of x refer to it, and it refers to them, or to others there.
			// If it went, the two spokes would keep each other, even when the other ring does
			// not exist any more: a reader of frames, for example, that has a decoder with a
			// function only while it reads. So the others come to x.
			x.instead(i, a, slot, t, l)
		case j < 0:
			x.ring |= 1 << i
			x.regroup(x.root, l)
		case a != nil:
			x.instead(i, a, slot, t, l)
		default:
			if a, slot, t = x.ringof(j); a != nil {
				x.instead(j, a, slot, t, l)
			}
		}
	}
}

// instead ends the path i of x. The anchor a to which it leads gets a path to t instead,
// which leads to x, and all that depends on a follows.
func (x *ownCell) instead(i int, a *ownCell, slot uintptr, t *ownCell, l *ownlater) {
	up, ring := x.up[i], x.ring
	x.unlink(i)
	if !a.canlink(t) || !a.hasroom() {
		x.linkto(i, up)
		x.ring = ring
		return
	}
	x.regroup(x.root, l)
	a.linkat(slot, t)
	a.regroup(a.root, l)
}

// inring returns the number of a path by which x is in its spoke and in a ring with members
// of it, or -1. That one of them refers to x is not enough. It can be there only because it
// refers to the same context, for example.
func (x *ownCell) inring() int {
	for i, up := range x.up {
		if up == nil || up.fam[1] != x.fam[1] {
			continue
		}
		if x.ring>>i&1 != 0 {
			return i
		}
		if a, _, _ := x.ringof(i); a != nil {
			return i
		}
	}
	return -1
}

// ringof returns the anchor a to which the path i of x leads, if a has a slot with a
// pointer to a member t that leads to x. Then all of them are in a ring.
func (x *ownCell) ringof(i int) (a *ownCell, slot uintptr, t *ownCell) {
	// The anchor of the spoke, not that of the hub.
	first := x.up[i]
	for steps, next := 0, first; next != nil; steps++ {
		if steps == ownPathSteps {
			return nil, 0, nil
		}
		first, next = next, nil
		for _, up := range first.up {
			if up != nil && up.fam[1] == first.fam[1] {
				next = up
			}
		}
	}
	if first == x {
		return nil, 0, nil
	}
	first.eachslot(x.root, func(d *ownCell, addr uintptr) {
		if a != nil || !first.steady(addr, d) {
			return
		}
		if steps := ownPathSteps; d.leads(x, &steps) && steps >= 0 {
			a, slot, t = first, addr, d
		}
	})
	return a, slot, t
}

// separate is called when x refers to t. If t leads to x, but the paths of x lead away from
// this ring, all of it is in the hub of something else that can live much longer: a writer
// with a timer that has a method of the writer, for example, is in that of its connection.
// Then x gets a spoke of its own in this hub, and the others in the ring follow. In a tree,
// the paths do not lead away.
//
// Such a spoke must not take the place of others. If x is in that of an older member, that
// one gives it up for ever. It is most likely a part of what lives longer.
func (x *ownCell) separate(t *ownCell, l *ownlater) bool {
	if x.fam[0] == nil && x.fam[1] != nil && t.fam == x.fam {
		return x.nearer(t, l)
	}
	if x.fam[0] == nil || t.fam[0] != x.fam[0] || x.root != t.root || x.shares || x.up == [ownPathMax]*ownCell{} || x.alike(t) || x.above() >= 0 {
		return false
	}
	if f := t.fam[1]; f != x.fam[1] && (x.fam[1] != nil || !f.owned) {
		return false
	}
	var older *ownCell
	if f := x.fam[1]; f != nil {
		older = f.owner
		if older == nil || older.born >= x.born || older.fam[0] == nil {
			return false
		}
	}
	if steps := ownPathSteps; !t.leads(x, &steps) || steps < 0 {
		return false
	}
	if older != nil {
		older.disown()
		older.shares = true
		older.regroup(x.root, l)
		if x.fam[1] != nil {
			return true
		}
	}
	f := ownnewfam()
	f.hub, f.born, f.owned, f.owner = x.root, x.born, true, x
	f.hub.refs++
	f.hub.spokes++
	x.own = f
	x.regroup(x.root, l)
	return true
}

// nearer is separate for a ring that is in a spoke only, so x cannot get another one. If x is in
// no ring with others there, and also has a path to a younger spoke, the ring goes to that one: a
// connection of HTTP/2 refers to its server, but it dies with its TLS connection. What is younger
// than x does not count, since it is most likely a part of x.
func (x *ownCell) nearer(t *ownCell, l *ownlater) bool {
	f, best := x.fam[1], -1
	if x.root != t.root || f.owned || x.ring != 0 || x.alike(t) || x.above() >= 0 {
		return false
	}
	born := f.born
	for i, up := range x.up {
		if up == nil {
			continue
		}
		if g := up.fam[1]; g != nil && !g.owned && g.born > born && g.born < x.born {
			best, born = i, g.born
		}
	}
	if best < 0 || x.inring() >= 0 {
		return false
	}
	// All of the ring must go. If one of its members stayed because of another path or if others in
	// f refer to it, such as a server that has a map with its connections, the two spokes would
	// keep each other.
	shared := func(c *ownCell) bool { return c.n[ownFromSpoke]+c.n[ownInternal] > 1 }
	if shared(x) {
		return false
	}
	for c, n := t, 0; c != x; n++ {
		if n == ownPathSteps || shared(c) {
			return false
		}
		var next *ownCell
		for _, up := range c.up {
			if up == nil {
				continue
			}
			if steps := ownPathSteps; next != nil || !up.leads(x, &steps) || steps < 0 {
				return false
			}
			next = up
		}
		if next == nil {
			return false
		}
		c = next
	}
	x.ring |= 1 << best // now this path comes before the others
	x.regroup(x.root, l)
	return true
}

// review is called when the spoke f, which was there before, has become that of a member. Now
// others come before it for families, so members with a path to another spoke leave f. The
// regroup of the owner does not find all of them: some depend on an orphan, or on members whose
// families are still the same.
func (f *ownFam) review(l *ownlater) {
	for c := f.first[1]; c != nil && !f.dead; {
		next := c.link[1].next
		if c.up != [ownPathMax]*ownCell{} && c.families() != c.fam {
			c.regroup(c.root, l)
			if next != nil && next.fam[1] != f {
				next = f.first[1] // it has left with c
			}
		}
		c = next
	}
}

// yields is called when x refers to y, and the paths of y lead to x. If x is in a spoke that a
// member has got for itself, and that of y comes before it for families, y stays where it is,
// so the ring should be there: a copy of a request is in the spoke of its connection because
// of its body, but the session in its context is in that of the response. The same is true if x
// is a child that is only in the hub, because of its parent: a listener is in that of its
// broker, but the function that takes it off is in the spoke of a context. If the member whose
// path leaves the spoke also has another path in it, it does not need this one, and gives it
// up. Then x can have one to y. It follows one way along the paths, as close does, and reports
// whether it has changed one.
func (y *ownCell) yields(x *ownCell, l *ownlater) bool {
	f, g := x.fam[1], y.fam[1]
	if f == g || g == nil || !x.hasroom() {
		return false
	}
	if f != nil && (!f.owned || g.owned && g.born <= f.born) {
		return false
	}
	if f == nil && (!x.child || x.up == [ownPathMax]*ownCell{}) {
		return false // a connection, for example, does not go with its requests
	}
	leads := func(up *ownCell) bool {
		steps := ownPathSteps
		return up.leads(x, &steps) && steps >= 0
	}
	for c, n := y, 0; c != nil && n < ownPathSteps; n++ {
		at, others := -1, false
		var next *ownCell
		for i, up := range c.up {
			switch {
			case up == nil:
			case up.fam[1] == g:
				others = true
				if leads(up) {
					next = up
				}
			case up == x || f == nil && leads(up):
				at = i
			}
		}
		if at >= 0 {
			if !others {
				return false
			}
			c.unlink(at)
			c.regroup(c.root, l)
			return true
		}
		c = next
	}
	return false
}

// ofparent reports whether the paths of c lead to a child, such as a listener, so that c is most
// likely in the hub of its parent, such as a broker. This hub must not become a spoke of one that
// is younger, such as that of a request that listens. The broker can live as long as the program,
// and no other listener could get a spoke of its own any more.
func (c *ownCell) ofparent() bool {
	for range ownPathSteps {
		if c.child && c.up != [ownPathMax]*ownCell{} {
			return true
		}
		var next *ownCell
		for _, up := range c.up {
			if up != nil {
				next = up
			}
		}
		if next == nil {
			return false
		}
		c = next
	}
	return false
}

// disown is called when c is about to leave the spoke that it has itself, or to be freed.
func (c *ownCell) disown() {
	if c.own != nil {
		c.own.owner, c.own = nil, nil
	}
}

// Trees.
//
// If the nodes of a tree have pointers to their children and to their parent, and the
// children are there first, each subtree starts as a family of its own. A node that gets
// two of them is in both families, and its parent has no room for the families of the other
// nodes. But all of the tree is one ring. So these families become one as soon as the
// children refer to their parent. The smaller one goes into the other, so that a node does
// not change its family more often than the tree doubles.

// alike reports whether c and d are most likely of the same type, such as nodes of a tree.
func (c *ownCell) alike(d *ownCell) bool {
	if c.paths == 0 || c.paths != d.paths || c.weaks != d.weaks {
		return false
	}
	s, t := spanOfUnchecked(c.base), spanOfUnchecked(d.base)
	if s.elemsize != t.elemsize {
		return false
	}
	// Other types can have the same paths, such as a client and its streams.
	for i, j := ownpointers(s, s.objIndex(c.base)), ownpointers(t, t.objIndex(d.base)); ; {
		var a, b uintptr
		i, a = i.next(c.base + s.elemsize)
		j, b = j.next(d.base + t.elemsize)
		if a == 0 || b == 0 {
			return a == b
		}
		if a-c.base != b-d.base {
			return false
		}
	}
}

// unite is called when the path of x in the given slot could lead to y, but y has a path to
// x. If y is in the families of x and of another one like it, one of the families becomes
// part of the other.
func (x *ownCell) unite(slot uintptr, y *ownCell, l *ownlater) bool {
	at, other := -1, -1
	for i, up := range y.up {
		if up == x {
			at = i
		} else if up != nil {
			if steps := ownPathSteps; up.leads(x, &steps) {
				return false
			}
			if up.alike(y) && up.fam != x.fam {
				other = i
			}
		}
	}
	if at < 0 || other < 0 {
		return false
	}
	if o := y.up[other]; o.fam.size() < x.fam.size() {
		// It is better if the other one moves. It can if it refers to y too. If it does not
		// do so yet, it is going to come here.
		var back uintptr
		o.eachslot(o.root, func(t *ownCell, addr uintptr) {
			if t == y && o.open((*uintptr)(unsafe.Pointer(addr))) {
				back = addr
			}
		})
		if steps := ownPathSteps; back != 0 && !x.leads(o, &steps) {
			x, slot, at = o, back, other
		} else if o.fam.size() < x.fam.size()/2 {
			return false
		}
	}
	if !x.hasroom() {
		return false
	}
	y.unlink(at)
	if !x.canlink(y) {
		y.linkto(at, x)
		return false
	}
	y.regroup(y.root, l)
	above := x.above()
	x.linkat(slot, y)
	x.turn(above, l)
	return true
}

// hasroom reports whether one more path of c can count.
func (c *ownCell) hasroom() bool {
	if c.bag {
		return c.up[0] == nil
	}
	for _, up := range c.up {
		if up == nil {
			return true
		}
	}
	return false
}

// above returns the number of the path of c that leads to the next node of its tree, or to
// a container of nodes, or -1.
func (c *ownCell) above() int {
	for i, up := range c.up {
		if up != nil && (c.bag || up.bag || up.alike(c)) {
			return i
		}
	}
	return -1
}

// turn does what regroup does for a node x that has a new path. If at is not negative, the
// path with this number led out of its tree until now, and all nodes on the way to the
// anchor get paths in the other direction, if they have such pointers. So all of the tree
// goes with x.
func (x *ownCell) turn(at int, l *ownlater) {
	if at < 0 {
		x.regroup(x.root, l)
		return
	}
	first, slot := x.up[at], x.path[at]
	x.unlink(at)
	x.regroup(x.root, l)
	c := first
	for range ownPathSteps {
		var next *ownCell
		if i := c.above(); i >= 0 {
			next = c.up[i]
		}
		c.follow(x.fam, l)
		if c = next; c == nil {
			break
		}
	}
	if first.fam != x.fam && x.canlink(first) {
		x.linkat(slot, first)
		x.regroup(x.root, l)
	}
}

// linkat is linkto for a slot of c that is no path yet, if there is room for one more.
func (c *ownCell) linkat(slot uintptr, up *ownCell) {
	for i := range c.up {
		if c.up[i] == nil && (i == 0 || !c.bag) {
			c.path[i] = slot
			c.weak &^= 1 << i
			if c.bag || c.paths&^c.weaks&c.bit((*uintptr)(unsafe.Pointer(slot))) == 0 {
				c.weak |= 1 << i
			}
			c.linkto(i, up)
			return
		}
	}
	ownCells.partly.Add(1)
}

// enter makes c, on which no others depend, a member of the families fam, which have its
// root.
func (c *ownCell) enter(fam ownFams, gp *g) {
	c.moved, c.loose = true, false
	c.loosenslots(gp)
	c.move(fam, gp)
	if c.known {
		c.tighten(gp)
	}
	if c.loose {
		c.regain(false, gp)
	}
	c.moved = false
}

// loosenslots makes the claims of the slots of c external, since their class can change.
func (c *ownCell) loosenslots(gp *g) {
	if c.fam == (ownFams{}) {
		return // they are external
	}
	c.slots(c.root, func(t *ownCell) {
		if k := c.counts(t); k != ownExternal {
			t.loosen(k, gp)
		}
	})
}

// first returns the anchor to which the paths of c lead, or nil if it is too far away, or
// if c is nil.
func (c *ownCell) first() *ownCell {
	for range ownPathSteps {
		var next *ownCell
		if c != nil {
			for _, up := range c.up {
				if up != nil {
					next = up
				}
			}
		}
		if next == nil {
			return c
		}
		c = next
	}
	return nil
}

func (fam *ownFams) size() (n int) {
	for _, f := range fam {
		if f != nil {
			n += f.size
		}
	}
	return n
}

// Late families.
//
// The family of a late anchor is only there for a ring that no type has told the compiler
// about. It is not worth much, because an object can only be in two. So a member that has
// another family does not enter a late one, and leaves it if it finds one. If the late
// anchor refers to that member or to one that belongs to it, as is the case in a ring, it
// follows, with all others that belong to the late anchor.

// late reports whether fam is that of a late anchor.
func (fam *ownFams) late() bool {
	hub, spoke := fam[0], fam[1]
	return *fam != (ownFams{}) && (hub == nil || hub.late) && (spoke == nil || spoke.late)
}

// leavelate ends all paths of c. It returns the late anchor to which they lead. The caller
// must call regroup.
func (c *ownCell) leavelate() (anchor *ownCell) {
	for i, up := range c.up {
		if up != nil {
			anchor = up
			c.unlink(i)
		}
	}
	return anchor.first()
}

// follow gives the late anchor c a path to a member with the families fam, if it refers to
// one. Any slot can be that path, as in a container.
func (c *ownCell) follow(fam ownFams, l *ownlater) {
	if c.fam == fam {
		return
	}
	var to *ownCell
	var slot uintptr
	c.eachslot(c.root, func(t *ownCell, addr uintptr) {
		if to == nil && t.fam == fam && c.canlink(t) && c.steady(addr, t) {
			to, slot = t, addr
		}
	})
	if to == nil {
		return
	}
	if i := c.above(); i >= 0 {
		c.unlink(i)
	}
	c.linkat(slot, to)
	c.regroup(c.root, l)
}

// ownrelink does what ownlink does for a path that the member with the word self may have
// got after its birth.
func ownrelink(self, slot *uintptr, l *ownlater) {
	c, root := ownlockcell(self)
	if c == nil {
		return
	}
	if c.isspare(slot) {
		// Until now, ownplainstore could change the slot.
		b, w := c.bit(slot), ownfindquiet(atomic.Loaduintptr(slot))
		if w != nil && w != self {
			if t := owncellof(atomic.Loaduintptr(w)); t != nil && c.steady(uintptr(unsafe.Pointer(slot)), t) {
				c.spares &^= b
				c.paths |= b
				c.weaks |= b
			}
		}
	}
	var w *uintptr
	if c.open(slot) && (!c.bag || c.inbag(slot)) && c.known && !c.fixed && c.state == ownCellAlive {
		w = ownfind(*slot)
	}
	if w == nil || w == self || atomic.Loaduintptr(w)&ownDead != 0 {
		unlock(&root.lock)
		return
	}
	p := *slot
	ownhold(root, p, w, l) // the slot has a claim, and cannot change now
	unlock(&root.lock)
	ownlink(self, w, slot, p, false, l)
	ownsub(w, p)
}

// canspoke reports whether the hub f can become a spoke.
func (f *ownFam) canspoke() bool { return f.size <= ownFamilyMerge && f.isplain() }

// below reports whether f should rather be a spoke of g than the other way round. A member
// can only be in one spoke, so the hub should be the family that others are going to need
// too: a server is older than its connections, and a connection older than its requests.
func (f *ownFam) below(g *ownFam) bool {
	if f.late != g.late {
		return f.late
	}
	return f.born > g.born
}

// isplain reports whether nothing but its living members belongs to the hub f.
func (f *ownFam) isplain() bool {
	return !f.dead && f.spokes == 0 && f.live == 0 && f.refs == f.size
}

// spoke makes the hub f a spoke of another one. Both are locked.
func (f *ownFam) spoke(hub *ownFam, gp *g) {
	f.hub = hub
	hub.refs++
	hub.spokes++
	f.first[1], f.first[0] = f.first[0], nil
	for c := f.first[1]; c != nil; c = c.link[1].next {
		c.link[1], c.link[0] = c.link[0], struct{ next, prev *ownCell }{}
		c.fam = ownFams{nil, f}
		c.n[ownFromSpoke], c.n[ownInternal] = c.n[ownInternal], 0
		c.setroot(hub)
	}
	for c := f.first[1]; c != nil; c = c.link[1].next {
		c.regain(true, gp)
	}
}

// canleave reports whether no member of the spoke f, which can be nil, is in its hub. Then f
// does not need the hub, but as long as it has one, it cannot be combined with a spoke of
// another hub.
func (f *ownFam) canleave() bool {
	return f != nil && !f.dead && f.both == 0 && f.in == 0 && f.refs == f.size && (f.size <= ownFamilyMerge || f.hub.size == 0)
}

// retry must be called after a change of f, which can be nil or a hub. If a path did not count
// because the spoke f could not leave its hub, and now f can, the path is looked at again as
// soon as gp drops dead objects. This is so for a stream, for example, whose response has
// gone to another request while others of the stream's old family are still dying.
func (f *ownFam) retry(gp *g) {
	if f != nil && f.waits != 0 && f.canleave() {
		f.listed = true
		f.refs++
		f.rec.list(gp)
	}
}

// leavehub makes such a spoke a hub again.
func (f *ownFam) leavehub(l *ownlater) {
	// Paths from and to other spokes did not count. Now they may do so.
	for c := f.first[1]; c != nil; c = c.link[1].next {
		for i, up := range c.up {
			if up != nil && up.fam[1] != f {
				c.unlink(i)
				l.relink(c.at, c.path[i])
			}
		}
		for d := c.deps; d != nil; {
			i := c.dependent(d)
			next := d.dep[i].next
			if d.fam[1] != f {
				d.unlink(i)
				l.relink(d.at, d.path[i])
			}
			d = next
		}
	}
	if s, slot := ownholder(f.waits); s != nil {
		if word := atomic.Loaduintptr(&s.at); word != 0 {
			l.relink(word, slot) // as in drop
		}
	}
	hub := f.hub
	lock(&f.lock) // nobody has it for long, see ownfound
	f.hub, f.owned, f.waits = nil, false, 0
	hub.spokes--
	f.first[0], f.first[1] = f.first[1], nil
	for c := f.first[0]; c != nil; c = c.link[0].next {
		c.link[0], c.link[1] = c.link[1], struct{ next, prev *ownCell }{}
		c.fam = ownFams{f}
		if c.own != nil {
			// If it goes into another hub, the ring for which it has the spoke goes with it, and
			// must not become a part of that hub. See attach.
			c.keeps = true
			c.disown()
		}
		c.n[ownInternal], c.n[ownFromSpoke] = c.n[ownFromSpoke], 0
		c.setroot(f)
	}
	unlock(&f.lock)
	hub.unref(l.gp)
}

// For tests.

// ownmembercount returns the number of claims on a member.
func ownmembercount(word *uintptr) (n int) {
	systemstack(func() {
		if c, root := ownlockcell(word); c != nil {
			n = int(atomic.Loaduintptr(word)&ownMemberMask/ownClaim) + c.n[0] + c.n[1] + c.n[2]
			unlock(&root.lock)
		}
	})
	return n
}

// ownfamilystats returns how many objects have become members at their birth, or could
// not, how many paths lead to a family, or do not count, how many have ended, how many
// families have died, and how many objects stay because they have a finalizer.
//
//go:linkname ownfamilystats
func ownfamilystats() (joined, refused, linked, partly, left, sealed, kept int64) {
	x := &ownCells
	return x.joined.Load(), x.refused.Load(), x.linked.Load(), x.partly.Load(), x.left.Load(), x.sealed.Load(), x.kept.Load()
}

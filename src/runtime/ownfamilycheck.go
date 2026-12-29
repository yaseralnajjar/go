// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership.nogc && goownership.heap && goownership.claims

package runtime

import (
	"internal/runtime/atomic"
	"unsafe"
)

// ownfamilycheck stops the world and compares the counts of all members with their slots.
// It returns the number of members that are alive, and a description of the first fault.
//
//go:linkname ownfamilycheck
func ownfamilycheck() (alive int, fault string) {
	stw := stopTheWorld(stwReadMemStats)
	systemstack(func() { alive, fault = ownfamilycheck1() })
	startTheWorld(stw)
	return alive, fault
}

func ownfamilycheck1() (alive int, fault string) {
	x := &ownCells
	if x.n == 0 {
		return 0, ""
	}
	type counts struct {
		n, perhaps [ownExternal]int
		external   int
		down       bool // a goroutine is going to settle it
		orphan     bool // the same, see ownCell.orphaned
	}
	size := x.n * unsafe.Sizeof(counts{})
	mem := sysAlloc(alignUp(size, physPageSize), &memstats.other_sys, "ownfamilycheck")
	real := unsafe.Slice((*counts)(mem), x.n)
	wrong := func(s string) {
		if fault == "" {
			fault = s
		}
	}
	each := func(f func(c *ownCell)) {
		for id := uintptr(1); id < x.n; id++ {
			c := &x.chunks[id/ownCellChunk][id%ownCellChunk]
			if c.at != 0 && owncellof(atomic.Loaduintptr(c.word())) == c {
				f(c)
			}
		}
	}

	each(func(c *ownCell) {
		if c.state == ownCellShell || c.state == ownCellDone {
			return
		}
		if c.state == ownCellAlive && !c.fam.dead() {
			alive++
		}
		switch {
		case c.fam == (ownFams{}) && c.root != c.alone():
			wrong("root of a member that is alone")
		case c.fam[0] != nil && (c.root != c.fam[0] || c.fam[0].hub != nil):
			wrong("root is not the hub")
		case c.fam[1] != nil && c.root != c.fam[1].hub:
			wrong("root is not the hub of the spoke")
		case c.queued || c.moved || c.nextQueue != nil || c.nextMoved != nil:
			wrong("member is still in a list")
		}
		s := spanOfUnchecked(c.base)
		it := ownpointers(s, s.objIndex(c.base))
		for {
			var addr uintptr
			if it, addr = it.next(c.base + s.elemsize); addr == 0 {
				break
			}
			w := ownfind(*(*uintptr)(unsafe.Pointer(addr)))
			if w == nil || w == c.word() {
				continue
			}
			t := owncellof(atomic.Loaduintptr(w))
			if t == nil {
				continue
			}
			k := ownExternal
			if t.root == c.root {
				k = c.class(t)
			}
			switch {
			case c.state == ownCellTaken:
				// A goroutine is giving up its slots, and has perhaps done so with this one.
				if k != ownExternal {
					real[t.id].perhaps[k]++
				}
			case k == ownExternal:
				real[t.id].external++
			default:
				real[t.id].n[k]++
			}
			for i, up := range c.up {
				if up != nil && c.path[i] == addr && up != t {
					wrong("path leads to another member")
				}
			}
		}
		// The members of a dead family stay in it even if one of their paths ends.
		if c.fam != (ownFams{}) && !c.fam.dead() && c.up != [ownPathMax]*ownCell{} && c.families() != c.fam {
			wrong("families do not follow from the paths")
		}
		for d := c.deps; d != nil; d = d.dep[c.dependent(d)].next {
			if d.root != c.root {
				wrong("dependent has another root")
			}
		}
	})

	for _, gp := range allgs {
		d := &gp.own.downs
		for _, w := range d.words[:d.n] {
			if c := owncellof(*(*uintptr)(unsafe.Pointer(w))); c != nil && c.at == w {
				real[c.id].down = true
			}
		}
		x := &gp.own.orphans
		for _, w := range x.words[:x.n] {
			if c := owncellof(*(*uintptr)(unsafe.Pointer(w))); c != nil && c.at == w {
				real[c.id].orphan = true
			}
		}
		if (d.n != 0 || x.n != 0) && readgstatus(gp) == _Gwaiting {
			wrong("goroutine stops with members that are not settled")
		}
	}

	each(func(c *ownCell) {
		if c.state != ownCellAlive || c.fam.dead() {
			return
		}
		if c.orphan && (!real[c.id].orphan || c.up != [ownPathMax]*ownCell{}) {
			wrong("nobody remembers an orphan")
		}
		external := int(atomic.Loaduintptr(c.word()) & ownMemberMask / ownClaim)
		if counted := c.counted.Load(); external != 0 && !counted || external == 0 && counted && !real[c.id].down {
			wrong("external claims are not settled")
		}
		more := 0 // slots with an internal class that are counted as external
		for k, n := range c.n {
			if n < 0 || n > real[c.id].n[k]+real[c.id].perhaps[k] {
				if fault == "" {
					print("member ", c.id, " class ", k, " has ", n, ", slots ", real[c.id].n[k], " perhaps ", real[c.id].perhaps[k],
						", external ", external, "/", real[c.id].external, " known ", c.known, " bag ", c.bag, " more ", c.more, " loose ", c.loose, "\n")
					print("  n ", c.n[0], " ", c.n[1], " ", c.n[2], " hub ", c.fam[0], " spoke ", c.fam[1], " root ", c.root, "\n")
					each(func(s *ownCell) {
						s.slots(s.root, func(t *ownCell) {
							if t == c {
								print("  from ", s.id, " state ", s.state, " known ", s.known, " bag ", s.bag, " class ", s.class(t), " hub ", s.fam[0], " spoke ", s.fam[1], " dead ", s.fam.dead(), "\n")
							}
						})
					})
				}
				wrong("more internal claims than slots")
			}
			more += max(0, real[c.id].n[k]-n)
		}
		if external < real[c.id].external+more {
			wrong("fewer external claims than slots")
		}
	})

	// The sums of the families.
	each(func(c *ownCell) {
		for i, f := range c.fam {
			if f == nil || f.dead || f.first[i] != c {
				continue // once for each family
			}
			size, roots, both, ext, in, out := 0, 0, 0, 0, 0, 0
			for m := c; m != nil; m = m.link[i].next {
				size++
				if i == 1 && m.fam[0] != nil {
					both++
				}
				if m.up == [ownPathMax]*ownCell{} {
					roots++
				}
				if m.counted.Load() {
					ext++
				}
				if i == 1 {
					in += m.n[ownFromHub]
					if m.fam[0] != nil {
						out += m.n[ownFromSpoke]
					}
				}
			}
			if (ext != f.ext || in != f.in || out != f.out) && f.refs > size {
				// Those that are dying with the hub are in no list any more, but others can
				// still have claims on them.
				ext, in, out = 0, 0, 0
				each(func(m *ownCell) {
					if m.fam[i] == f && m.counted.Load() {
						ext++
					}
					if m.fam[1] == f {
						in += m.n[ownFromHub]
						if m.fam[0] != nil {
							out += m.n[ownFromSpoke]
						}
					}
				})
			}
			if roots != f.roots {
				wrong("number of members without paths")
			}
			if both != f.both {
				wrong("number of members of a spoke in its hub")
			}
			if i == 1 && f.waits != 0 && !f.listed && f.size <= ownFamilyMerge && f.canleave() {
				wrong("nobody looks at a path that waits")
			}
			if size != f.size || ext != f.ext || in != f.in || out != f.out || f.refs < size {
				if fault == "" {
					print("family ", f, " hub ", f.hub, " late ", f.late, " spokes ", f.spokes, " refs ", f.refs,
						", size ", f.size, "/", size, " ext ", f.ext, "/", ext, " in ", f.in, "/", in, " out ", f.out, "/", out, "\n")
				}
				wrong("sums of a family")
			}
			if f.lends != (i == 1 && f.ext > 0 && f.out > 0) {
				wrong("spoke does not keep its hub")
			}
			if f.ext == 0 && f.live == 0 && f.in == 0 {
				wrong("family should be dead")
			}
		}
	})
	sysFree(mem, alignUp(size, physPageSize), &memstats.other_sys)
	return alive, fault
}

// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package lifetime

import (
	"fmt"
	"strings"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// A Graph is the control flow of one function as a sequence of steps in
// evaluation order. It is made of ordered IR, see Lower, which says nothing
// about where a failing operation continues. Here that is explicit.
//
// Only words that can refer to other storage are represented. A step
// that computes a number appears only if it can panic or reads storage
// through a pointer.
type Graph struct {
	Fn     *ir.Func
	Slots  []*Slot
	Sites  []*Site
	Blocks []*Block

	Entry  *Block
	Fail   *Block // successor of every event that fails
	Caught *Block // returns after a deferred call has stopped a panic, or nil

	Inputs  []Ref // closure context, if any, then receiver and parameters
	Results []Ref
	Global  slotID // always holds a pointer to all package-level storage

	// Untyped is set if an unsafe.Pointer is converted to a pointer, or
	// unsafe.Slice is called. The type of a word then does not limit what
	// it refers to. The solver sets it too, for a call that may pass on
	// the result of such a conversion.
	Untyped bool

	// Recasts is set if a pointer to storage that can lead to a map is
	// converted to unsafe.Pointer, or the other way around. Then the function
	// may take a map for something else. See recast.go.
	Recasts bool

	Recovers bool // set if the function calls recover

	returns []position // of the return statements
	tail    ir.Node    // a call that ends the function, or nil

	layouts *layouts
	context *layout // the captures, if the function has any
}

type slotID int32
type siteID int32

const (
	noSlot slotID = -1
	noSite siteID = -1

	unknownOffset int32 = -1
)

type slotKind uint8

const (
	slotLocal slotKind = iota
	slotInput
	slotResult
	slotTemp
	slotDefer // the function value or an argument of a defer statement
	slotGlobal
)

// A Slot is storage in the frame: a variable or a temporary.
type Slot struct {
	Name     *ir.Name // nil for a temporary
	Kind     slotKind
	typ      *types.Type // of a temporary
	words    *layout
	declared bool   // has a declaration in the body, and is undefined before it
	variable siteID // the site for a variable whose address is taken, or noSite
}

type siteKind uint8

const (
	siteNew siteKind = iota
	siteLiteral
	siteMake
	siteAppend
	siteString
	siteClosure
	siteMethodValue
	siteBox
	siteVariable
	siteCall
)

var siteKindNames = [...]string{
	siteNew:         "new",
	siteLiteral:     "composite literal",
	siteMake:        "make",
	siteAppend:      "append",
	siteString:      "string or byte conversion",
	siteClosure:     "closure",
	siteMethodValue: "method value",
	siteBox:         "interface value",
	siteVariable:    "variable",
	siteCall:        "call result",
}

func (k siteKind) String() string { return siteKindNames[k] }

// A Site is a place in the program that creates storage.
type Site struct {
	Kind  siteKind
	Node  ir.Node
	Type  *types.Type // of a word that refers to the storage
	mixed bool        // that word stands for all words of a large result, see layout
	words *layout
	many  bool     // the elements of the storage share words
	maybe bool     // the program may use the storage of an operand instead
	frame bool     // the storage is always in the frame
	fn    *ir.Func // the body of a closure or method value, if it is known
}

// A Ref names a range of words in a slot.
type Ref struct {
	Slot slotID
	Off  int32
	N    int32
}

var none = Ref{Slot: noSlot}

type Op uint8

const (
	OpInvalid Op = iota
	OpAlloc      // Dst = address of new storage from Site
	OpAddr       // Dst = address of slot Src
	OpFunc       // Dst = function Fn, which captures nothing
	OpCopy       // Dst = Src; Src may be none for the zero value
	OpShift      // Dst = Src advanced by Off words
	OpUnbox      // Dst = value of type Type held in interface Src, or Src itself if Type is an interface
	OpLoad       // Dst = words at Off in the storage Ptr refers to
	OpStore      // words at Off in the storage Ptr refers to = Src
	OpUse        // the storage Ptr refers to is examined
	OpCheck      // may panic
	OpCall       // Call
	OpGo         // start a goroutine that has Call.Fun and Call.Args
	OpDefer      // register function value Src in Dst
	OpExpose     // Src escapes the analysis for reason Cause
	OpDecl       // the variable Slots[0] comes into existence, zeroed
	OpEnd        // the scope of Slots ends
	OpReturn     // leave the function, returning the result slots
	OpUnwind     // leave the function because of a panic
)

var opNames = [...]string{
	OpInvalid: "invalid", OpAlloc: "alloc", OpAddr: "addr", OpFunc: "func", OpCopy: "copy",
	OpShift: "shift", OpUnbox: "unbox", OpLoad: "load", OpStore: "store", OpUse: "use",
	OpCheck: "check", OpCall: "call", OpGo: "go", OpDefer: "defer", OpExpose: "expose",
	OpDecl: "decl", OpEnd: "end", OpReturn: "return", OpUnwind: "unwind",
}

func (op Op) String() string { return opNames[op] }

// An Event is one evaluation step.
type Event struct {
	Op    Op
	Fail  bool // may panic, before it has any effect unless it is a call
	Weak  bool // the words written stand for several, of which one changes
	Part  bool // the words read stand for several, of which one is read
	Maybe bool // depending on a value, the step does nothing
	Move  bool // Src gives up responsibility for what it refers to
	Lend  bool // the storage written does not become responsible for what Src refers to
	Dst   Ref
	Src   Ref
	Ptr   Ref // a single word
	Off   int32
	Node  ir.Node
	Index ir.Node // what selects the element of an array, slice or map that the step is about
	Elem  int32   // position in the list of Index, if that is a literal
	Site  siteID
	Type  *types.Type
	Fn    *ir.Func // nil if it is not known
	Call  *Call
	Slots []slotID
	Cause cause
	At    position
}

// A position is where code that has to run directly after an event can go: in
// front of the element of List with the given index, or at its end. That is
// after the whole statement that the event belongs to. For what happens on
// entry to the body of a loop or of a case, it is at the start of that body. For
// the end of the variables that break and similar statements leave, it is in
// front of that statement.
//
// Some events have no position. One that belongs to the head of a statement
// with a body, such as the condition of a loop, is followed by the body or by
// what comes after the statement, but there is no place that control reaches
// only from there. And any return statement or panic leads to the events that
// end the function.
type position struct {
	List  *ir.Nodes
	Index int
}

// A Call describes the callee and operands of a call, go or deferred call.
type Call struct {
	Static  *ir.Func // statically known callee, or nil
	Iface   bool     // Args[0] is an interface whose method is called
	Fun     Ref      // function value, if Static is nil and Iface is false
	Args    []Ref    // receiver first
	Lent    []Ref    // pointers that Static gets as numbers, only for the call
	Results []Ref
	Sites   [][]siteID // for each word of each result, in case it is fresh
}

// A Block is a sequence of events with one entry.
type Block struct {
	ID     int
	Events []*Event
	Succs  []*Block

	// Branch is the node that decides between successors. A condition
	// that holds takes the first.
	Branch ir.Node

	// Dispatch marks the block that runs deferred calls. All successors
	// but the last run one defer statement's call and come back. The
	// last is taken when no registered call remains.
	Dispatch bool

	// Leaving means that control is on its way out of the function: the
	// block runs deferred calls, or ends the function.
	Leaving bool
}

// whole returns a reference to all words of a slot.
func (g *Graph) whole(id slotID) Ref { return Ref{id, 0, g.Slots[id].words.len()} }

// types returns the types of the words r names.
func (g *Graph) types(r Ref) []*types.Type {
	if r.N == 0 {
		return nil
	}
	return g.Slots[r.Slot].words.words[r.Off : r.Off+r.N]
}

// layout returns the layout of the words r names.
func (g *Graph) layout(r Ref) *layout {
	if r.N == 0 {
		return new(layout)
	}
	return g.Slots[r.Slot].words.part(r.Off, r.N)
}

func (g *Graph) refString(r Ref) string {
	if r.Slot == noSlot {
		return "_"
	}
	s := g.Slots[r.Slot]
	name := fmt.Sprintf("t%d", r.Slot)
	if s.Name != nil {
		name = s.Name.Sym().Name
	} else if s.Kind == slotGlobal {
		name = "globals"
	}
	if r.Off == 0 && r.N == s.words.len() {
		return name
	}
	return fmt.Sprintf("%s[%d:%d]", name, r.Off, r.Off+r.N)
}

// String formats the graph for tests and debugging.
func (g *Graph) String() string {
	var b strings.Builder
	for _, blk := range g.Blocks {
		fmt.Fprintf(&b, "b%d:", blk.ID)
		if blk == g.Entry {
			b.WriteString(" entry")
		}
		if blk == g.Fail {
			b.WriteString(" fail")
		}
		b.WriteByte('\n')
		for _, e := range blk.Events {
			fmt.Fprintf(&b, "\t%s\n", g.eventString(e))
		}
		if blk.Dispatch {
			b.WriteString("\tdispatch")
		} else {
			b.WriteString("\tgoto")
		}
		for _, s := range blk.Succs {
			fmt.Fprintf(&b, " b%d", s.ID)
		}
		b.WriteByte('\n')
	}
	return b.String()
}

func (g *Graph) eventString(e *Event) string {
	s := e.Op.String()
	if e.Dst.Slot != noSlot {
		s = g.refString(e.Dst) + " = " + s
	}
	if e.Ptr.Slot != noSlot {
		s += fmt.Sprintf(" *%s+%d", g.refString(e.Ptr), e.Off)
	}
	if e.Src.Slot != noSlot {
		s += " " + g.refString(e.Src)
	}
	if c := e.Call; c != nil {
		switch {
		case c.Static != nil:
			s += " " + c.Static.Sym().Name
		case c.Iface:
			s += " method"
		default:
			s += " " + g.refString(c.Fun)
		}
		for _, a := range c.Args {
			s += " " + g.refString(a)
		}
		for _, a := range c.Lent {
			s += " lent " + g.refString(a)
		}
		if len(c.Results) != 0 {
			s += " to"
			for _, r := range c.Results {
				s += " " + g.refString(r)
			}
		}
	}
	for _, id := range e.Slots {
		s += " " + g.refString(g.whole(id))
	}
	if e.Weak {
		s += " weak"
	}
	if e.Part {
		s += " part"
	}
	if e.Maybe {
		s += " maybe"
	}
	if e.Fail {
		s += " !"
	}
	return s
}

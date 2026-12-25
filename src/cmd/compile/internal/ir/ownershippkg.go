// Copyright 2020 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ir

import (
	"unique"

	"cmd/compile/internal/types"
)

// OwnershipSignal describes a discarded Done receive. Its deadline
// belongs to the frame. Gate, when present, belongs to the scheduler.
type OwnershipSignal struct {
	Deadline *Name
	Gate     *Name
}

// PackageOwnership holds the facts shared between the unified reader,
// ownership checker, and back end. Each pass populates its maps on demand.
type PackageOwnership struct {
	// OwnershipSignals connects context expansion to worker lifting.
	OwnershipSignals map[*Func]map[*Name]OwnershipSignal

	// OwnershipErrorCodes maps a named scalar error to the messages
	// proved by its local Error method. The empty key is the default.
	OwnershipErrorCodes map[*types.Type]map[string]string

	// OwnershipErrnos holds the target messages consumed from package syscall.
	OwnershipErrnos map[int]string

	// OwnershipGuards records the mutex protecting each accessed region.
	OwnershipGuards map[*Name][]OwnershipGuard
	// OwnershipCellIndices links lifted worker inputs to saved array indices.
	OwnershipCellIndices map[*Name]OwnershipCellIndex
	OwnershipCellOrigins map[*Func][]*Name // local snapshots to recheck before walk
	// OwnershipSharedStorage distinguishes mutable worker storage from static lookup tables.
	OwnershipSharedStorage NameSet
	// OwnershipSequences records the complete write budget for each joined sequence.
	OwnershipSequences []*OwnershipSequence
	// OwnershipShares records transfers between entry locals and guarded worker cells.
	OwnershipShares []*OwnershipShare
	// OwnershipIntrinsics identifies declarations that can only occur
	// as direct calls. The back end must not emit addressable copies.
	OwnershipIntrinsics map[*Func]bool
	// OwnershipLocalReceivers are private synchronization records
	// borrowed for one invocation of a checked method.
	OwnershipLocalReceivers NameSet
	// OwnershipLockRanks strictly increase across nested package mutexes.
	OwnershipLockRanks map[*Name]int
	// OwnershipLockHelpers records the entry lock and loop budget of
	// each function called from another critical section.
	OwnershipLockHelpers map[*Func]OwnershipLockHelper
	// OwnershipStaticRecords identifies read-only pointers to records
	// with static, pointer-free backing storage.
	OwnershipStaticRecords NameSet

	// OwnershipPublished records private values fixed at the end of package initialization.
	OwnershipPublished map[*Name]bool

	OwnershipEpilogues     map[*Func][]OwnershipEpilogue
	OwnershipCallTemps     []OwnershipCallTemp
	OwnershipLocalBorrows  map[*Func]map[*Name]OwnershipLocalBorrow
	OwnershipCursors       map[*Func]map[*Name]OwnershipCursor
	OwnershipSelections    map[*Func]map[*Name]OwnershipSelection
	OwnershipIntervals     map[*Func]map[*SliceExpr]OwnershipInterval
	OwnershipSubdicts      map[*CallExpr]OwnershipSubdict
	OwnershipClosures      map[*Func][]*OwnershipClosure
	OwnershipBorrowEntries map[*Func]*OwnershipClosure
	OwnershipBorrowDrops   map[*Func]map[*Name]*Name

	// OwnershipDepth bounds simultaneously live frames for guarded functions.
	OwnershipDepth map[*Func]uint64

	// OwnershipDrains marks loops that consume a message or break on every iteration.
	OwnershipDrains map[*ForStmt]bool

	// OwnershipSourceNoInline distinguishes source directives from
	// barriers introduced by the ownership transformations.
	OwnershipSourceNoInline map[*Func]bool

	// OwnershipLists records exact-capacity string arrays for the post-escape audit.
	OwnershipLists map[*Func]map[*Name]*AssignStmt

	// OwnershipStorageCaps identifies capacity reads used only to record
	// the size of a new backing allocation.
	OwnershipStorageCaps map[*UnaryExpr]*Name

	// OwnershipSliceMakes preserves the source operation for the post-escape audit.
	OwnershipSliceMakes map[*CallExpr]*MakeExpr

	// OwnershipAppends associates checked growth and acquisition calls with allocation records.
	OwnershipAppends map[*CallExpr]*Name

	// OwnershipSliceSaves associates retained views and deferred arguments with their backing records.
	OwnershipSliceSaves map[*Func]map[*Name]OwnershipSliceSave

	// OwnershipRetainedAppends may grow past an array with a live reader.
	OwnershipRetainedAppends map[*CallExpr]bool

	// OwnershipHeapGrowth disables the local append buffer for promoted
	// fields and for arrays that can be transferred out of the frame.
	OwnershipHeapGrowth map[*CallExpr]bool

	// OwnershipMapArgs tracks synchronous map borrows for validation after ordering.
	OwnershipMapArgs map[*CallExpr][]OwnershipMapArg

	// OwnershipMapKeys records local pointer keys and their lifetime requirements.
	OwnershipMapKeys map[*Name]*OwnershipMapKeys

	// OwnershipNilMaps identifies zero maps that can only be lent for reading.
	OwnershipNilMaps map[*Name]bool

	// OwnershipMapPins binds each lookup requiring a stable payload to
	// its checked table and key. Ordering may convert the key.
	OwnershipMapPins map[*Func]map[*IndexExpr]OwnershipMapPin

	// OwnershipMaps lists local and borrowed maps lowered after ordering.
	OwnershipMaps map[*Func][]*Name

	// OwnershipSummaries records the pointer result and borrow effects of
	// checked functions. The compiler also uses the inferred result while
	// checking local calls, before computing read-only effects.
	OwnershipSummaries map[*Func]OwnershipSummary

	// OwnershipUnwrap binds a pure Unwrap method to its exact receiver field.
	// It conveys no permission to call the method.
	OwnershipUnwrap map[*Func]*types.Field

	// OwnershipStringSnapshots binds a checked snapshot conversion to the
	// source slice that must supply its elements after escape analysis.
	OwnershipStringSnapshots map[*ConvExpr]OwnershipStringSnapshot

	// OwnershipByteViews identifies temporary string and byte slice loans
	// in calls and comparisons. Recheck each use before ordering.
	OwnershipByteViews map[*Func][]OwnershipByteView

	// Only verified concatenations may allocate an owned result.
	OwnershipConcats map[*AddStringExpr]int

	// OwnershipEarlyDrops records early releases of local storage
	// for the post-escape audit of mixed allocation frames.
	OwnershipEarlyDrops map[*Func]map[Node]*Name

	// OwnershipFrameCalls identifies frames and their source acquisitions
	// to recheck after escape analysis. An empty map marks a frame with
	// owners acquired solely through zero declarations and growth.
	OwnershipFrameCalls map[*Func]map[OwnershipResult]OwnershipFrameCall

	// OwnershipViews freezes checked caller-side slice projections until
	// the post-escape allocation audit.
	OwnershipViews map[*CallExpr]OwnershipViewCall

	// OwnershipTemplateCalls binds each replayed call to the exact target
	// named in a dependency's typed body.
	OwnershipTemplateCalls map[*CallExpr]*Func

	// OwnershipPollCalls retains source calls that can propagate a
	// scheduling obligation through a checked library.
	OwnershipPollCalls map[*Func][]*Func

	// OwnershipTemplates identifies source bodies requiring specialization and a new ownership proof in the consuming package.
	OwnershipTemplates map[*Func]bool

	// OwnershipNextTemplate is independent of Funcs. Passes may
	// discard declarations between reads of different templates.
	OwnershipNextTemplate int

	// OwnershipInstances contains private library specializations and
	// fixed-arity copies of variadic interface functions. Only the
	// original source template may be re-exported.
	OwnershipInstances map[*Func]bool

	// OwnershipClosureCalls records lifted calls to returned closures
	// by enclosing function. Escape analysis may eliminate some sites.
	OwnershipClosureCalls map[*Func]map[*CallExpr]*Func

	// OwnershipCallbackOrigins identifies copies of imported templates
	// whose callees can be transitive dependencies of the executable.
	OwnershipCallbackOrigins map[*Func]*Func

	// The unified reader records each private method copy at creation
	// and separately identifies candidate calls. Ownership checks the
	// receiver and original method of each surviving call.
	OwnershipMethodOrigins map[*Func]*Func
	OwnershipMethodCalls   map[*CallExpr]*Func

	// OwnershipStaticFuncs maps immutable package variables to their
	// checked, same-package function declarations.
	OwnershipStaticFuncs map[*Name]*Name

	// OwnershipGenericGlobals records references in retained templates
	// that may have no instantiated body in this package.
	OwnershipGenericGlobals map[string]bool

	// OwnershipUnusedFuncs contains zero-initialized function variables
	// with no storage in this build. Importers must verify all uses.
	OwnershipUnusedFuncs NameSet

	// OwnershipSingletons maps immutable interfaces to named empty structs.
	OwnershipSingletons map[*Name]*types.Type

	// OwnershipSentinels records immutable checked error variables.
	OwnershipSentinels map[*Name]OwnershipSentinel

	// OwnershipFixedLengths holds source lengths until the post-escape factory audit.
	OwnershipFixedLengths map[*Func]int64

	// OwnershipValueWorkers marks direct launch targets with only
	// by-value parameters and no ordinary callers.
	OwnershipValueWorkers map[*Func]bool

	// OwnershipCancel marks private helpers whose last result
	// propagates scheduler cancellation to the calling frame.
	OwnershipCancel map[*Func]bool
}

// OwnershipClosure describes a local function value used only in direct calls.
// Escape analysis still sees the original literal and all of its uses.
type OwnershipClosure struct {
	Name       *Name
	Definition *AssignStmt
	Literal    *ClosureExpr
	Calls      []*CallExpr
	// Captures freezes the ABI order for closures with a borrowed pointer.
	Captures []OwnershipCapture
	// The backend records its result here before the serial object writer runs.
	BorrowSSAError string
}

type OwnershipCapture struct {
	Inner, Outer *Name
	Type         *types.Type
}

// OwnershipSubdict identifies a direct generic call's hidden argument as a
// load from the caller's subdictionary section. The unified reader resolves
// the target and slot together while it still has the dictionary layout.
type OwnershipSubdict struct {
	Argument       Node
	Formal, Target *Name
	Slot           int64
}

// OwnershipLocalBorrow identifies a stack slot, a slice supplying a
// view, or the assignments that select a rebindable pointer's target.
type OwnershipLocalBorrow struct {
	OwnershipSlotBorrow
	Def    *AssignStmt
	Source *Name      // immediate source of a copied stack pointer
	View   *SliceExpr // original array projection, if any
	Slots  map[*AssignStmt]OwnershipSlotBorrow
}

// OwnershipInterval freezes a checked projection until escape analysis.
// A capacity proof cannot justify a subsequent access within length.
type OwnershipInterval struct {
	Bounds    [2]*Name
	Source    *Name
	Low, High Node
	Visible   bool
}

// OwnershipSelection preserves the original bindings of a slice whose
// zero value can reach a use or whose window changes along different paths.
type OwnershipSelection struct {
	Decl    *AssignStmt
	Empty   bool
	Sources map[*AssignStmt]Node
}

// OwnershipCursor records the source and checked changes to a borrowed
// header. A parameter is its own source and has no local definition.
type OwnershipCursor struct {
	Def     *AssignStmt
	Source  *Name
	Initial Node  // copy of a slice projection, or the original source expression
	Length  int64 // proven lower bound at the declaration
	Steps   map[*AssignStmt]*SliceExpr
}

// OwnershipCallTemp identifies a fresh argument that must remain in
// the caller's frame until the checked call returns.
type OwnershipCallTemp struct {
	Call    *CallExpr
	Target  *Func
	Index   int
	Arg     Node
	Storage Node
}

// OwnershipSlotBorrow freezes the selected location across escape analysis.
// With an index, [Lo, Hi) covers the whole containing array. Offset
// locates the selected part within each element of size Stride.
type OwnershipSlotBorrow struct {
	Root           *Name
	Lo, Hi         int64
	Site           *IndexExpr // unique evaluation point for a dynamic selection
	Index          Node       // original operand at Site
	Stride, Offset int64
}

// OwnershipRelease records one direct ownershipFree obligation.
// The byte count is independent of the mutable call operands.
type OwnershipRelease struct {
	Owner *Name
	Bytes int64
}

// OwnershipEpilogue records the staged scalar and the live owners at
// one return. The last owner acquired must be released first.
type OwnershipEpilogue struct {
	Block    *BlockStmt
	Result   *Name
	Releases []OwnershipRelease
}

// OwnershipSentinel is an immutable error. Aliases share the identity
// of the declaration that constructed it, including across imports.
type OwnershipSentinel struct {
	Tag, Text string
}

// OwnershipLength bounds an integer result by the incoming length of
// one parameter. Both positions are zero based. A negative sentinel
// is possible unless every return also proves a lower bound of zero.
type OwnershipLength struct {
	Param, Result int
	MatchByte     int  // one plus the byte parameter equal to input[result] on a successful search
	Strict        bool // result < len(input), otherwise result <= len(input)
	Nonnegative   bool
	OnePast       bool // strict index or -1, so result+1 is a valid endpoint
	Progress      bool // positive on every normal return for a nonempty input
}

// OwnershipErrorMode describes what a caller may observe. A larger
// value permits fewer observations, so joins take the maximum.
type OwnershipErrorMode uint8

const (
	ErrorFull     OwnershipErrorMode = iota // static message and identity
	ErrorMatch                              // nilness and matching against known errors
	ErrorPresence                           // nilness alone
)

// OwnershipSliceResult records independent properties of a fresh slice.
// A full slice expression fixes capacity without fixing length.
type OwnershipSliceResult struct {
	LengthParam int  // one plus the parameter supplying the length, or zero
	ExplicitCap bool // capacity independent of any private growth policy
}

// OwnershipWork estimates the size of a computation for dispatch only.
// Neither estimate is a progress, bounds or ownership proof.
type OwnershipWork struct {
	Work      uint32 // fixed work
	WorkParam int    // one plus the input index including the receiver, or zero
	WorkScale uint32 // work per iteration, byte or element of that input
}

// OwnershipSummary describes a direct call. Result identifies the storage
// returned by the callee. The ownership package defines its encoding.
// Each ReadOnly bit certifies a call-duration borrow that is neither
// written through nor returned.
type OwnershipSummary struct {
	// StaticStatus certifies literal text results of a private frame
	// before unwind lowering rewrites its return values. Never exported.
	StaticStatus bool
	// StaticReceiver requires a read-only record declared by the method's package.
	StaticReceiver bool

	OwnershipWork
	FieldOffset                   uint64 // validated byte offset of a returned field in the first parameter
	Frozen                        bool   // specialized to package-local immutable data
	FrozenRow                     bool   // private lookup returning a row or nil
	Unwinds                       bool   // propagates failure, via nil for a fresh pointer
	RuntimeFault                  byte   // proven runtime panic kind on every failure edge, zero if unknown
	ElementsOnly                  bool   // slice inputs expose only elements and length
	ReceiverElementsOnly          bool   // the buffer in the receiver does not expose spare capacity
	AppendWriter                  bool   // writes the suffix into caller scratch and returns its length
	SchedulesNonempty             bool   // method schedules on every normal return with a nonempty slice argument
	Schedules                     bool   // every normal return passes through the scheduler in a worker executable
	ErrorResult                   bool   // error text and identity tag
	ErrorMode                     OwnershipErrorMode
	Length                        *OwnershipLength
	SliceResults                  []OwnershipSliceResult // indexed by result position
	CountParam                    int                    // one-based slice parameter bounding an int result, nonnegative on success
	CountAllLengths               bool                   // first result in [0,len(p)] even for empty strings or slices
	BoundedRead                   bool                   // first result in [0,len(p)] for a nonempty slice argument
	FiniteRead                    bool                   // repeated calls on an exclusive receiver eventually return a non-nil error
	ProgressRead                  bool                   // a nonempty buffer receives a positive count or a non-nil error
	Result                        uint64
	WordOrder                     uint8           // byte order of a checked fixed-width decoder, or zero
	IntRange                      *OwnershipRange // required interval for an integer or string length
	Stride                        uint64          // minimum destination elements per input element
	MinLength                     uint64          // required length of the first slice parameter
	ViewWithinLen                 bool            // only the returned headers can expose spare capacity
	WritesView                    bool            // the call may write through the source of its returned projection
	View                          OwnershipView   // present only for a returned slice view
	SliceField                    uint64          // one-based field index for a split record result
	SliceLen, SliceCap, ElemBytes uint64          // present only for a fixed slice result
	ReadOnly                      []byte
	ReceiverFields                []byte        // top-level fields accessed through a pointer receiver
	RetainedKeys                  map[int][]int // writable pointer-key map parameter to retained key parameters
}

// OwnershipRange is a closed interval on an argument or its byte length.
// Param counts from zero.
type OwnershipRange struct {
	StringBytes bool // apply the interval to len of a string argument
	Length      int  // one plus the string parameter whose length scales the upper bound, or zero
	Param       int
	Low, High   int64
}

// OwnershipView describes a borrow of one parameter. Constant views
// use -1 for omitted bounds. A dynamic view can guarantee a minimum
// length without identifying the first element of the result.
type OwnershipView struct {
	Source         int    // formal index, including any leading dictionary
	Window         [2]int // one-based ordered bounds within the source length, or both zero
	Low, High, Max int64
	Dynamic        bool
	BoundedTrim    bool
	MaxTrim        int64 // at most this many elements removed from both ends combined
}

// OwnershipResult identifies one acquisition, including when a call
// transfers several independent allocations to its caller.
type OwnershipResult struct {
	Call  *CallExpr
	Index int
}

// OwnershipFrameCall records the binding and the facts used to prove
// slice bounds. Recheck them against the final call after escape analysis.
type OwnershipFrameCall struct {
	LengthSource                   *Name   // actual argument supplying the result length
	Storage                        *Name   // allocation record for a result in a tuple
	SizeGuard                      *IfStmt // optional failure edge before a runtime-sized slice allocation
	EarlyDrop                      Node    // optional release of a displaced record field
	Owner                          *Name
	Callee                         *Func
	SliceLen, SliceCap, SliceField uint64
}

// OwnershipViewCall binds a returned borrow to either a declaration or
// an immediate return. Neither creates an independent drop obligation.
type OwnershipViewCall struct {
	Caller, Callee      *Func
	Tuple               *AssignListStmt // short declaration of borrowed results
	Outputs             []*Name         // indexed by result, nil for discarded and plain values
	Def                 *AssignStmt
	Source, Destination *Name
	Return              *ReturnStmt
	Bounds              OwnershipView
	Interval            [2]Node // checked call operands for Bounds.Window
}

type OwnershipMapPin struct {
	Table *Name
	Key   Node
}

// OwnershipMapKeys distinguishes generated releases from user calls to clear.
// A user may clear a map and then insert another key in the same table.
type OwnershipMapKeys struct {
	Uses  map[*Name]bool // local pointer to whether the table can retain it
	Drops map[*UnaryExpr]bool
}

// OwnershipMapArg binds a synchronous borrow to the exact checked argument
// and callee. Index includes a possible hidden dictionary.
type OwnershipMapArg struct {
	Target *Name
	Map    *Name
	Index  int
}

// OwnershipStringSnapshot identifies a snapshot source and its optional
// allocation record. A borrowed slice has no record of its own.
type OwnershipStringSnapshot struct {
	Source, Storage *Name
}

// StringSnapshotSource checks the element representation before
// binding a conversion and again before lowering the runtime call.
func StringSnapshotSource(v *ConvExpr) bool {
	if v.X == nil || v.X.Type() == nil || !v.X.Type().IsSlice() {
		return false
	}
	elem := v.X.Type().Elem()
	switch v.Op() {
	case OBYTES2STR:
		return types.IdenticalStrict(elem, types.Types[types.TUINT8])
	case ORUNES2STR:
		return types.IdenticalStrict(elem, types.Types[types.TINT32])
	}
	return false
}

// OwnershipByteView records one immediate use and its original operand.
type OwnershipByteView struct {
	Use            Node // *CallExpr, *BinaryExpr, *SwitchStmt or *RangeStmt
	Target         *Func
	Index          int
	Conv           *ConvExpr
	Source         Node
	Base           *Name
	Element        Node // index of a privately owned slice, if any
	Low, High, Max Node
}

// OwnershipSliceSave describes the storage borrowed by a view or deferred argument.
// Registration transfers the current release obligation from Record to Slot.
type OwnershipSliceSave struct {
	Owner, Record, Slot *Name
}

// OwnershipShare identifies the two unguarded accesses to a shared cell
// in one phase, before the first launch and after the final join.
type OwnershipShare struct {
	Loop             *RangeStmt // nil for a single phase in main
	Local, Cell      *Name
	Publish, Acquire *AssignStmt
	Joins            []OwnershipJoin
}

// OwnershipJoin orders access to a shared cell using a complete set of
// receives. Several launches may signal the same completion channel.
type OwnershipJoin struct {
	Channel            *Name
	Launches, Receives []OwnershipEvent
}

// OwnershipEvent follows one operation through scheduler lowering.
// Trips is nil for a single operation or the original range operand.
type OwnershipEvent struct {
	Op, Trips Node
}

// An OwnershipSequence is filled in lock acquisition order. Each launch
// contributes at most its write budget before its private completion.
type OwnershipSequence struct {
	Local, Cell, Count *Name
	Snapshot           *AssignStmt // acquire the actual count with Cell when the budget is inexact
	Writers            []OwnershipWriter
}

type OwnershipWriter struct {
	Func    *Func
	Launch  *GoDeferStmt
	Trips   int64
	PerCall int64         // maximum number of publications per completing path
	Stores  []*AssignStmt // all physical sites, including mutually exclusive arms
}

// OwnershipCellIndex describes a subscript evaluated once when a
// shared address is taken. Origin is the immutable local before any
// worker lifting. Length is the array length. Lo through Hi (inclusive)
// with the given Step describe all possible indices, with Step zero
// for a singleton.
type OwnershipCellIndex struct {
	Origin       *Name
	Length       int64
	Lo, Hi, Step uint64
}

// OwnershipPattern describes a repeated byte region. Each window of
// Width bytes starts Stride bytes after the previous one. A nested
// pattern repeats relative to each window's start. Zero denotes a dense
// region. Intern only the nested patterns so independently reconstructed
// paths remain comparable and a single dimension needs no allocation.
type OwnershipPattern struct {
	Width, Stride uint32
	Inner         unique.Handle[OwnershipPattern]
}

// OwnershipGuard protects a pattern within [Lo, Hi) of a pointer-free
// shared value. Overlapping regions must name the same lock.
type OwnershipGuard struct {
	Lock   *Name
	Lo, Hi int64
	OwnershipPattern
}

// OwnershipLockHelper describes a synchronous, single-section function.
// Trips is the largest product of nested iteration bounds, including calls.
type OwnershipLockHelper struct {
	Lock  *Name
	Trips int64
}

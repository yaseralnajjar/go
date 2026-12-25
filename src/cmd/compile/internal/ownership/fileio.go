// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"encoding/binary"
	"go/constant"
	"io"
	"math"
	"slices"
	"strconv"

	"cmd/compile/internal/base"
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"cmd/internal/objabi"
)

// Linux reserves -1 through -4095 for errors. Keep the message and
// identity in static storage, including for errors unknown to Go.
// A two-byte tag cannot equal a qualified sentinel name or a fresh
// error tag. The offsets and tags are little-endian uint16 values.
const maxErrno = 4095

func errnoTag(n int) string {
	return string(binary.LittleEndian.AppendUint16(nil, uint16(n)))
}

func appendErrno(dst []byte, names map[int]string, n int) []byte {
	if text := names[n]; text != "" {
		return append(dst, text...)
	}
	return strconv.AppendInt(append(dst, "errno "...), int64(n), 10)
}

func packErrnos(names map[int]string) string {
	data := make([]byte, 2*(maxErrno+1))
	for n := 1; n <= maxErrno; n++ {
		binary.LittleEndian.PutUint16(data[2*(n-1):], uint16(len(data)))
		data = binary.LittleEndian.AppendUint16(data, uint16(n))
		data = appendErrno(data, names, n)
		if len(data) > math.MaxUint16 {
			return ""
		}
	}
	binary.LittleEndian.PutUint16(data[2*maxErrno:], uint16(len(data)))
	return string(data)
}

// ExportErrnos records the target's named errors in the private root
// of the checked syscall archive. Importers reconstruct numeric fallback
// messages locally. Never use the host's Errno, even for constants.
func ExportErrnos(names map[int]string) []byte {
	if len(names) == 0 {
		return nil
	}
	data := binary.LittleEndian.AppendUint16([]byte("GoEN"), uint16(len(names)))
	for n := 1; n <= maxErrno; n++ {
		if text := names[n]; text != "" {
			if len(text) > math.MaxUint16 {
				return nil
			}
			data = binary.LittleEndian.AppendUint16(data, uint16(n))
			data = binary.LittleEndian.AppendUint16(data, uint16(len(text)))
			data = append(data, text...)
		}
	}
	return data
}

// ImportErrnos checks the record count and ordering before publishing
// any messages. Do not expand the table in packages that only need a
// constant. Only descriptor producers need the full offset table.
func ImportErrnos(r io.Reader) map[int]string {
	data, err := io.ReadAll(io.LimitReader(r, math.MaxUint16+1))
	if err != nil || len(data) < 6 || len(data) > math.MaxUint16 || string(data[:4]) != "GoEN" {
		return nil
	}
	count := int(binary.LittleEndian.Uint16(data[4:]))
	if count == 0 || count > maxErrno {
		return nil
	}
	names := make(map[int]string, count)
	last := 0
	data = data[6:]
	for range count {
		if len(data) < 4 {
			return nil
		}
		n := int(binary.LittleEndian.Uint16(data))
		size := int(binary.LittleEndian.Uint16(data[2:]))
		data = data[4:]
		if n <= last || n > maxErrno || size == 0 || size > len(data) {
			return nil
		}
		names[n] = string(data[:size])
		last = n
		data = data[size:]
	}
	if len(data) != 0 {
		return nil
	}
	return names
}

// Consume only the generated, private literal tables. Do not elide
// initializers with effects, or a variable another function can read.
// This uses the target's Linux messages even when cross-compiling.
func takeErrnos(pkg *ir.Package) string {
	tables := make(map[*ir.Name]*ir.AssignStmt)
	var names map[int]string
	for _, fn := range pkg.Inits {
		if !fn.IsPackageInit() {
			continue
		}
		for _, n := range fn.Body {
			as, ok := n.(*ir.AssignStmt)
			if !ok || len(as.Init()) != 0 || !constantTable(as.Y) {
				continue
			}
			x, ok := as.X.(*ir.Name)
			if !ok || x.Defn != as || x.Class != ir.PEXTERN || x.Sym().Pkg != types.LocalPkg || x.Addrtaken() || x.Sym().Linkname != "" || x.Embed != nil || !x.Type().IsArray() || x.Type().Elem() != types.Types[types.TSTRING] {
				continue
			}
			switch x.Sym().Name {
			default:
				continue
			case "errors":
				names = make(map[int]string)
				for _, v := range as.Y.(*ir.CompLitExpr).List {
					k, ok := v.(*ir.KeyExpr)
					if !ok || !ir.IsConst(k.Key, constant.Int) || !ir.IsConst(k.Value, constant.String) {
						return ""
					}
					i := ir.Int64Val(k.Key)
					if i <= 0 || i > maxErrno {
						return ""
					}
					names[int(i)] = constant.StringVal(k.Value.Val())
				}
			case "signals":
			}
			tables[x] = as
		}
	}
	if len(names) == 0 {
		return ""
	}
	var visit func(ir.Node) bool
	visit = func(n ir.Node) bool {
		if as, ok := n.(*ir.AssignStmt); ok {
			if x, ok := as.X.(*ir.Name); ok && tables[x] == as {
				return false
			}
		}
		if x, ok := n.(*ir.Name); ok && tables[x] != nil {
			return true
		}
		return ir.DoChildrenWithHidden(n, visit)
	}
	for _, fn := range pkg.Funcs {
		if visit(fn) {
			return ""
		}
	}
	for _, fn := range pkg.Inits {
		if fn.IsPackageInit() {
			fn.Body = slices.DeleteFunc(fn.Body, func(n ir.Node) bool {
				as, ok := n.(*ir.AssignStmt)
				if !ok {
					return false
				}
				x, ok := as.X.(*ir.Name)
				return ok && tables[x] == as
			})
		}
	}
	pkg.Externs = slices.DeleteFunc(pkg.Externs, func(x *ir.Name) bool { return tables[x] != nil })
	table := packErrnos(names)
	if table != "" {
		pkg.OwnershipErrnos = names
	}
	return table
}

// DescriptorOperation reports whether the checked package reserves
// name for a synchronous descriptor operation.
func DescriptorOperation(path, name string) bool {
	return descriptorABI(path, name) != nil
}

func descriptorABI(path, name string) *objabi.OwnershipFD {
	if path != "syscall" && path != "internal/poll" {
		return nil
	}
	for i := range objabi.OwnershipFDs {
		op := &objabi.OwnershipFDs[i]
		if op.Name == name && op.Package() == path {
			return op
		}
	}
	return nil
}

// Raw integer queries stay on the calling thread. Their presence
// cannot establish progress or split a computation into shorter phases.
func schedulesDescriptor(fn *ir.Func) bool {
	sym := fn.Sym()
	if sym.Pkg.Path == "internal/poll" && IOOperation(sym.Pkg.Path, sym.Name) != "" {
		return sym.Name == "pollWait" || sym.Name == "pollNotify"
	}
	op := descriptorABI(sym.Pkg.Path, sym.Name)
	return op != nil && op.Result != objabi.FDRawInt
}

func descriptorOperation(fn *ir.Func) bool {
	return DescriptorOperation(fn.Sym().Pkg.Path, fn.Sym().Name)
}

// Declare the effects before error lowering. Ordinary Go wrappers in
// syscall must see the same checked result as an importing package.
// Install the runtime call only after the result ABI is final.
type fileOperations map[*ir.Func]string

func planFileOperations(pkg *ir.Package, table string) fileOperations {
	if !base.Flag.Std || base.Ctxt.Pkgpath != "syscall" && base.Ctxt.Pkgpath != "internal/poll" {
		return nil
	}
	ops := make(fileOperations)
	for _, fn := range pkg.Funcs {
		if fn.IsPackageInit() || fn.Sym().Pkg != types.LocalPkg {
			continue
		}
		if base.Ctxt.Pkgpath == "syscall" && fn.Sym().Name == "Exit" {
			// The runtime already implements syscall.Exit. Its single
			// scalar argument cannot carry a borrow across termination.
			sig := fn.Type()
			if fn.Body != nil || fn.Sym().Linkname != "" || fn.Pragma != ir.Noescape ||
				sig.Recv() != nil || sig.HasShape() || sig.IsVariadic() || sig.NumResults() != 0 ||
				sig.NumParams() != 1 || sig.Param(0).Type != types.Types[types.TINT] {
				reject(fn, "invalid process exit declaration")
			} else {
				saveSummary(pkg, fn, ir.OwnershipSummary{ReadOnly: []byte{0}})
			}
			continue
		}
		// In syscall every bodyless declaration needs a descriptor contract.
		// internal/poll also has its own scalar scheduler operations.
		system := base.Ctxt.Pkgpath == "syscall" && (len(fn.Body) == 0 || fn.Sym().Name == "errnoText")
		if !system && !descriptorOperation(fn) {
			continue
		}
		target, fact := fileOperation(fn, table)
		if target != "" {
			ops[fn] = target
			if fact.ErrorResult {
				saveSummary(pkg, fn, fact)
			}
		}
	}
	return ops
}

func fileOperation(fn *ir.Func, table string) (string, ir.OwnershipSummary) {
	var fact ir.OwnershipSummary
	sig := fn.Type()
	if fn.Sym().Linkname != "" || len(fn.Body) != 0 ||
		fn.Pragma != ir.Noescape || sig.Recv() != nil || sig.IsVariadic() || sig.HasShape() ||
		table == "" {
		reject(fn, "invalid file operation declaration or error table")
		return "", fact
	}
	for _, p := range sig.Params() {
		x, _ := p.Nname.(*ir.Name)
		if x == nil || ir.IsBlank(x) || x.Curfn != fn || x.Class != ir.PPARAM {
			reject(fn, "missing file operation parameter")
			return "", fact
		}
	}

	name := fn.Sym().Name
	if name == "errnoText" {
		if sig.NumParams() != 1 || sig.Param(0).Type != types.Types[types.TINT] || sig.NumResults() != 1 || sig.Result(0).Type != types.Types[types.TSTRING] {
			reject(fn, "invalid system error declaration")
			return "", fact
		}
		return "ownershipErrnoText", fact
	}
	op := descriptorABI(fn.Sym().Pkg.Path, name)
	if op == nil {
		reject(fn, "unknown descriptor operation")
		return "", fact
	}
	if name == "Fstat" && (sig.NumParams() != 2 || !statPointer(sig.Param(1).Type)) {
		reject(fn, "invalid file status declaration")
		return "", fact
	}
	if !validDescriptorSignature(op, sig) {
		reject(fn, "invalid file buffer or result type for "+op.Package()+"."+name)
		return "", fact
	}
	if op.Result == objabi.FDRawInt {
		return op.Runtime(), fact
	}
	switch name {
	case "RecvStream", "SendStream", "Read", "Write", "Pread", "Pwrite", "EpollWait":
		fact.ElementsOnly = true
		fact.CountParam = 2
	}
	fact.ErrorResult = true
	// Progress analysis relies on a scheduling boundary before every
	// return, including local conversion failures and immediate polls.
	fact.Schedules = true
	return op.Runtime(), fact
}

// Only the explicitly typed buffer, path and stat arguments can
// reference memory. All endpoint control arguments are plain integers.
func validDescriptorSignature(op *objabi.OwnershipFD, sig *types.Type) bool {
	if op.Result == objabi.FDRawInt {
		return len(op.Params) == 0 && sig.NumParams() == 0 && sig.NumResults() == 1 && sig.Result(0).Type == types.Types[types.TINT]
	}
	if sig.NumParams() != len(op.Params) || sig.NumResults() == 0 || sig.Result(sig.NumResults()-1).Type != types.ErrorType {
		return false
	}
	integer := types.Types[types.TINT]
	switch op.Result {
	case objabi.FDStatus:
		if sig.NumResults() != 1 {
			return false
		}
	case objabi.FDInt:
		if sig.NumResults() != 2 || sig.Result(0).Type != integer {
			return false
		}
	case objabi.FDInt64:
		if sig.NumResults() != 2 || sig.Result(0).Type != types.Types[types.TINT64] {
			return false
		}
	case objabi.FDAddress:
		if sig.NumResults() != 2 || !socketResult(sig) {
			return false
		}
	case objabi.FDSocketInfo:
		if sig.NumResults() != 4 || sig.Result(0).Type != integer || sig.Result(1).Type != types.Types[types.TUINT32] || !socketResult(sig) {
			return false
		}
	case objabi.FDPair:
		if sig.NumResults() != 2 || !types.IdenticalStrict(sig.Result(0).Type, types.NewArray(integer, 2)) {
			return false
		}
	default:
		return false
	}
	for i, p := range sig.Params() {
		if !validDescriptorParam(op.Params[i], p.Type) {
			return false
		}
	}
	return true
}

func validDescriptorParam(param objabi.OwnershipFDParam, t *types.Type) bool {
	switch param {
	case objabi.FDWord:
		return t == types.Types[types.TINT]
	case objabi.FDOffset:
		return t == types.Types[types.TINT64]
	case objabi.FDFlags:
		return t == types.Types[types.TUINT32]
	case objabi.FDPath:
		return t == types.Types[types.TSTRING]
	case objabi.FDPosition:
		return types.IdenticalStrict(t, types.NewPtr(types.Types[types.TINT64]))
	case objabi.FDDestination, objabi.FDSource:
		return types.IdenticalStrict(t, types.NewSlice(types.Types[types.TUINT8]))
	case objabi.FDStat:
		return statPointer(t)
	case objabi.FDRlimit, objabi.FDRlimitIn, objabi.FDRusage, objabi.FDSysinfo, objabi.FDUtsname:
		return systemRecord(param, t)
	case objabi.FDInet4, objabi.FDInet6:
		return socketAddress(t, param == objabi.FDInet6)
	case objabi.FDEvent, objabi.FDEvents:
		return epollBuffer(t, param == objabi.FDEvents)
	case objabi.FDSet, objabi.FDDuration, objabi.FDTimeout:
		return descriptorRecord(t, param == objabi.FDSet)
	}
	return false
}

// Linux/amd64 packs each event into twelve bytes. The eight-byte
// user data is opaque to the kernel. Require the exact pointer-free
// syscall layout for both registration and delivery.
func epollBuffer(t *types.Type, vector bool) bool {
	if t.Sym() != nil || vector && !t.IsSlice() || !vector && !t.IsPtr() {
		return false
	}
	s := t.Elem()
	if !s.IsStruct() || s.Sym() == nil || s.Sym().Pkg != types.LocalPkg || s.Sym().Name != "EpollEvent" ||
		s.Size() != 12 || s.HasPointers() || s.NumFields() != 3 {
		return false
	}
	for i, name := range [...]string{"Events", "Fd", "Pad"} {
		f := s.Field(i)
		want := types.Types[types.TINT32]
		if i == 0 {
			want = types.Types[types.TUINT32]
		}
		if f.Sym == nil || f.Sym.Name != name || f.Type != want || f.Offset != int64(4*i) {
			return false
		}
	}
	return true
}

// Linux/amd64 fstat writes 144 bytes, including the reserved suffix.
// Check the target definition before granting a raw kernel write. Even
// a pointer-free replacement can be unsuitable (for example, a bool).
func statPointer(t *types.Type) bool {
	if !t.IsPtr() {
		return false
	}
	s := t.Elem()
	if !s.IsStruct() || s.Sym() == nil || s.Sym().Pkg != types.LocalPkg || s.Sym().Name != "Stat_t" || s.Size() != 144 || s.HasPointers() {
		return false
	}
	fields := s.Fields()
	prefix := [...]types.Kind{
		types.TUINT64, types.TUINT64, types.TUINT64, // Dev, Ino, Nlink
		types.TUINT32, types.TUINT32, types.TUINT32, types.TINT32, // Mode, Uid, Gid, padding
		types.TUINT64, types.TINT64, types.TINT64, types.TINT64, // Rdev, Size, Blksize, Blocks
	}
	if len(fields) != len(prefix)+4 {
		return false
	}
	for i, k := range prefix {
		if fields[i].Type.Kind() != k {
			return false
		}
	}
	for _, f := range fields[len(prefix) : len(fields)-1] {
		ts := f.Type
		if !ts.IsStruct() || ts.NumFields() != 2 || ts.Field(0).Type.Kind() != types.TINT64 || ts.Field(1).Type.Kind() != types.TINT64 {
			return false
		}
	}
	tail := fields[len(fields)-1].Type
	return tail.IsArray() && tail.NumElem() == 3 && tail.Elem().Kind() == types.TINT64
}

// Linux/amd64 uses 16 native 64-bit mask words and a pair of signed
// 64-bit time fields. An equal-size type with pointers or padding is
// not interchangeable with either kernel record.
func descriptorRecord(t *types.Type, mask bool) bool {
	if !t.IsPtr() || t.Sym() != nil {
		return false
	}
	s := t.Elem()
	if !s.IsStruct() || s.Sym() == nil || s.Sym().Pkg != types.LocalPkg || s.HasPointers() {
		return false
	}
	word := types.Types[types.TINT64]
	if mask {
		return s.Sym().Name == "FdSet" && s.Size() == 128 && s.NumFields() == 1 && s.Field(0).Sym.Name == "Bits" &&
			types.IdenticalStrict(s.Field(0).Type, types.NewArray(word, 16))
	}
	return s.Sym().Name == "Timeval" && s.Size() == 16 && s.NumFields() == 2 &&
		s.Field(0).Sym.Name == "Sec" && s.Field(1).Sym.Name == "Usec" && s.Field(0).Type == word && s.Field(1).Type == word
}

// The kernel reads the complete record, including padding. Match the
// target declarations before passing a pointer to a fixed-size leaf.
func socketAddress(t *types.Type, ipv6 bool) bool {
	if !t.IsPtr() || t.Sym() != nil {
		return false
	}
	s := t.Elem()
	if !s.IsStruct() || s.Sym() == nil || s.Sym().Pkg != types.LocalPkg || s.HasPointers() {
		return false
	}
	field := func(i int, name string, want *types.Type) bool {
		f := s.Field(i)
		return f.Sym != nil && f.Sym.Name == name && types.IdenticalStrict(f.Type, want)
	}
	if s.NumFields() < 2 || !field(0, "Family", types.Types[types.TUINT16]) || !field(1, "Port", types.Types[types.TUINT16]) {
		return false
	}
	octet := types.Types[types.TUINT8]
	if ipv6 {
		return s.Sym().Name == "RawSockaddrInet6" && s.Size() == 28 && s.NumFields() == 5 &&
			field(2, "Flowinfo", types.Types[types.TUINT32]) && field(3, "Addr", types.NewArray(octet, 16)) && field(4, "Scope_id", types.Types[types.TUINT32])
	}
	return s.Sym().Name == "RawSockaddrInet4" && s.Size() == 16 && s.NumFields() == 4 &&
		field(2, "Addr", types.NewArray(octet, 4)) && field(3, "Zero", types.NewArray(octet, 8))
}

// File descriptor numbers alone never establish the length of a mask.
// Arbitrary socket options can interpret a value as a record with
// embedded addresses, so require the Linux/amd64 timeout ABI.
var (
	// F_SETFD, F_GETFL and F_SETFL take a scalar third argument.
	// Other fcntl commands may interpret it as a pointer.
	fcntlLimits   = [...]ir.OwnershipRange{{Param: 1, Low: 2, High: 4}}
	selectLimits  = [...]ir.OwnershipRange{{Param: 0, Low: 0, High: 1024}}
	timeoutLimits = [...]ir.OwnershipRange{
		{Param: 1, Low: 1, High: 1},   // SOL_SOCKET
		{Param: 2, Low: 20, High: 21}, // SO_RCVTIMEO or SO_SNDTIMEO
	}
)

func descriptorLimits(fn *ir.Func) []ir.OwnershipRange {
	if fn == nil || fn.Nname == nil || fn.Sym() == nil || fn.Sym().Pkg == nil || fn.Sym().Pkg.Path != "syscall" {
		return nil
	}
	switch fn.Sym().Name {
	case "fcntl":
		return fcntlLimits[:]
	case "Select":
		return selectLimits[:]
	case "SetsockoptTimeval":
		return timeoutLimits[:]
	}
	return nil
}

// Retain the exact operands so that the ordinary contract audit can
// reject indirect calls and substitutions introduced during lowering.
func (c *checker) descriptorBounds(call *ir.CallExpr, fn *ir.Func) {
	limits := descriptorLimits(fn)
	if len(limits) == 0 {
		return
	}
	proof := contractProof{target: fn}
	for i := range limits {
		r := &limits[i]
		if r.Param >= len(call.Args) {
			reject(call, "missing descriptor control argument")
			return
		}
		a := call.Args[r.Param]
		if !c.provesRange(a, r) && !c.provesRange(ir.StaticValue(a), r) {
			reject(call, "syscall."+fn.Sym().Name+" requires argument "+strconv.Itoa(r.Param+1)+" in ["+strconv.FormatInt(r.Low, 10)+", "+strconv.FormatInt(r.High, 10)+"]")
			return
		}
		proof.controls = append(proof.controls, a)
	}
	c.contractCalls[call] = proof
}

func installFileOperation(fn *ir.Func, target string, e *effects, table string) {
	var args ir.Nodes
	for _, p := range fn.Type().Params() {
		args = append(args, p.Nname.(*ir.Name))
	}
	// Specialize each *any or []any to the checked target layout. Escape
	// analysis uses the same borrow contract for the runtime call.
	var subst []*types.Type
	op := objabi.OwnershipFDEntry(target)
	for i, a := range args {
		if !a.Type().IsPtr() && !a.Type().IsSlice() {
			continue
		}
		subst = append(subst, a.Type().Elem())
		if op == nil || i >= len(op.Params) || op.Params[i].Borrow() == objabi.FDNoBorrow {
			reject(fn, "missing descriptor borrow contract")
			return
		}
		if op.Params[i].Borrow() == objabi.FDWritable {
			e.pass(a.(*ir.Name), nil)
		}
	}
	ir.WithFunc(fn, func() {
		fn.Pragma = ir.Nosplit | ir.Noinline
		pos := fn.Pos()
		if op == nil || op.Result != objabi.FDRawInt {
			args.Append(ir.NewString(pos, table))
		}
		call := typecheck.Call(pos, typecheck.LookupRuntime(target, subst...), args, false)
		fn.Body = ir.Nodes{typecheck.Stmt(ir.NewReturnStmt(pos, ir.Nodes{call}))}
	})
}

// A comparison against a constant syscall.Errno examines its numeric
// identity, independently of the error text. Never discard conversion
// operands or infer identity for an arbitrary integer error type.
func errnoConstant(v ir.Node) (string, bool) {
	n, ok := errnoNumber(v)
	if !ok {
		return "", false
	}
	return errnoTag(n), true
}

// A boxed constant and a kernel error share the same identity and
// target message, including when boxed by a direct importer.
func staticErrno(v ir.Node) (text, tag string) {
	pkg := typecheck.Target
	if pkg == nil || pkg.PackageOwnership == nil || pkg.OwnershipErrnos == nil || v.Op() != ir.OCONVIFACE {
		return "", ""
	}
	n, ok := errnoNumber(v)
	if !ok {
		return "", ""
	}
	return string(appendErrno(nil, pkg.OwnershipErrnos, n)), errnoTag(n)
}

func errnoNumber(v ir.Node) (int, bool) {
	if conv, ok := v.(*ir.ConvExpr); ok && conv.Op() == ir.OCONVIFACE && conv.Type() == types.ErrorType && inertValue(conv, nil) {
		v = conv.X
	}
	if !ir.IsConst(v, constant.Int) || len(v.Init()) != 0 {
		return 0, false
	}
	sym := v.Type().Sym()
	if v.Type().Kind() != types.TUINTPTR || sym == nil || sym.Pkg == nil || sym.Pkg.Path != "syscall" || sym.Name != "Errno" {
		return 0, false
	}
	n, ok := constant.Uint64Val(v.Val())
	if !ok || n == 0 || n > maxErrno {
		return 0, false
	}
	return int(n), true
}

// Mirror syscall.Errno.Is for the supported linux/amd64 target.
// ENOTSUP and EOPNOTSUPP have the same value. The compilation host
// may use other numbers. Only the first argument can implement Is.
func errnoMatches(test *ir.BinaryExpr) []string {
	x, tag, _ := errorTest(test)
	if x == nil {
		return nil
	}
	var extra []string
	for _, group := range []struct {
		target string
		codes  []int
	}{
		{"internal/oserror.ErrPermission", []int{13, 1}}, // EACCES, EPERM
		{"internal/oserror.ErrExist", []int{17, 39}},     // EEXIST, ENOTEMPTY
		{"internal/oserror.ErrNotExist", []int{2}},       // ENOENT
		{"errors.ErrUnsupported", []int{38, 95}},         // ENOSYS, ENOTSUP
	} {
		for _, code := range group.codes {
			if x == test.X && tag == group.target {
				extra = append(extra, errnoTag(code))
			}
			if x == test.Y && tag == errnoTag(code) {
				return []string{group.target}
			}
		}
	}
	return extra
}

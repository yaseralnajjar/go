// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/types"
	"cmd/internal/objabi"
)

// systemRecord checks the destination of a synchronous kernel write.
// The size alone is insufficient. The kernel must not overwrite a
// pointer, a bool, or a field with a different meaning. Check every
// target field, including the padding in the generated Linux ABI.
func systemRecord(param objabi.OwnershipFDParam, t *types.Type) bool {
	if !t.IsPtr() || t.Sym() != nil {
		return false
	}
	s := t.Elem()
	if !s.IsStruct() || s.Sym() == nil || s.Sym().Pkg != types.LocalPkg || s.HasPointers() {
		return false
	}
	layout := func(name string, size int64, names []string, fields ...*types.Type) bool {
		if s.Sym().Name != name || s.Size() != size || s.NumFields() != len(names) || len(names) != len(fields) {
			return false
		}
		for i, f := range s.Fields() {
			if f.Sym == nil || f.Sym.Name != names[i] || f.Embedded != 0 || !types.IdenticalStrict(f.Type, fields[i]) {
				return false
			}
		}
		return true
	}
	u64, i64 := types.Types[types.TUINT64], types.Types[types.TINT64]
	switch param {
	case objabi.FDRlimit, objabi.FDRlimitIn:
		return layout("Rlimit", 16, []string{"Cur", "Max"}, u64, u64)
	case objabi.FDUtsname:
		str := types.NewArray(types.Types[types.TINT8], 65)
		return layout("Utsname", 390, []string{"Sysname", "Nodename", "Release", "Version", "Machine", "Domainname"},
			str, str, str, str, str, str)
	case objabi.FDRusage:
		if s.NumFields() < 1 || !descriptorRecord(types.NewPtr(s.Field(0).Type), false) {
			return false
		}
		tv := s.Field(0).Type
		return layout("Rusage", 144, []string{
			"Utime", "Stime", "Maxrss", "Ixrss", "Idrss", "Isrss", "Minflt", "Majflt",
			"Nswap", "Inblock", "Oublock", "Msgsnd", "Msgrcv", "Nsignals", "Nvcsw", "Nivcsw",
		}, tv, tv, i64, i64, i64, i64, i64, i64, i64, i64, i64, i64, i64, i64, i64, i64)
	case objabi.FDSysinfo:
		u16 := types.Types[types.TUINT16]
		pad := types.NewArray(types.Types[types.TUINT8], 4)
		return layout("Sysinfo_t", 112, []string{
			"Uptime", "Loads", "Totalram", "Freeram", "Sharedram", "Bufferram", "Totalswap", "Freeswap",
			"Procs", "Pad", "Pad_cgo_0", "Totalhigh", "Freehigh", "Unit", "X_f", "Pad_cgo_1",
		}, i64, types.NewArray(u64, 3), u64, u64, u64, u64, u64, u64, u16, u16, pad, u64, u64,
			types.Types[types.TUINT32], types.NewArray(types.Types[types.TUINT8], 0), pad)
	}
	return false
}

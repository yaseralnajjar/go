// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership

package runtime

import (
	"internal/cpu"
	"unsafe"
)

// All entry points call this once on g0, before launching threads or
// running package initializers. The environment and option table are
// borrowed only during startup. No argument table or heap is needed.
//
//go:nosplit
//go:noinline
func ownershipInitCPU(envp **byte) {
	level, derive := cpu.OwnershipDetect()
	const key = "GODEBUG="
	for ; *envp != nil; envp = (**byte)(add(unsafe.Pointer(envp), unsafe.Sizeof(*envp))) {
		p := unsafe.Pointer(*envp)
		i := 0
		for i < len(key) && *(*byte)(p) == key[i] {
			i++
			p = add(p, 1)
		}
		if i == len(key) {
			var n int
			for *(*byte)(add(p, uintptr(n))) != 0 {
				n++
			}
			s := stringStruct{p, n}
			ownershipCPUOptions(*(*string)(unsafe.Pointer(&s)), level)
			break
		}
	}
	if derive {
		cpu.OwnershipDerive()
	}
	if cpu.X86.HasAVX {
		memmoveBits |= avxSupported
	}
}

// Process fields in source order, then check the last setting for
// each optional feature against the hardware. This mirrors
// internal/cpu.processOptions without allocating or calling print.
//
//go:nosplit
//go:noinline
func ownershipCPUOptions(env string, level int32) {
	for env != "" {
		var field string
		field, env, _ = ownershipCutByte(env, ',')
		if len(field) < 4 || field[:4] != "cpu." {
			continue
		}
		key, value, ok := ownershipCutByte(field[4:], '=')
		if !ok {
			ownershipWrite("GODEBUG: no value specified for \"")
			ownershipWrite(field)
			ownershipWrite("\"\n")
			continue
		}
		if value != "on" && value != "off" {
			ownershipWrite("GODEBUG: value \"")
			ownershipWrite(value)
			ownershipWrite("\" not supported for cpu option \"")
			ownershipWrite(key)
			ownershipWrite("\"\n")
			continue
		}
		all := key == "all"
		found := all
		for j := range cpu.OwnershipOptions {
			o := &cpu.OwnershipOptions[j]
			if o.Required != 0 && level >= o.Required {
				continue
			}
			if all || o.Name == key {
				o.Specified = true
				o.Enable = value == "on"
				found = true
			}
		}
		if !found {
			ownershipWrite("GODEBUG: unknown cpu feature \"")
			ownershipWrite(key)
			ownershipWrite("\"\n")
		}
	}
	for i := range cpu.OwnershipOptions {
		o := &cpu.OwnershipOptions[i]
		if o.Specified {
			if o.Enable && !*o.Feature {
				ownershipWrite("GODEBUG: can not enable \"")
				ownershipWrite(o.Name)
				ownershipWrite("\", missing CPU support\n")
				continue
			}
			*o.Feature = o.Enable
		}
	}
}

//go:nosplit
func ownershipCutByte(s string, sep byte) (string, string, bool) {
	for i := 0; i < len(s); i++ {
		if s[i] == sep {
			return s[:i], s[i+1:], true
		}
	}
	return s, "", false
}

// Copyright 2015 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package objabi

import (
	"fmt"
	"strings"

	"internal/buildcfg"
)

const (
	ElfRelocOffset   = 256
	MachoRelocOffset = 2048    // reserve enough space for ELF relocations
	GlobalDictPrefix = ".dict" // prefix for names of global dictionaries
)

// HeaderString returns the toolchain configuration string written in
// Go object headers. This string ensures we don't attempt to import
// or link object files that are incompatible with each other. This
// string always starts with "go object ".
func HeaderString() string {
	archExtra := ""
	if k, v := buildcfg.GOGOARCH(); k != "" && v != "" {
		archExtra = " " + k + "=" + v
	}
	return fmt.Sprintf("go object %s %s %s%s X:%s\n",
		buildcfg.GOOS, buildcfg.GOARCH,
		buildcfg.Version, archExtra,
		strings.Join(buildcfg.Experiment.Enabled(), ","))
}

// OwnershipBootstrapPrefix identifies private archives used solely to
// compile the runtime. No code or state from them may survive deadcode.
const OwnershipBootstrapPrefix = "runtime/ownershipbootstrap/"

// CheckOwnershipTarget checks the target of the executable, which may
// differ from the host running the tools. The driver must check before
// selecting runtime sources. Direct tool invocations check independently.
func CheckOwnershipTarget(goos, goarch string) error {
	if goos != "linux" || goarch != "amd64" {
		return fmt.Errorf("requires linux/amd64, got %s/%s", goos, goarch)
	}
	if buildcfg.GOAMD64 < 1 || buildcfg.GOAMD64 > 4 {
		return fmt.Errorf("requires GOAMD64 v1 through v4, got v%d", buildcfg.GOAMD64)
	}
	return nil
}

// A signed monotonic clock reading supplied by the runtime in ordinary
// builds. The checked compiler and linker agree on a private entry.
const (
	OwnershipClockPackage = "crypto/internal/fips140deps/time"
	OwnershipClockSymbol  = OwnershipClockPackage + ".monoTime·ownership"
)

// OwnershipCPURecord reports which internal/cpu records are initialized
// by runtime startup and immutable throughout checked execution.
func OwnershipCPURecord(name string) bool {
	switch name {
	case "X86", "ARM", "ARM64", "Loong64", "MIPS64X", "PPC64", "RISCV64", "S390X":
		return true
	}
	return false
}

// OwnershipVersion identifies the checked calling and reclamation contract.
// A change to the meaning of an export summary also requires a new link header.
const OwnershipVersion = 213

// OwnershipLinkHeader identifies compiler code that requires checked startup
// and the ownership linker's reachability checks. Export data keeps the
// ordinary header so imports can be read before checking the link graph.
func OwnershipLinkHeader() string {
	return fmt.Sprintf("%s ownership-v%d\n", strings.TrimSuffix(HeaderString(), "\n"), OwnershipVersion)
}

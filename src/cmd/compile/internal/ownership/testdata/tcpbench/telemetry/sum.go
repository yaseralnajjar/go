// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Package telemetry aggregates unsigned counters by measurement unit.
package telemetry

import "reflect"

// Sum includes all the unsigned fields tagged with the requested unit.
func Sum(record any, unit string) uint64 {
	t := reflect.TypeOf(record)
	v := reflect.ValueOf(record)
	var total uint64
	for i := 0; i < t.NumField(); i++ {
		if t.Field(i).Tag.Get("unit") == unit {
			total += v.Field(i).Uint()
		}
	}
	return total
}

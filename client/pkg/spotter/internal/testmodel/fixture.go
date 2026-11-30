// Package testmodel generates a synthetic OQMW parser fixture from constants.
// It has no training data or learned weights and is used solely by tests.
package testmodel

import (
	"encoding/binary"
	"math"
)

// Bytes generates the complete OQMW v1 format with a few nonzero coefficients
// to exercise the runtime. The caller receives a fresh buffer.
func Bytes() []byte {
	data := make([]byte, 40970)
	copy(data, "OQMW")
	copy(data[4:], []byte{1, 0, 1, 0, 40, 0, 64, 0, 5, 6, 3, 5, 7, 1, 2, 3, 4, 6})
	binary.LittleEndian.PutUint32(data[22:], math.Float32bits(0.05))
	data[22+64*4+4] = 4
	binary.LittleEndian.PutUint32(data[len(data)-128*4-4:], math.Float32bits(0.5))
	binary.LittleEndian.PutUint32(data[len(data)-4:], math.Float32bits(2))
	return data
}

package keys

const materialLen = 32

// Material holds the 32-byte account key material input to the database KDF.
type Material struct {
	bytes [materialLen]byte
}

// MaterialFromBytes wraps raw 32-byte material.
func MaterialFromBytes(b [materialLen]byte) *Material {
	m := &Material{}
	copy(m.bytes[:], b[:])
	return m
}

// Bytes returns the material for KDF input.
func (m *Material) Bytes() *[32]byte { return &m.bytes }

// Wipe zeroes the material in memory.
func (m *Material) Wipe() {
	if m != nil {
		clear(m.bytes[:])
	}
}

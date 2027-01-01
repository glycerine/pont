package selfcert

//go:generate greenpack -unexported

// hybridSigWire is the greenpack wire form of a composite
// (hybrid) signature over a message: both halves must verify.
type hybridSigWire struct {
	// MLDSA87 is the ML-DSA-87 signature (4627 bytes).
	MLDSA87 []byte `zid:"0"`

	// P521 is the ECDSA P-521 signature as fixed-width
	// r || s, each a 66-byte big-endian integer (132 bytes).
	P521 []byte `zid:"1"`
}

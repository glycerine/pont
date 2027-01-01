package selfcert

//go:generate greenpack -unexported

// tlsProofWire is the greenpack payload of a post-handshake
// TLS P-521 proof of possession (see tlsproof.go).
type tlsProofWire struct {
	// P521 is the ECDSA P-521 signature as fixed-width
	// r || s, each a 66-byte big-endian integer (132 bytes).
	P521 []byte `zid:"0"`
}

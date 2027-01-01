package selfcert

//go:generate greenpack -unexported

// hybridKeyWire is the greenpack payload of a hybrid private
// key file (inside a "RPC25519 HYBRID PRIVATE KEY" PEM block,
// itself optionally Argon2id/AES-GCM encrypted).
type hybridKeyWire struct {
	// MLDSA87Seed is the 32-byte ML-DSA-87 private key seed (FIPS 204).
	MLDSA87Seed []byte `zid:"0"`

	// P521D is the P-521 private scalar as a fixed-width
	// 66-byte big-endian integer (SEC 1 raw format).
	P521D []byte `zid:"1"`
}

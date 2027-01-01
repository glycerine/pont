package selfcert

import (
	"crypto/mldsa"
	"fmt"
)

// ML-DSA-87 helpers. ML-DSA-87 (FIPS 204, NIST security
// category 5) is the primary half of every hybrid identity;
// see hybrid.go for the ML-DSA-87 + P-521 composite.

// GenerateMLDSA87Key returns a fresh ML-DSA-87 private key.
func GenerateMLDSA87Key() (*mldsa.PrivateKey, error) {
	return mldsa.GenerateKey(mldsa.MLDSA87())
}

// AsMLDSA87PrivateKey asserts that key (typically
// from x509.ParsePKCS8PrivateKey) is an ML-DSA-87 private key.
func AsMLDSA87PrivateKey(key any) (*mldsa.PrivateKey, error) {
	priv, ok := key.(*mldsa.PrivateKey)
	if !ok {
		return nil, fmt.Errorf("not an ML-DSA private key, but: %T", key)
	}
	if params := priv.PublicKey().Parameters(); params != mldsa.MLDSA87() {
		return nil, fmt.Errorf("not an ML-DSA-87 private key, but: %v", params)
	}
	return priv, nil
}

// AsMLDSA87PublicKey asserts that key (typically
// an x509.Certificate.PublicKey) is an ML-DSA-87 public key.
func AsMLDSA87PublicKey(key any) (*mldsa.PublicKey, error) {
	pub, ok := key.(*mldsa.PublicKey)
	if !ok {
		return nil, fmt.Errorf("not an ML-DSA public key, but: %T", key)
	}
	if params := pub.Parameters(); params != mldsa.MLDSA87() {
		return nil, fmt.Errorf("not an ML-DSA-87 public key, but: %v", params)
	}
	return pub, nil
}

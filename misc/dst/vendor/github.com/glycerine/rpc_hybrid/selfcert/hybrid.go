package selfcert

// Hybrid post-quantum + classical certificates.
//
// Every certificate we issue carries two public keys and
// two CA signatures, so that an attacker must break BOTH
// ML-DSA-87 (FIPS 204, post-quantum, NIST category 5) AND
// ECDSA P-521 with SHA-512 (FIPS 186-5, classical) to forge one.
//
// Format: ITU-T X.509 (10/2019) "alternative" extensions,
// also known as Catalyst hybrid certificates:
//
//   - The ordinary X.509 subjectPublicKeyInfo is the ML-DSA-87 key,
//     and the ordinary certificate signature is the issuer's
//     ML-DSA-87 signature. Go's crypto/x509 and crypto/tls
//     understand and verify this primary half natively.
//
//   - subjectAltPublicKeyInfo  (2.5.29.72) holds the P-521 key.
//   - altSignatureAlgorithm    (2.5.29.73) is ecdsa-with-SHA512.
//   - altSignatureValue        (2.5.29.74) is the issuer's P-521
//     signature over the preTBSCertificate.
//
// The preTBSCertificate is the DER TBSCertificate with
// (a) the "signature" AlgorithmIdentifier field omitted, and
// (b) the altSignatureValue extension omitted; everything else,
// including the other two alternative extensions, is kept
// byte-for-byte. This is the construction used by
// Bouncy Castle and described in X.509 (2019) clause 7.2.2.
//
// All three alternative extensions must be present
// exactly once, and must be non-critical.
// No other key types or algorithms are created or accepted.

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/mldsa"
	"crypto/rand"
	"crypto/sha512"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/binary"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"

	"golang.org/x/crypto/cryptobyte"
	cbasn1 "golang.org/x/crypto/cryptobyte/asn1"
)

var (
	OIDSubjectAltPublicKeyInfo = asn1.ObjectIdentifier{2, 5, 29, 72}
	OIDAltSignatureAlgorithm   = asn1.ObjectIdentifier{2, 5, 29, 73}
	OIDAltSignatureValue       = asn1.ObjectIdentifier{2, 5, 29, 74}
	OIDECDSAWithSHA512         = asn1.ObjectIdentifier{1, 2, 840, 10045, 4, 3, 4}
)

// HybridKeyTypeName names the one (composite) key type we use.
const HybridKeyTypeName = "mldsa87-p521"

func isAltOID(oid asn1.ObjectIdentifier) bool {
	return oid.Equal(OIDSubjectAltPublicKeyInfo) ||
		oid.Equal(OIDAltSignatureAlgorithm) ||
		oid.Equal(OIDAltSignatureValue)
}

// ======================= keys =======================

// HybridPrivateKey is a node's or CA's private identity:
// an ML-DSA-87 key and a P-521 ECDSA key.
type HybridPrivateKey struct {
	MLDSA87 *mldsa.PrivateKey
	P521    *ecdsa.PrivateKey
}

// HybridPublicKey is the public half of a HybridPrivateKey.
type HybridPublicKey struct {
	MLDSA87 *mldsa.PublicKey
	P521    *ecdsa.PublicKey
}

// GenerateHybridKey makes a fresh ML-DSA-87 + P-521 key pair.
func GenerateHybridKey() (*HybridPrivateKey, error) {
	ml, err := GenerateMLDSA87Key()
	if err != nil {
		return nil, fmt.Errorf("generating ML-DSA-87 key: %w", err)
	}
	ec, err := ecdsa.GenerateKey(elliptic.P521(), rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("generating P-521 key: %w", err)
	}
	return &HybridPrivateKey{MLDSA87: ml, P521: ec}, nil
}

func (k *HybridPrivateKey) validate() error {
	if k == nil || k.MLDSA87 == nil || k.P521 == nil {
		return errors.New("incomplete hybrid private key")
	}
	if _, err := AsMLDSA87PrivateKey(k.MLDSA87); err != nil {
		return err
	}
	if _, err := AsP521PrivateKey(k.P521); err != nil {
		return err
	}
	return nil
}

// Public returns the public half.
func (k *HybridPrivateKey) Public() *HybridPublicKey {
	return &HybridPublicKey{
		MLDSA87: k.MLDSA87.PublicKey(),
		P521:    &k.P521.PublicKey,
	}
}

func (p *HybridPublicKey) validate() error {
	if p == nil || p.MLDSA87 == nil || p.P521 == nil {
		return errors.New("incomplete hybrid public key")
	}
	if _, err := AsMLDSA87PublicKey(p.MLDSA87); err != nil {
		return err
	}
	if _, err := AsP521PublicKey(p.P521); err != nil {
		return err
	}
	return nil
}

// Equal reports whether both halves are equal.
func (p *HybridPublicKey) Equal(o *HybridPublicKey) bool {
	if p == nil || o == nil || p.MLDSA87 == nil || o.MLDSA87 == nil ||
		p.P521 == nil || o.P521 == nil {
		return false
	}
	return p.MLDSA87.Equal(o.MLDSA87) && p.P521.Equal(o.P521)
}

// Fingerprint is SHA-512 over a domain-separation label and
// the length-prefixed DER SubjectPublicKeyInfo of each half.
// It is the stable identity of a hybrid key (used in the
// known_{client,server}_keys TOFU files).
func (p *HybridPublicKey) Fingerprint() ([64]byte, error) {
	if err := p.validate(); err != nil {
		return [64]byte{}, err
	}
	mlSPKI, err := x509.MarshalPKIXPublicKey(p.MLDSA87)
	if err != nil {
		return [64]byte{}, err
	}
	ecSPKI, err := x509.MarshalPKIXPublicKey(p.P521)
	if err != nil {
		return [64]byte{}, err
	}
	h := sha512.New()
	h.Write([]byte("rpc_hybrid hybrid key fingerprint v1: " + HybridKeyTypeName))
	var n [8]byte
	binary.BigEndian.PutUint64(n[:], uint64(len(mlSPKI)))
	h.Write(n[:])
	h.Write(mlSPKI)
	binary.BigEndian.PutUint64(n[:], uint64(len(ecSPKI)))
	h.Write(n[:])
	h.Write(ecSPKI)
	var out [64]byte
	copy(out[:], h.Sum(nil))
	return out, nil
}

// AsP521PrivateKey asserts that key is a P-521 ECDSA private key.
func AsP521PrivateKey(key any) (*ecdsa.PrivateKey, error) {
	priv, ok := key.(*ecdsa.PrivateKey)
	if !ok || priv == nil {
		return nil, fmt.Errorf("not an ECDSA private key, but: %T", key)
	}
	if priv.Curve != elliptic.P521() {
		return nil, fmt.Errorf("not a P-521 private key, but curve: %v", priv.Curve.Params().Name)
	}
	return priv, nil
}

// AsP521PublicKey asserts that key is a P-521 ECDSA public key.
func AsP521PublicKey(key any) (*ecdsa.PublicKey, error) {
	pub, ok := key.(*ecdsa.PublicKey)
	if !ok || pub == nil {
		return nil, fmt.Errorf("not an ECDSA public key, but: %T", key)
	}
	if pub.Curve != elliptic.P521() {
		return nil, fmt.Errorf("not a P-521 public key, but curve: %v", pub.Curve.Params().Name)
	}
	return pub, nil
}

// HybridPrivateKeyPEMType is the PEM block type of a hybrid private key file.
const HybridPrivateKeyPEMType = "RPC25519 HYBRID PRIVATE KEY"

// MarshalHybridPrivateKeyPEM encodes k as one PEM block of type
// HybridPrivateKeyPEMType whose bytes are the greenpack
// hybridKeyWire: the ML-DSA-87 seed and the raw P-521 scalar.
func MarshalHybridPrivateKeyPEM(k *HybridPrivateKey) ([]byte, error) {
	if err := k.validate(); err != nil {
		return nil, err
	}
	d, err := k.P521.Bytes()
	if err != nil {
		return nil, fmt.Errorf("P-521 private key: %w", err)
	}
	w := hybridKeyWire{MLDSA87Seed: k.MLDSA87.Bytes(), P521D: d}
	b, err := w.MarshalMsg(nil)
	if err != nil {
		return nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: HybridPrivateKeyPEMType, Bytes: b}), nil
}

// ParseHybridPrivateKeyPEM is the strict inverse of
// MarshalHybridPrivateKeyPEM: exactly one header-less
// HybridPrivateKeyPEMType block, nothing else but surrounding
// whitespace, and a canonical greenpack payload.
func ParseHybridPrivateKeyPEM(data []byte) (*HybridPrivateKey, error) {
	rest := bytes.TrimLeft(data, " \t\r\n")
	if !bytes.HasPrefix(rest, []byte("-----BEGIN ")) {
		return nil, errors.New("hybrid private key: unexpected data outside of the PEM block")
	}
	b, rest := pem.Decode(rest)
	if b == nil {
		return nil, errors.New("hybrid private key: malformed PEM block")
	}
	if b.Type != HybridPrivateKeyPEMType {
		return nil, fmt.Errorf("hybrid private key: unexpected PEM block type %q, want %q", b.Type, HybridPrivateKeyPEMType)
	}
	if len(b.Headers) != 0 {
		return nil, errors.New("hybrid private key: unexpected PEM headers")
	}
	if len(bytes.TrimSpace(rest)) != 0 {
		return nil, errors.New("hybrid private key: unexpected data after the PEM block")
	}
	var w hybridKeyWire
	if err := decodeGreenpackStrict(&w, b.Bytes); err != nil {
		return nil, fmt.Errorf("hybrid private key: %w", err)
	}
	if len(w.MLDSA87Seed) != mldsa.PrivateKeySize {
		return nil, fmt.Errorf("hybrid private key: ML-DSA-87 seed has length %v", len(w.MLDSA87Seed))
	}
	if len(w.P521D) != p521ScalarSize {
		return nil, fmt.Errorf("hybrid private key: P-521 scalar has length %v", len(w.P521D))
	}
	ml, err := mldsa.NewPrivateKey(mldsa.MLDSA87(), w.MLDSA87Seed)
	if err != nil {
		return nil, fmt.Errorf("hybrid private key: ML-DSA-87: %w", err)
	}
	ec, err := ecdsa.ParseRawPrivateKey(elliptic.P521(), w.P521D)
	if err != nil {
		return nil, fmt.Errorf("hybrid private key: P-521: %w", err)
	}
	return &HybridPrivateKey{MLDSA87: ml, P521: ec}, nil
}

// ======================= signatures over messages =======================

// P521RawSignatureSize is the size of a raw r || s P-521 signature.
const P521RawSignatureSize = 2 * p521ScalarSize

const p521ScalarSize = 66 // bytes in a P-521 scalar (521 bits)

// signP521Raw signs digest and returns the fixed-width r || s form.
func signP521Raw(k *ecdsa.PrivateKey, digest []byte) ([]byte, error) {
	r, s, err := ecdsa.Sign(rand.Reader, k, digest)
	if err != nil {
		return nil, err
	}
	out := make([]byte, P521RawSignatureSize)
	r.FillBytes(out[:p521ScalarSize])
	s.FillBytes(out[p521ScalarSize:])
	return out, nil
}

// verifyP521Raw checks a fixed-width r || s signature. Being
// fixed-width, the encoding is unique; ecdsa.Verify rejects r or
// s outside [1, n-1].
func verifyP521Raw(pub *ecdsa.PublicKey, digest, sig []byte) bool {
	if len(sig) != P521RawSignatureSize {
		return false
	}
	r := new(big.Int).SetBytes(sig[:p521ScalarSize])
	s := new(big.Int).SetBytes(sig[p521ScalarSize:])
	return ecdsa.Verify(pub, digest, r, s)
}

// greenpackMsg is implemented by our generated wire structs.
type greenpackMsg interface {
	MarshalMsg([]byte) ([]byte, error)
	UnmarshalMsg([]byte) ([]byte, error)
}

// decodeGreenpackStrict decodes b into m, and insists that b is
// exactly the canonical encoding of the result: no trailing data,
// no alternative encodings of the same value.
func decodeGreenpackStrict(m greenpackMsg, b []byte) error {
	rest, err := m.UnmarshalMsg(b)
	if err != nil {
		return fmt.Errorf("malformed: %w", err)
	}
	if len(rest) != 0 {
		return errors.New("trailing data")
	}
	canon, err := m.MarshalMsg(nil)
	if err != nil || !bytes.Equal(canon, b) {
		return errors.New("non-canonical encoding")
	}
	return nil
}

// p521Digest domain-separates the ECDSA half exactly as
// the ML-DSA context string does for the ML-DSA half.
func p521Digest(context string, msg []byte) []byte {
	h := sha512.New()
	var n [8]byte
	binary.BigEndian.PutUint64(n[:], uint64(len(context)))
	h.Write(n[:])
	h.Write([]byte(context))
	h.Write(msg)
	return h.Sum(nil)
}

// Sign returns a composite signature over msg: a greenpack
// hybridSigWire holding an ML-DSA-87 signature and a raw
// (r || s) P-521 signature. Context must be at most 255 bytes,
// and must be the same on Verify.
func (k *HybridPrivateKey) Sign(msg []byte, context string) ([]byte, error) {
	if err := k.validate(); err != nil {
		return nil, err
	}
	mlSig, err := k.MLDSA87.Sign(nil, msg, &mldsa.Options{Context: context})
	if err != nil {
		return nil, fmt.Errorf("ML-DSA-87 sign: %w", err)
	}
	ecSig, err := signP521Raw(k.P521, p521Digest(context, msg))
	if err != nil {
		return nil, fmt.Errorf("P-521 sign: %w", err)
	}
	w := hybridSigWire{MLDSA87: mlSig, P521: ecSig}
	return w.MarshalMsg(nil)
}

// Verify checks a composite signature from Sign. Both
// halves must verify, and sig must be canonically encoded.
func (p *HybridPublicKey) Verify(msg, sig []byte, context string) error {
	if err := p.validate(); err != nil {
		return err
	}
	var w hybridSigWire
	if err := decodeGreenpackStrict(&w, sig); err != nil {
		return fmt.Errorf("hybrid signature: %w", err)
	}
	if len(w.MLDSA87) != mldsa.MLDSA87SignatureSize {
		return fmt.Errorf("hybrid signature: ML-DSA-87 signature has length %v", len(w.MLDSA87))
	}
	if len(w.P521) != P521RawSignatureSize {
		return fmt.Errorf("hybrid signature: P-521 signature has length %v", len(w.P521))
	}
	if err := mldsa.Verify(p.MLDSA87, msg, w.MLDSA87, &mldsa.Options{Context: context}); err != nil {
		return fmt.Errorf("hybrid signature: ML-DSA-87 half failed: %w", err)
	}
	if !verifyP521Raw(p.P521, p521Digest(context, msg), w.P521) {
		return errors.New("hybrid signature: P-521 half failed")
	}
	return nil
}

// ======================= certificates =======================

// HybridCertificate is a parsed, structurally validated
// hybrid certificate. Parsing does not check any signature;
// use CheckSignatureFrom or VerifyHybrid for that.
type HybridCertificate struct {
	Cert *x509.Certificate

	// Public: Cert.PublicKey (ML-DSA-87) and the
	// subjectAltPublicKeyInfo (P-521).
	Public *HybridPublicKey

	// AltSignature is the DER ECDSA-Sig-Value from altSignatureValue.
	AltSignature []byte

	// PreTBS is the preTBSCertificate that AltSignature signs.
	PreTBS []byte
}

// ParseHybridCertificateDER parses DER bytes as a hybrid certificate.
func ParseHybridCertificateDER(der []byte) (*HybridCertificate, error) {
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, err
	}
	return ParseHybridCertificate(cert)
}

// ParseHybridCertificate validates the structure of an
// already parsed certificate and extracts the hybrid parts.
func ParseHybridCertificate(cert *x509.Certificate) (*HybridCertificate, error) {
	if cert == nil {
		return nil, errors.New("hybrid certificate: nil certificate")
	}
	if cert.SignatureAlgorithm != x509.MLDSA87 {
		return nil, fmt.Errorf("hybrid certificate: primary signature algorithm must be ML-DSA-87, not %v", cert.SignatureAlgorithm)
	}
	mlPub, err := AsMLDSA87PublicKey(cert.PublicKey)
	if err != nil {
		return nil, fmt.Errorf("hybrid certificate: primary key: %w", err)
	}

	var altSPKI, altAlg, altVal []byte
	var gotSPKI, gotAlg, gotVal bool
	for _, e := range cert.Extensions {
		if !isAltOID(e.Id) {
			continue
		}
		if e.Critical {
			return nil, fmt.Errorf("hybrid certificate: extension %v must not be critical", e.Id)
		}
		switch {
		case e.Id.Equal(OIDSubjectAltPublicKeyInfo):
			if gotSPKI {
				return nil, errors.New("hybrid certificate: duplicate subjectAltPublicKeyInfo")
			}
			gotSPKI, altSPKI = true, e.Value
		case e.Id.Equal(OIDAltSignatureAlgorithm):
			if gotAlg {
				return nil, errors.New("hybrid certificate: duplicate altSignatureAlgorithm")
			}
			gotAlg, altAlg = true, e.Value
		case e.Id.Equal(OIDAltSignatureValue):
			if gotVal {
				return nil, errors.New("hybrid certificate: duplicate altSignatureValue")
			}
			gotVal, altVal = true, e.Value
		}
	}
	if !gotSPKI {
		return nil, errors.New("hybrid certificate: missing subjectAltPublicKeyInfo extension")
	}
	if !gotAlg {
		return nil, errors.New("hybrid certificate: missing altSignatureAlgorithm extension")
	}
	if !gotVal {
		return nil, errors.New("hybrid certificate: missing altSignatureValue extension")
	}

	// alternative public key: must be P-521, canonically encoded.
	altPubAny, err := x509.ParsePKIXPublicKey(altSPKI)
	if err != nil {
		return nil, fmt.Errorf("hybrid certificate: subjectAltPublicKeyInfo: %w", err)
	}
	ecPub, err := AsP521PublicKey(altPubAny)
	if err != nil {
		return nil, fmt.Errorf("hybrid certificate: subjectAltPublicKeyInfo: %w", err)
	}
	if canon, err := x509.MarshalPKIXPublicKey(ecPub); err != nil || !bytes.Equal(canon, altSPKI) {
		return nil, errors.New("hybrid certificate: subjectAltPublicKeyInfo is not canonically encoded")
	}

	// alternative signature algorithm: exactly ecdsa-with-SHA512, no parameters.
	if !bytes.Equal(altAlg, ecdsaWithSHA512AlgDER) {
		return nil, errors.New("hybrid certificate: altSignatureAlgorithm must be ecdsa-with-SHA512 with absent parameters")
	}

	// alternative signature value: a whole-byte BIT STRING.
	var bs asn1.BitString
	rest, err := asn1.Unmarshal(altVal, &bs)
	if err != nil {
		return nil, fmt.Errorf("hybrid certificate: altSignatureValue: %w", err)
	}
	if len(rest) != 0 {
		return nil, errors.New("hybrid certificate: altSignatureValue: trailing data")
	}
	if bs.BitLength != 8*len(bs.Bytes) || len(bs.Bytes) == 0 {
		return nil, errors.New("hybrid certificate: altSignatureValue: BIT STRING must be non-empty whole bytes")
	}
	if canon, err := asn1.Marshal(bs); err != nil || !bytes.Equal(canon, altVal) {
		return nil, errors.New("hybrid certificate: altSignatureValue is not canonically encoded")
	}

	preTBS, oids, removed, err := buildPreTBS(cert.RawTBSCertificate)
	if err != nil {
		return nil, err
	}
	if removed != 1 {
		return nil, fmt.Errorf("hybrid certificate: found %v altSignatureValue extensions in TBS", removed)
	}
	// Cross-check our TBS walk against crypto/x509's parse
	// of the same bytes: same extensions, same order.
	if len(oids) != len(cert.Extensions) {
		return nil, errors.New("hybrid certificate: extension count mismatch between parsers")
	}
	for i := range oids {
		if !oids[i].Equal(cert.Extensions[i].Id) {
			return nil, errors.New("hybrid certificate: extension order mismatch between parsers")
		}
	}

	return &HybridCertificate{
		Cert:         cert,
		Public:       &HybridPublicKey{MLDSA87: mlPub, P521: ecPub},
		AltSignature: bs.Bytes,
		PreTBS:       preTBS,
	}, nil
}

var ecdsaWithSHA512AlgDER = func() []byte {
	b, err := asn1.Marshal(pkix.AlgorithmIdentifier{Algorithm: OIDECDSAWithSHA512})
	if err != nil {
		panic(err)
	}
	return b
}()

// buildPreTBS walks a DER TBSCertificate and returns the
// preTBSCertificate: the same SEQUENCE without the signature
// AlgorithmIdentifier and without any altSignatureValue
// extension. It also returns the OIDs of all extensions,
// in order, and how many altSignatureValue extensions it removed.
//
//	TBSCertificate ::= SEQUENCE {
//	   version          [0] EXPLICIT Version DEFAULT v1,
//	   serialNumber         CertificateSerialNumber,
//	   signature            AlgorithmIdentifier,       -- omitted
//	   issuer               Name,
//	   validity             Validity,
//	   subject              Name,
//	   subjectPublicKeyInfo SubjectPublicKeyInfo,
//	   issuerUniqueID   [1] IMPLICIT UniqueIdentifier OPTIONAL,
//	   subjectUniqueID  [2] IMPLICIT UniqueIdentifier OPTIONAL,
//	   extensions       [3] EXPLICIT Extensions OPTIONAL }
func buildPreTBS(rawTBS []byte) (preTBS []byte, oids []asn1.ObjectIdentifier, removed int, err error) {
	malformed := func(what string) ([]byte, []asn1.ObjectIdentifier, int, error) {
		return nil, nil, 0, fmt.Errorf("hybrid certificate: malformed TBSCertificate: %v", what)
	}

	input := cryptobyte.String(rawTBS)
	var tbs cryptobyte.String
	if !input.ReadASN1(&tbs, cbasn1.SEQUENCE) || !input.Empty() {
		return malformed("outer SEQUENCE")
	}

	var keep [][]byte
	var elem cryptobyte.String

	versionTag := cbasn1.Tag(0).Constructed().ContextSpecific()
	if tbs.PeekASN1Tag(versionTag) {
		if !tbs.ReadASN1Element(&elem, versionTag) {
			return malformed("version")
		}
		keep = append(keep, elem)
	}
	if !tbs.ReadASN1Element(&elem, cbasn1.INTEGER) {
		return malformed("serialNumber")
	}
	keep = append(keep, elem)

	// signature AlgorithmIdentifier: omitted from the preTBS.
	if !tbs.ReadASN1Element(&elem, cbasn1.SEQUENCE) {
		return malformed("signature")
	}

	for _, name := range []string{"issuer", "validity", "subject", "subjectPublicKeyInfo"} {
		if !tbs.ReadASN1Element(&elem, cbasn1.SEQUENCE) {
			return malformed(name)
		}
		keep = append(keep, elem)
	}
	for i, tag := range []cbasn1.Tag{cbasn1.Tag(1).ContextSpecific(), cbasn1.Tag(2).ContextSpecific()} {
		if tbs.PeekASN1Tag(tag) {
			if !tbs.ReadASN1Element(&elem, tag) {
				return malformed(fmt.Sprintf("uniqueID %v", i+1))
			}
			keep = append(keep, elem)
		}
	}

	extsTag := cbasn1.Tag(3).Constructed().ContextSpecific()
	var extsWrap, exts cryptobyte.String
	if !tbs.ReadASN1(&extsWrap, extsTag) {
		return malformed("extensions (required)")
	}
	if !tbs.Empty() {
		return malformed("trailing data")
	}
	if !extsWrap.ReadASN1(&exts, cbasn1.SEQUENCE) || !extsWrap.Empty() {
		return malformed("extensions SEQUENCE")
	}

	var keptExts [][]byte
	for !exts.Empty() {
		var ext, body cryptobyte.String
		if !exts.ReadASN1Element(&ext, cbasn1.SEQUENCE) {
			return malformed("extension")
		}
		e := ext
		var oid asn1.ObjectIdentifier
		if !e.ReadASN1(&body, cbasn1.SEQUENCE) || !body.ReadASN1ObjectIdentifier(&oid) {
			return malformed("extension OID")
		}
		oids = append(oids, oid)
		if oid.Equal(OIDAltSignatureValue) {
			removed++
			continue
		}
		keptExts = append(keptExts, ext)
	}
	if len(keptExts) == 0 {
		return malformed("no extensions left in preTBS")
	}

	var b cryptobyte.Builder
	b.AddASN1(cbasn1.SEQUENCE, func(b *cryptobyte.Builder) {
		for _, k := range keep {
			b.AddBytes(k)
		}
		b.AddASN1(extsTag, func(b *cryptobyte.Builder) {
			b.AddASN1(cbasn1.SEQUENCE, func(b *cryptobyte.Builder) {
				for _, k := range keptExts {
					b.AddBytes(k)
				}
			})
		})
	})
	preTBS, err = b.Bytes()
	if err != nil {
		return nil, nil, 0, fmt.Errorf("hybrid certificate: building preTBS: %w", err)
	}
	return preTBS, oids, removed, nil
}

// CheckAltSignature checks the P-521 alternative
// signature against the issuer's alternative public key.
func (c *HybridCertificate) CheckAltSignature(issuerAlt *ecdsa.PublicKey) error {
	if _, err := AsP521PublicKey(issuerAlt); err != nil {
		return err
	}
	d := sha512.Sum512(c.PreTBS)
	if !ecdsa.VerifyASN1(issuerAlt, d[:], c.AltSignature) {
		return errors.New("hybrid certificate: P-521 alternative signature verification failed")
	}
	return nil
}

// CheckSignatureFrom checks BOTH the primary ML-DSA-87
// signature and the alternative P-521 signature
// of c against issuer. As with x509, issuer must be a CA.
func (c *HybridCertificate) CheckSignatureFrom(issuer *HybridCertificate) error {
	if err := c.Cert.CheckSignatureFrom(issuer.Cert); err != nil {
		return fmt.Errorf("hybrid certificate: ML-DSA-87 primary signature: %w", err)
	}
	return c.CheckAltSignature(issuer.Public.P521)
}

// VerifyHybrid verifies leaf against the single trusted
// hybrid root CA. Both chains must verify: the primary
// ML-DSA-87 chain with all the usual crypto/x509 checks
// (validity period, key usage, basic constraints, name
// chaining), and the alternative P-521 chain. The root's
// own two self-signatures are checked too.
//
// opts.Roots and opts.Intermediates are ignored and
// replaced; we support only leaf <- root.
func VerifyHybrid(leaf, root *HybridCertificate, opts x509.VerifyOptions) error {
	if leaf == nil || root == nil {
		return errors.New("hybrid verify: nil certificate")
	}
	if !root.Cert.IsCA {
		return errors.New("hybrid verify: root is not a CA")
	}
	if err := root.CheckSignatureFrom(root); err != nil {
		return fmt.Errorf("hybrid verify: root self-signature: %w", err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(root.Cert)
	opts.Roots = pool
	opts.Intermediates = nil
	chains, err := leaf.Cert.Verify(opts)
	if err != nil {
		return fmt.Errorf("hybrid verify: ML-DSA-87 chain: %w", err)
	}
	if leaf.Cert.Equal(root.Cert) {
		return nil // both self-signatures checked above.
	}
	for _, ch := range chains {
		if len(ch) != 2 || !ch[0].Equal(leaf.Cert) || !ch[1].Equal(root.Cert) {
			return errors.New("hybrid verify: unexpected chain shape")
		}
	}
	return leaf.CheckAltSignature(root.Public.P521)
}

// CreateHybridCertificate issues a hybrid certificate for
// subject key pub, signed by issuer with both of its keys.
// parent is the issuer's certificate; pass parent == template
// for a self-signed CA (then pub must equal issuer.Public()).
// template.SerialNumber must be set. template.ExtraExtensions
// must not already contain any alternative extension.
func CreateHybridCertificate(template, parent *x509.Certificate, pub *HybridPublicKey, issuer *HybridPrivateKey) ([]byte, error) {
	if template == nil || parent == nil {
		return nil, errors.New("create hybrid certificate: nil template or parent")
	}
	if err := pub.validate(); err != nil {
		return nil, fmt.Errorf("create hybrid certificate: subject key: %w", err)
	}
	if err := issuer.validate(); err != nil {
		return nil, fmt.Errorf("create hybrid certificate: issuer key: %w", err)
	}
	if template.SerialNumber == nil {
		return nil, errors.New("create hybrid certificate: template.SerialNumber must be set")
	}
	selfSigned := parent == template
	if selfSigned {
		if !pub.Equal(issuer.Public()) {
			return nil, errors.New("create hybrid certificate: self-signed, but subject key is not the issuer key")
		}
	} else {
		hp, err := ParseHybridCertificate(parent)
		if err != nil {
			return nil, fmt.Errorf("create hybrid certificate: parent: %w", err)
		}
		if !hp.Public.Equal(issuer.Public()) {
			return nil, errors.New("create hybrid certificate: issuer key does not match parent certificate")
		}
	}
	for _, e := range template.ExtraExtensions {
		if isAltOID(e.Id) {
			return nil, fmt.Errorf("create hybrid certificate: template already has alternative extension %v", e.Id)
		}
	}

	altSPKI, err := x509.MarshalPKIXPublicKey(pub.P521)
	if err != nil {
		return nil, err
	}
	exts := append([]pkix.Extension(nil), template.ExtraExtensions...)
	exts = append(exts,
		pkix.Extension{Id: OIDSubjectAltPublicKeyInfo, Value: altSPKI},
		pkix.Extension{Id: OIDAltSignatureAlgorithm, Value: ecdsaWithSHA512AlgDER},
	)

	create := func(exts []pkix.Extension) ([]byte, error) {
		t := *template
		t.ExtraExtensions = exts
		p := parent
		if selfSigned {
			p = &t
		}
		return x509.CreateCertificate(rand.Reader, &t, p, pub.MLDSA87, issuer.MLDSA87)
	}

	// Pass 1: everything but altSignatureValue, to learn the preTBS.
	der1, err := create(exts)
	if err != nil {
		return nil, fmt.Errorf("create hybrid certificate: %w", err)
	}
	cert1, err := x509.ParseCertificate(der1)
	if err != nil {
		return nil, err
	}
	preTBS, _, removed, err := buildPreTBS(cert1.RawTBSCertificate)
	if err != nil {
		return nil, err
	}
	if removed != 0 {
		return nil, errors.New("create hybrid certificate: internal error: altSignatureValue in pass 1")
	}
	d := sha512.Sum512(preTBS)
	altSig, err := ecdsa.SignASN1(rand.Reader, issuer.P521, d[:])
	if err != nil {
		return nil, fmt.Errorf("create hybrid certificate: P-521 sign: %w", err)
	}
	altVal, err := asn1.Marshal(asn1.BitString{Bytes: altSig, BitLength: 8 * len(altSig)})
	if err != nil {
		return nil, err
	}

	// Pass 2: the final certificate, with altSignatureValue.
	der2, err := create(append(exts[:len(exts):len(exts)],
		pkix.Extension{Id: OIDAltSignatureValue, Value: altVal}))
	if err != nil {
		return nil, fmt.Errorf("create hybrid certificate: %w", err)
	}

	// Self-check: the final certificate must parse as hybrid,
	// have the preTBS we signed, and verify under the issuer.
	hc, err := ParseHybridCertificateDER(der2)
	if err != nil {
		return nil, fmt.Errorf("create hybrid certificate: self-check parse: %w", err)
	}
	if !bytes.Equal(hc.PreTBS, preTBS) {
		return nil, errors.New("create hybrid certificate: self-check: preTBS changed between passes")
	}
	if !hc.Public.Equal(pub) {
		return nil, errors.New("create hybrid certificate: self-check: public key mismatch")
	}
	if err := hc.CheckAltSignature(issuer.P521.Public().(*ecdsa.PublicKey)); err != nil {
		return nil, fmt.Errorf("create hybrid certificate: self-check: %w", err)
	}
	return der2, nil
}

// MatchesPrivateKey reports whether k is the private key for c.
func (c *HybridCertificate) MatchesPrivateKey(k *HybridPrivateKey) error {
	if err := k.validate(); err != nil {
		return err
	}
	if !c.Public.Equal(k.Public()) {
		return errors.New("hybrid private key does not match the certificate's public keys")
	}
	return nil
}

// PEM helpers.

// ParseHybridCertificatePEM expects exactly one CERTIFICATE block.
func ParseHybridCertificatePEM(data []byte) (*HybridCertificate, error) {
	b, rest := pem.Decode(data)
	if b == nil || b.Type != "CERTIFICATE" {
		return nil, errors.New("failed to decode CERTIFICATE PEM block")
	}
	if len(bytes.TrimSpace(rest)) != 0 {
		return nil, errors.New("unexpected data after CERTIFICATE PEM block")
	}
	return ParseHybridCertificateDER(b.Bytes)
}

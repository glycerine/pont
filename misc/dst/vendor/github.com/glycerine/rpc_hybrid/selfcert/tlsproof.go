package selfcert

// Post-handshake P-521 proof of possession for TLS.
//
// In the TLS handshake itself each side proves possession of
// only its ML-DSA-87 private key (crypto/tls signs the transcript
// with the certificate's primary key). The P-521 half of the
// hybrid certificate is checked for its CA signature, but nothing
// in TLS proves that the peer holds the P-521 private key. Without
// this step, an attacker able to forge ML-DSA-87 signatures could
// impersonate anyone whose genuine certificate they have seen.
//
// So right after the TLS handshake, each side sends an ECDSA P-521
// signature over TLS keying material exported from this very
// session (RFC 8446 section 7.5), with a role-specific domain
// separator. The exporter secret depends on the whole handshake
// transcript, including both certificates, so a proof cannot be
// replayed into another session or reflected back to its sender.
//
// Wire format, in each direction: a 2-byte big-endian length,
// then the greenpack tlsProofWire holding the fixed-width r || s
// P-521 signature. The client writes first (QUIC
// streams only become visible to the server once the client
// writes); the server reads and checks the client's proof
// before it sends its own.

import (
	"crypto/tls"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"time"
)

const (
	tlsProofExporterLabel = "EXPORTER-rpc_hybrid-hybrid-p521-proof-of-possession"
	tlsProofClientContext = "rpc_hybrid TLS client P-521 proof of possession v1"
	tlsProofServerContext = "rpc_hybrid TLS server P-521 proof of possession v1"
	tlsProofEKMLen        = 64

	// MaxTLSProofBytes bounds the proof frame payload we will
	// read. The greenpack tlsProofWire holding a 132-byte r || s
	// signature is well under this.
	MaxTLSProofBytes = 256

	// TLSProofTimeout bounds the whole exchange.
	TLSProofTimeout = 20 * time.Second
)

// DeadlineReadWriter is satisfied by *tls.Conn and *quic.Stream.
type DeadlineReadWriter interface {
	io.ReadWriter
	SetReadDeadline(t time.Time) error
	SetWriteDeadline(t time.Time) error
}

func tlsProofContexts(isServer bool) (mine, peers string) {
	if isServer {
		return tlsProofServerContext, tlsProofClientContext
	}
	return tlsProofClientContext, tlsProofServerContext
}

func tlsProofEKM(cs *tls.ConnectionState) ([]byte, error) {
	if cs == nil || !cs.HandshakeComplete {
		return nil, errors.New("TLS P-521 proof: handshake not complete")
	}
	if cs.Version != tls.VersionTLS13 {
		return nil, fmt.Errorf("TLS P-521 proof: need TLS 1.3, have %#x", cs.Version)
	}
	ekm, err := cs.ExportKeyingMaterial(tlsProofExporterLabel, nil, tlsProofEKMLen)
	if err != nil {
		return nil, fmt.Errorf("TLS P-521 proof: exporting keying material: %w", err)
	}
	return ekm, nil
}

// signTLSProof makes our proof for this session.
func signTLSProof(cs *tls.ConnectionState, isServer bool, myKey *HybridPrivateKey) ([]byte, error) {
	if err := myKey.validate(); err != nil {
		return nil, fmt.Errorf("TLS P-521 proof: %w", err)
	}
	ekm, err := tlsProofEKM(cs)
	if err != nil {
		return nil, err
	}
	mine, _ := tlsProofContexts(isServer)
	return signP521Raw(myKey.P521, p521Digest(mine, ekm))
}

// verifyTLSProof checks the peer's proof against the P-521 key
// in the peer's (hybrid) certificate for this session.
func verifyTLSProof(cs *tls.ConnectionState, isServer bool, proof []byte) error {
	ekm, err := tlsProofEKM(cs)
	if err != nil {
		return err
	}
	if len(cs.PeerCertificates) == 0 {
		return errors.New("TLS P-521 proof: peer presented no certificate")
	}
	peer, err := ParseHybridCertificate(cs.PeerCertificates[0])
	if err != nil {
		return fmt.Errorf("TLS P-521 proof: %w", err)
	}
	_, peers := tlsProofContexts(isServer)
	if !verifyP521Raw(peer.Public.P521, p521Digest(peers, ekm), proof) {
		return errors.New("TLS P-521 proof: the peer did not prove possession of its P-521 private key")
	}
	return nil
}

// writeTLSProof frames the raw r || s signature proof.
func writeTLSProof(w io.Writer, proof []byte) error {
	wire := tlsProofWire{P521: proof}
	payload, err := wire.MarshalMsg(nil)
	if err != nil {
		return err
	}
	if len(payload) > MaxTLSProofBytes {
		return fmt.Errorf("TLS P-521 proof: proof too long (%v bytes)", len(payload))
	}
	frame := make([]byte, 2+len(payload))
	binary.BigEndian.PutUint16(frame, uint16(len(payload)))
	copy(frame[2:], payload)
	_, err = w.Write(frame)
	return err
}

// readTLSProof reads one frame and returns the raw r || s proof.
func readTLSProof(r io.Reader) ([]byte, error) {
	var n [2]byte
	if _, err := io.ReadFull(r, n[:]); err != nil {
		return nil, fmt.Errorf("TLS P-521 proof: reading length: %w", err)
	}
	l := int(binary.BigEndian.Uint16(n[:]))
	if l == 0 || l > MaxTLSProofBytes {
		return nil, fmt.Errorf("TLS P-521 proof: bad proof length %v", l)
	}
	payload := make([]byte, l)
	if _, err := io.ReadFull(r, payload); err != nil {
		return nil, fmt.Errorf("TLS P-521 proof: reading proof: %w", err)
	}
	var wire tlsProofWire
	if err := decodeGreenpackStrict(&wire, payload); err != nil {
		return nil, fmt.Errorf("TLS P-521 proof: %w", err)
	}
	if len(wire.P521) != P521RawSignatureSize {
		return nil, fmt.Errorf("TLS P-521 proof: signature has length %v", len(wire.P521))
	}
	return wire.P521, nil
}

// ExchangeTLSP521Proof runs the post-handshake proof of possession
// over rw, which must carry this TLS session (the *tls.Conn itself,
// or the first QUIC stream of the connection). cs is the session's
// connection state, isServer our role, and myKey our hybrid key.
//
// We always send our proof and always read the peer's, so both
// sides stay in step even when verification is relaxed. We check
// the peer's proof only if verifyPeer is true; when it is false
// (rpc_hybrid's SkipVerifyKeys) the peer's proof is read and discarded.
func ExchangeTLSP521Proof(rw DeadlineReadWriter, cs *tls.ConnectionState, isServer bool, myKey *HybridPrivateKey, verifyPeer bool) (err error) {
	deadline := time.Now().Add(TLSProofTimeout)
	rw.SetReadDeadline(deadline)
	rw.SetWriteDeadline(deadline)
	defer func() {
		rw.SetReadDeadline(time.Time{})
		rw.SetWriteDeadline(time.Time{})
	}()

	mine, err := signTLSProof(cs, isServer, myKey)
	if err != nil {
		return err
	}
	if !isServer {
		if err := writeTLSProof(rw, mine); err != nil {
			return err
		}
	}
	peers, err := readTLSProof(rw)
	if err != nil {
		return err
	}
	if verifyPeer {
		if err := verifyTLSProof(cs, isServer, peers); err != nil {
			return err
		}
	}
	if isServer {
		if err := writeTLSProof(rw, mine); err != nil {
			return err
		}
	}
	return nil
}

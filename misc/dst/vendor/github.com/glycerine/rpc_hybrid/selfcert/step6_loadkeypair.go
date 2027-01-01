package selfcert

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"log"
	"os"
)

type Creds struct {
	IsServer   bool
	CaCertPath string

	NodeCertPath       string
	NodePrivateKeyPath string

	NodePrivateKey *HybridPrivateKey
	NodeCert       *HybridCertificate

	CACert     *HybridCertificate
	CACertPool *x509.CertPool
}

// LoadNodeTLSConfigProtected will prompt
// for the pass-phrase if the key is protected.
//
// The returned config presents the node's hybrid certificate
// (TLS itself signs with the ML-DSA-87 key), and additionally
// requires the peer's certificate to verify as a hybrid
// certificate from our CA: both the ML-DSA-87 and the P-521
// CA signatures must be valid.
func LoadNodeTLSConfigProtected(isServer bool, caCertPath, clientCertPath, privateKeyPath string) (*tls.Config, *Creds, error) {

	creds := &Creds{
		IsServer:           isServer,
		CaCertPath:         caCertPath,
		NodeCertPath:       clientCertPath,
		NodePrivateKeyPath: privateKeyPath,
	}

	privateKey, _, err := LoadHybridPrivateKey(privateKeyPath)
	if err != nil {
		return nil, nil, fmt.Errorf("error in LoadNodeTLSConfigProtected "+
			"loading private key '%v': %v", privateKeyPath, err)
	}
	creds.NodePrivateKey = privateKey

	certPEM, err := os.ReadFile(clientCertPath)
	if err != nil {
		return nil, nil, fmt.Errorf("error in LoadNodeTLSConfigProtected: unable to read certificate file '%v': %v", clientCertPath, err)
	}
	nodeCert, err := ParseHybridCertificatePEM(certPEM)
	if err != nil {
		return nil, nil, fmt.Errorf("error in LoadNodeTLSConfigProtected "+
			"loading certificate path '%v': %v", clientCertPath, err)
	}
	if err := nodeCert.MatchesPrivateKey(privateKey); err != nil {
		return nil, nil, fmt.Errorf("error in LoadNodeTLSConfigProtected: "+
			"certificate '%v' vs key '%v': %v", clientCertPath, privateKeyPath, err)
	}
	creds.NodeCert = nodeCert

	caCert, _, err := caLoadCert(caCertPath)
	if err != nil {
		return nil, nil, fmt.Errorf("error in LoadNodeTLSConfigProtected "+
			"loading CA cert path '%v': '%v'", caCertPath, err)
	}
	creds.CACert = caCert

	// Our own certificate must verify (both halves) under our CA,
	// or no peer that trusts that CA would ever accept us.
	if err := VerifyHybrid(nodeCert, caCert, x509.VerifyOptions{
		KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageAny},
	}); err != nil {
		return nil, nil, fmt.Errorf("error in LoadNodeTLSConfigProtected: "+
			"our own certificate '%v' does not verify under CA '%v': %v", clientCertPath, caCertPath, err)
	}

	certPool := x509.NewCertPool()
	certPool.AddCert(caCert.Cert)
	creds.CACertPool = certPool

	pair := tls.Certificate{
		Certificate: [][]byte{nodeCert.Cert.Raw},
		PrivateKey:  privateKey.MLDSA87,
		Leaf:        nodeCert.Cert,
	}

	cfg := &tls.Config{
		RootCAs: certPool,
		CipherSuites: []uint16{
			tls.TLS_CHACHA20_POLY1305_SHA256,
		},
		MinVersion: tls.VersionTLS13,

		// Only the hybrid post-quantum key exchange; never fall
		// back to a classical-only group. VerifyConnection below
		// enforces this too, in case a Clone() relaxes it.
		CurvePreferences: []tls.CurveID{RequiredTLSKeyExchange},

		ClientAuth: tls.RequireAndVerifyClientCert, // not tls.VerifyClientCertIfGiven
		ClientCAs:  certPool,

		Certificates: []tls.Certificate{pair},

		// Should we disable session resumption? This may break forward secrecy.
		// SessionTicketsDisabled: true,
	}

	// The P-521 half of the peer's certificate is invisible
	// to crypto/tls, so check the whole hybrid chain here, exactly
	// when crypto/tls has verified the primary (ML-DSA-87) chain,
	// i.e. when VerifiedChains is non-empty. Relaxed configurations
	// (client InsecureSkipVerify; server ClientAuth below
	// RequireAndVerifyClientCert, as SkipVerifyKeys sets) leave it
	// empty, and so skip both halves alike. Deciding from the
	// ConnectionState, not from cfg, keeps this right for Clone()s.
	cfg.VerifyConnection = func(cs tls.ConnectionState) error {
		// Always, even when certificate checks are relaxed.
		if err := CheckTLSKeyExchange(cs); err != nil {
			return err
		}
		if len(cs.VerifiedChains) == 0 {
			return nil
		}
		usage := x509.ExtKeyUsageServerAuth
		if isServer {
			usage = x509.ExtKeyUsageClientAuth
		}
		return VerifyPeerHybrid(cs.PeerCertificates, caCert, usage)
	}

	return cfg, creds, nil
}

// RequiredTLSKeyExchange is the only TLS key exchange group we
// accept: hybrid ECDHE P-384 + ML-KEM-1024, so recovering a session
// key requires breaking both. ML-KEM-1024 is NIST security category
// 5, matching our ML-DSA-87 signatures; P-384 is the largest curve
// paired with ML-KEM in a standard TLS group (none uses P-521).
const RequiredTLSKeyExchange = tls.SecP384r1MLKEM1024

// CheckTLSKeyExchange rejects a TLS session that did not use
// RequiredTLSKeyExchange.
func CheckTLSKeyExchange(cs tls.ConnectionState) error {
	if cs.CurveID != RequiredTLSKeyExchange {
		return fmt.Errorf("TLS key exchange: negotiated %v, but %v is required", cs.CurveID, RequiredTLSKeyExchange)
	}
	return nil
}

// VerifyPeerHybrid checks that the first of peerCerts is a
// hybrid certificate signed (twice) by ca.
func VerifyPeerHybrid(peerCerts []*x509.Certificate, ca *HybridCertificate, usage x509.ExtKeyUsage) error {
	if len(peerCerts) == 0 {
		return errors.New("hybrid TLS: peer presented no certificate")
	}
	leaf, err := ParseHybridCertificate(peerCerts[0])
	if err != nil {
		return fmt.Errorf("hybrid TLS: %w", err)
	}
	return VerifyHybrid(leaf, ca, x509.VerifyOptions{
		KeyUsages: []x509.ExtKeyUsage{usage},
	})
}

// typcially:
//
//	privateKeyPath = "static/certs/server/node.key"
//	certKeyPath = "static/certs/server/node.crt"
func Step6_LoadKeyPair(privateKeyPath, certPath string) {

	privateKey, _, err := LoadHybridPrivateKey(privateKeyPath)
	if err != nil {
		log.Fatalf("Error loading private key: %v", err)
	}
	fmt.Printf("Private Key Loaded Successfully: %v\n", privateKeyPath)

	certificate, err, wasPrivKey := loadCertificate(certPath)
	if err != nil {
		log.Fatalf("Error loading certificate: %v", err)
	}
	if wasPrivKey {
		log.Fatalf("Arg! path '%v' was a private key and not a cert", certPath)
	}
	if err := certificate.MatchesPrivateKey(privateKey); err != nil {
		log.Fatalf("Error: %v", err)
	}
	fmt.Printf("Certificate Loaded Successfully: Subject: %v\n", certificate.Cert.Subject)
	fmt.Printf("Certificate Loaded Successfully: DNSNames: %v\n", certificate.Cert.DNSNames)
	fmt.Printf("Certificate Loaded Successfully: EmailAddress: %v\n", certificate.Cert.EmailAddresses)
}

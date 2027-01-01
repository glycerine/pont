package selfcert

import (
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"log"
	"math/big"
	"os"
	"time"
)

/*
Small rant: expiring certificates are the worst idea
in the security theater of "current practices" today.

Do you want your encrypted backups to suddenly be inaccessible
because your keys have expired? No.

Do you want your billions in digital currency saved safely
in a digital vault or block-chain to suddenly become worthless because
your key expired? Again, no.

Having an expiration date on public keys is an awful,
terrible foot-gun. Just say no.

Expiring certs are a game to keep the for-profit cert authorities
in business, so they can keep renting you their "authority".

We have no use for this charade.

Expiration is actively a bad idea. Revoke keys
when you must, but keep the good ones working as designed.

See https://www.rfc-editor.org/rfc/rfc5280#section-4.1.2.5
where this use case is discussed:

"To indicate that a certificate has no well-defined
expiration date, the notAfter SHOULD be assigned
the GeneralizedTime value of 99991231235959Z."

*/

const (
	// RFC 5280 max date: 99991231235959Z
	MaxValidityTimeConst = "9999-12-31T23:59:59Z"
)

var maxValidityTime time.Time

func init() {
	var err error
	maxValidityTime, err = time.Parse(time.RFC3339, MaxValidityTimeConst)
	if err != nil {
		panic(fmt.Errorf("failed to parse max validity time: %w", err))
	}
}

const (
	country      = "US"
	state        = "State"
	locality     = "City"
	organization = "Organization"
	orgUnit      = "Org Unit"
	commonName   = "localhost"
)

var sep = string(os.PathSeparator)

// pathCA "my-keep-private-dir" is the default.
// return the un-encrypted key to be used in subsequent signing steps without
// having to request the passphrase again.
// Use validFor == 0 to get the maximum validity defined by the spec;
// no expiration.
//
// The CA is a hybrid: ML-DSA-87 primary key plus a P-521
// alternative key, and its certificate is self-signed by both.
func Step1_MakeCertificateAuthority(pathCA string, verbose bool, encrypt bool, validFor time.Duration) (*HybridPrivateKey, error) {
	privKey, err := GenerateHybridKey()
	if err != nil {
		return nil, fmt.Errorf("failed to generate CA key: %w", err)
	}

	notAfter := time.Now().Add(validFor)
	if validFor == 0 {
		notAfter = maxValidityTime
	}

	caCertTemplate := x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject: pkix.Name{
			Country:            []string{country},
			Province:           []string{state},
			Locality:           []string{locality},
			Organization:       []string{organization},
			OrganizationalUnit: []string{orgUnit},
			CommonName:         commonName,
		},
		NotBefore: time.Now(),
		NotAfter:  notAfter,

		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageAny},
		BasicConstraintsValid: true,
		IsCA:                  true,
	}

	certBytes, err := CreateHybridCertificate(&caCertTemplate, &caCertTemplate, privKey.Public(), privKey)
	if err != nil {
		return nil, fmt.Errorf("failed to create CA certificate: %w", err)
	}

	odir := pathCA + sep
	os.MkdirAll(odir, 0700)
	ownerOnly(odir)

	privfn := odir + "ca.key"
	if encrypt {
		fmt.Printf("===============================================\n")
		fmt.Printf("=========  Making new self-signed CA  =========\n")
		fmt.Printf("=========\n")
		fmt.Printf("=========  Setting pass phrase for the Certificate Authority private key:\n")
		fmt.Printf("=========\n")
	}
	if err := SaveHybridPrivateKey(privKey, privfn, encrypt); err != nil {
		return nil, fmt.Errorf("failed to save CA private key '%v': %w", privfn, err)
	}

	certfn := odir + "ca.crt"
	if err := writeCertPEM(certfn, certBytes); err != nil {
		return nil, err
	}

	if verbose {
		log.Printf("CA private key and self-signed certificate generated successfully in '%v' and '%v'.", privfn, certfn)
	}
	return privKey, nil
}

func writeCertPEM(path string, der []byte) error {
	f, err := os.Create(path)
	if err != nil {
		return fmt.Errorf("failed to create '%v': %w", path, err)
	}
	ownerOnly(path)
	if err := pem.Encode(f, &pem.Block{Type: "CERTIFICATE", Bytes: der}); err != nil {
		f.Close()
		return fmt.Errorf("failed to write certificate to '%v': %w", path, err)
	}
	return f.Close()
}

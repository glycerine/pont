package selfcert

import (
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
)

func Step3_MakeCertSigningRequest(privKey *HybridPrivateKey, name string, email string, odirCert string) {

	os.MkdirAll(odirCert, 0700)
	ownerOnly(odirCert)

	keyPath := fmt.Sprintf("%v%v%v.key", odirCert, sep, name)
	csrPath := fmt.Sprintf("%v%v%v.csr", odirCert, sep, name)

	err := createCertSigningRequest(privKey, email, keyPath, csrPath)
	if err != nil {
		log.Fatalf("could not createCertSigningRequest: '%v'", err)
	}
}

// createCertSigningRequest writes a CSR whose primary key is
// the ML-DSA-87 key, and which requests a subjectAltPublicKeyInfo
// extension holding the P-521 key. The CSR is signed with the
// ML-DSA-87 key, which thereby vouches for the P-521 key.
func createCertSigningRequest(privateKey *HybridPrivateKey, emailAddress, inputPrivateKeyPath, outputCsrPath string) error {

	if privateKey == nil {
		var err error
		privateKey, _, err = LoadHybridPrivateKey(inputPrivateKeyPath)
		if err != nil {
			return fmt.Errorf("Failed to load private key: %v", err)
		}
	}
	if err := privateKey.validate(); err != nil {
		return err
	}
	altSPKI, err := x509.MarshalPKIXPublicKey(privateKey.Public().P521)
	if err != nil {
		return err
	}

	csrTemplate := x509.CertificateRequest{
		Subject: pkix.Name{
			Country:            []string{"US"},
			Province:           []string{"New York"},
			Locality:           []string{"New York"},
			Organization:       []string{"MyOrg"},
			OrganizationalUnit: []string{"MyOrgUnit"},
			CommonName:         "localhost",
		},
		DNSNames:       []string{"localhost"},
		IPAddresses:    []net.IP{net.ParseIP("127.0.0.1")},
		EmailAddresses: []string{emailAddress},
		ExtraExtensions: []pkix.Extension{
			{Id: OIDSubjectAltPublicKeyInfo, Value: altSPKI},
		},
	}

	csrBytes, err := x509.CreateCertificateRequest(rand.Reader, &csrTemplate, privateKey.MLDSA87)
	if err != nil {
		return fmt.Errorf("Failed to create CSR: %v", err)
	}

	err = saveCSR(outputCsrPath, csrBytes)
	if err != nil {
		return fmt.Errorf("Failed to save CSR: %v", err)
	}
	return nil
}

// hybridPublicKeyFromCSR checks the CSR's ML-DSA-87 signature
// and returns its two public keys.
func hybridPublicKeyFromCSR(csr *x509.CertificateRequest) (*HybridPublicKey, error) {
	if err := csr.CheckSignature(); err != nil {
		return nil, fmt.Errorf("CSR signature: %w", err)
	}
	ml, err := AsMLDSA87PublicKey(csr.PublicKey)
	if err != nil {
		return nil, fmt.Errorf("CSR: %w", err)
	}
	var found []pkix.Extension
	for _, e := range csr.Extensions {
		if isAltOID(e.Id) {
			found = append(found, e)
		}
	}
	if len(found) != 1 || !found[0].Id.Equal(OIDSubjectAltPublicKeyInfo) || found[0].Critical {
		return nil, errors.New("CSR: need exactly one non-critical subjectAltPublicKeyInfo and no other alternative extensions")
	}
	anyPub, err := x509.ParsePKIXPublicKey(found[0].Value)
	if err != nil {
		return nil, fmt.Errorf("CSR subjectAltPublicKeyInfo: %w", err)
	}
	ec, err := AsP521PublicKey(anyPub)
	if err != nil {
		return nil, fmt.Errorf("CSR subjectAltPublicKeyInfo: %w", err)
	}
	return &HybridPublicKey{MLDSA87: ml, P521: ec}, nil
}

// saveCSR saves the CSR bytes to a file in PEM format
func saveCSR(path string, csrBytes []byte) error {
	csrFile, err := os.Create(path)
	if err != nil {
		return fmt.Errorf("unable to create CSR file: %w", err)
	}
	defer ownerOnly(path)
	defer csrFile.Close()

	err = pem.Encode(csrFile, &pem.Block{
		Type:  "CERTIFICATE REQUEST",
		Bytes: csrBytes,
	})
	if err != nil {
		return fmt.Errorf("failed to write CSR to file: %w", err)
	}
	return nil
}

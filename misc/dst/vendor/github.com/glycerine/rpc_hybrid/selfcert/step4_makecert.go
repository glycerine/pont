package selfcert

import (
	"crypto/x509"
	//"crypto/x509/pkix"
	"crypto/rand"
	"encoding/pem"
	"fmt"
	"log"
	"math/big"
	//"net"
	"io"
	"os"
	"path/filepath"
	"time"
)

// if caPrivKey is provided (to avoid asking for pw), then odirCA/ca.key
// is assummed to be encrypted and we will use caPrivKey instead.
func Step4_MakeCertificate(caPrivKey *HybridPrivateKey, odirCA string,
	name string, odirCerts string, goodForDur time.Duration, verbose bool) {

	os.MkdirAll(odirCerts, 0700)
	ownerOnly(odirCerts)

	caPrivKeyPath := odirCA + sep + "ca.key"
	caCertPath := odirCA + sep + "ca.crt"

	//keyPath := fmt.Sprintf("%v%v%v.key", odirCerts, sep, name)
	csrInPath := fmt.Sprintf("%v%v%v.csr", odirCerts, sep, name)
	certOutPath := fmt.Sprintf("%v%v%v.crt", odirCerts, sep, name)

	makeCerts(caPrivKey, caPrivKeyPath, caCertPath, csrInPath, certOutPath, goodForDur, verbose)

	copyFileToDir(caCertPath, filepath.Dir(certOutPath))
	ownerOnly(certOutPath)

	// discard the Certificate signing requests; they are just confusing
	// and all the information is in the cert anyhow.
	os.Remove(csrInPath)
}

func makeCerts(caPrivKey *HybridPrivateKey, caPrivKeyPath, caCertPath, csrInPath, certOutPath string,
	goodForDur time.Duration, verbose bool) {

	// Step 1: Load the CA certificate and CA private key
	if verbose {
		fmt.Printf("\nLoading Certificate Authority...\n")
	}

	caCert, caKey, err := loadCA(caPrivKey, caCertPath, caPrivKeyPath)
	if err != nil {
		log.Fatalf("Failed to load CA: %v", err)
	}

	// Step 2: Load the CSR from file
	csr, err := loadCSR(csrInPath)
	if err != nil {
		log.Fatalf("Failed to load CSR: %v", err)
	}

	// Step 3: Sign the certificate and save it
	err = signCertificate(csr, caCert, caKey, certOutPath, goodForDur)
	if err != nil {
		log.Fatalf("Failed to sign certificate: %v", err)
	}

	if verbose {
		log.Printf("Signed certificate saved to '%v'", certOutPath)
	}
}

// Load a hybrid CA certificate.
func caLoadCert(certPath string) (caCert *HybridCertificate, caCertPEMBytes []byte, err error) {

	caCertPEMBytes, err = os.ReadFile(certPath)
	if err != nil {
		return nil, nil, fmt.Errorf("unable to read CA certificate path '%v': %v", certPath, err)
	}
	caCert, err = ParseHybridCertificatePEM(caCertPEMBytes)
	if err != nil {
		if looksLikeLegacyEd25519(caCertPEMBytes) {
			return nil, nil, fmt.Errorf("failed to parse CA certificate '%v': %v%v", certPath, err, LegacyEd25519Hint)
		}
		return nil, nil, fmt.Errorf("failed to parse CA certificate '%v': %v", certPath, err)
	}
	if !caCert.Cert.IsCA {
		return nil, nil, fmt.Errorf("certificate '%v' is not a CA", certPath)
	}
	return caCert, caCertPEMBytes, nil
}

// Load the CA certificate and CA private key.
// If caPrivKey is nil, it is loaded from keyPath (prompting
// for the pass phrase if need be). Either way, the key
// must match the CA certificate.
func loadCA(caPrivKey *HybridPrivateKey, certPath, keyPath string) (*HybridCertificate, *HybridPrivateKey, error) {

	caCert, _, err := caLoadCert(certPath)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to parse CA certificate: %w", err)
	}
	if caPrivKey == nil {
		caPrivKey, _, err = LoadHybridPrivateKey(keyPath)
		if err != nil {
			return nil, nil, fmt.Errorf("failed to load the private key "+
				"for the CA '%v': error = '%v'", keyPath, err)
		}
	}
	if err := caCert.MatchesPrivateKey(caPrivKey); err != nil {
		return nil, nil, fmt.Errorf("CA '%v': %w", certPath, err)
	}
	return caCert, caPrivKey, nil
}

// Load the CSR from a file
func loadCSR(csrPath string) (*x509.CertificateRequest, error) {
	csrBytes, err := os.ReadFile(csrPath)
	if err != nil {
		return nil, fmt.Errorf("unable to read CSR file: %w", err)
	}
	csrBlock, _ := pem.Decode(csrBytes)
	if csrBlock == nil || csrBlock.Type != "CERTIFICATE REQUEST" {
		return nil, fmt.Errorf("failed to decode CSR PEM block")
	}
	csr, err := x509.ParseCertificateRequest(csrBlock.Bytes)
	if err != nil {
		return nil, fmt.Errorf("failed to parse CSR: %w", err)
	}
	return csr, nil
}

// Sign the CSR using the CA certificate and both CA private keys,
// and write the signed hybrid certificate to a file.
// Use goodForDur of 0 to get the maximum validity.
func signCertificate(
	csr *x509.CertificateRequest,
	caCert *HybridCertificate,
	caKey *HybridPrivateKey,
	certPath string,
	goodForDur time.Duration,
) error {

	pub, err := hybridPublicKeyFromCSR(csr)
	if err != nil {
		return err
	}

	notAfter := time.Now().Add(goodForDur)
	if goodForDur == 0 {
		notAfter = maxValidityTime
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return err
	}

	certTemplate := x509.Certificate{
		SerialNumber: serial,
		Subject:      csr.Subject,
		NotBefore:    time.Now(),
		NotAfter:     notAfter,

		KeyUsage:    x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth, x509.ExtKeyUsageServerAuth},

		DNSNames:       csr.DNSNames,
		IPAddresses:    csr.IPAddresses,
		EmailAddresses: csr.EmailAddresses,
	}

	certBytes, err := CreateHybridCertificate(&certTemplate, caCert.Cert, pub, caKey)
	if err != nil {
		return fmt.Errorf("failed to create certificate: %w", err)
	}
	return writeCertPEM(certPath, certBytes)
}

// copyFileToDir copies a file from copyMePath to the toDir directory
func copyFileToDir(copyMePath string, toDir string) error {
	// Open the source file
	sourceFile, err := os.Open(copyMePath)
	if err != nil {
		return fmt.Errorf("failed to open source file: %w", err)
	}
	defer sourceFile.Close()

	// Ensure the destination directory exists
	if err := os.MkdirAll(toDir, 0700); err != nil {
		return fmt.Errorf("failed to create destination directory: %w", err)
	}
	ownerOnly(toDir)

	// Construct the destination file path
	destFilePath := filepath.Join(toDir, filepath.Base(copyMePath))

	// Open the destination file
	destFile, err := os.Create(destFilePath)
	if err != nil {
		return fmt.Errorf("failed to create destination file: %w", err)
	}
	defer ownerOnly(destFilePath)
	defer destFile.Close()

	// Copy the contents of the source file to the destination file
	if _, err := io.Copy(destFile, sourceFile); err != nil {
		return fmt.Errorf("failed to copy file: %w", err)
	}

	return nil
}

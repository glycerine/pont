package selfcert

// Legacy Ed25519-only certificates and keys, as made by the
// upstream (pre-hybrid) github.com/glycerine/rpc25519/selfcert.
//
// These are kept so that selfy -old25519 can still generate,
// view, and verify the old style of certs and keys. Nothing
// here is used by the hybrid TLS path; the old-style files
// are deliberately not accepted by the hybrid loaders.

import (
	"bytes"
	"crypto/ed25519"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"log"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"time"
)

// LegacyEd25519Hint is appended to errors from the hybrid
// loaders when the input looks like an old-style Ed25519 file.
const LegacyEd25519Hint = " (this looks like an old-style Ed25519 cert/key from rpc25519; use selfy -old25519 to read it)"

// looksLikeLegacyEd25519 reports whether data holds a PEM block
// in one of the old Ed25519 formats: an un-encrypted PKCS#8
// "PRIVATE KEY", or a CERTIFICATE with an Ed25519 public key.
func looksLikeLegacyEd25519(data []byte) bool {
	b, _ := pem.Decode(data)
	if b == nil {
		return false
	}
	switch b.Type {
	case "PRIVATE KEY":
		k, err := x509.ParsePKCS8PrivateKey(b.Bytes)
		if err != nil {
			return false
		}
		_, ok := k.(ed25519.PrivateKey)
		return ok
	case "CERTIFICATE":
		c, err := x509.ParseCertificate(b.Bytes)
		if err != nil {
			return false
		}
		return c.PublicKeyAlgorithm == x509.Ed25519
	}
	return false
}

// ======== keys ========

// parseEd25519PKCS8 parses PKCS#8 DER holding an Ed25519 private key.
func parseEd25519PKCS8(der []byte) (ed25519.PrivateKey, error) {
	key, err := x509.ParsePKCS8PrivateKey(der)
	if err != nil {
		return nil, fmt.Errorf("failed to parse private key: %w", err)
	}
	edKey, ok := key.(ed25519.PrivateKey)
	if !ok {
		return nil, fmt.Errorf("not an Ed25519 private key (got %T)", key)
	}
	return edKey, nil
}

// LoadEd25519PrivateKey loads an old-style Ed25519 private key,
// prompting for the pass phrase if the file is encrypted.
// keyPEM is the un-encrypted "PRIVATE KEY" PEM text.
func LoadEd25519PrivateKey(keyPath string) (edKey ed25519.PrivateKey, keyPEM []byte, err error) {
	keyPEM, err = os.ReadFile(keyPath)
	if err != nil {
		return nil, nil, fmt.Errorf("unable to read private key file: %w", err)
	}
	if bytes.Contains(keyPEM, []byte("BEGIN ENCRYPTED PRIVATE KEY")) {
		return LoadEncryptedEd25519PrivateKey(keyPath)
	}
	block, _ := pem.Decode(keyPEM)
	if block == nil || block.Type != "PRIVATE KEY" {
		typ := "none"
		if block != nil {
			typ = block.Type
		}
		return nil, nil, fmt.Errorf("Ed25519 private key file '%v': want PEM block type \"PRIVATE KEY\", got %q", keyPath, typ)
	}
	edKey, err = parseEd25519PKCS8(block.Bytes)
	if err != nil {
		return nil, nil, fmt.Errorf("private key file '%v': %w", keyPath, err)
	}
	return edKey, keyPEM, nil
}

// LoadEncryptedEd25519PrivateKey asks for the pass phrase and
// decrypts an old-style encrypted Ed25519 private key file.
func LoadEncryptedEd25519PrivateKey(path string) (edKey ed25519.PrivateKey, keyPEM []byte, err error) {
	encryptedPEM, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, fmt.Errorf("could not read encrypted private key file '%v': '%v'", path, err)
	}
	password, err := getPasswordFromTerminal(false)
	if err != nil {
		return nil, nil, fmt.Errorf("could not get password from terminal: '%v'", err)
	}
	fmt.Printf("Trying to unlock and load the private key... ")
	der, err := decryptPrivateKeyPlaintext(encryptedPEM, password)
	if err != nil {
		return nil, nil, fmt.Errorf("Decryption of path '%v' with supplied pw failed: %v", path, err)
	}
	edKey, err = parseEd25519PKCS8(der)
	if err != nil {
		return nil, nil, fmt.Errorf("decrypted private key '%v': %w", path, err)
	}
	keyPEM = pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
	return edKey, keyPEM, nil
}

// saveEd25519PrivateKey writes privKey to path as PKCS#8, either
// in a "PRIVATE KEY" PEM block or, if encrypt, under a pass phrase.
func saveEd25519PrivateKey(privKey ed25519.PrivateKey, path string, encrypt bool) error {
	der, err := x509.MarshalPKCS8PrivateKey(privKey)
	if err != nil {
		return fmt.Errorf("failed to marshal private key: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	if encrypt {
		if err := SavePrivateKeyToPathUnderPassphrase(der, path); err != nil {
			return err
		}
		return ownerOnly(path)
	}
	fd, err := os.Create(path)
	if err != nil {
		return err
	}
	ownerOnly(path)
	if err := pem.Encode(fd, &pem.Block{Type: "PRIVATE KEY", Bytes: der}); err != nil {
		fd.Close()
		return err
	}
	return fd.Close()
}

// ======== step 1: CA ========

// Step1_MakeCertificateAuthorityEd25519 makes an old-style
// self-signed Ed25519 CA in pathCA (ca.key, ca.crt).
func Step1_MakeCertificateAuthorityEd25519(pathCA string, verbose bool, encrypt bool, validFor time.Duration) (ed25519.PrivateKey, error) {
	pubKey, privKey, err := ed25519.GenerateKey(nil)
	if err != nil {
		return nil, fmt.Errorf("failed to generate Ed25519 key: %w", err)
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
		NotBefore:             time.Now(),
		NotAfter:              notAfter,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageAny},
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	certBytes, err := x509.CreateCertificate(nil, &caCertTemplate, &caCertTemplate, pubKey, privKey)
	if err != nil {
		return nil, fmt.Errorf("failed to create CA certificate: %w", err)
	}

	odir := pathCA + sep
	os.MkdirAll(odir, 0700)
	ownerOnly(odir)

	privfn := odir + "ca.key"
	if encrypt {
		fmt.Printf("===============================================\n")
		fmt.Printf("=========  Making new self-signed (Ed25519) CA  =========\n")
		fmt.Printf("=========\n")
		fmt.Printf("=========  Setting pass phrase for the Certificate Authority private key:\n")
		fmt.Printf("=========\n")
	}
	if err := saveEd25519PrivateKey(privKey, privfn, encrypt); err != nil {
		return nil, fmt.Errorf("failed to save CA private key '%v': %w", privfn, err)
	}
	certfn := odir + "ca.crt"
	if err := writeCertPEM(certfn, certBytes); err != nil {
		return nil, err
	}
	if verbose {
		log.Printf("Ed25519 CA private key and self-signed certificate generated successfully in '%v' and '%v'.", privfn, certfn)
	}
	return privKey, nil
}

// ======== step 2: key ========

// Step2_MakeEd25519PrivateKey makes an old-style Ed25519
// private key and saves it to odirCert/name.key.
func Step2_MakeEd25519PrivateKey(name string, odirCert string, verbose, encrypt bool) (privKey ed25519.PrivateKey, err error) {
	os.MkdirAll(odirCert, 0700)
	ownerOnly(odirCert)
	keyPath := fmt.Sprintf("%v%v%v.key", odirCert, sep, name)

	_, privKey, err = ed25519.GenerateKey(nil)
	if err != nil {
		return nil, err
	}
	if encrypt {
		fmt.Printf("Setting pass phrase for the '%v' private key in '%v'.\n", name, keyPath)
	}
	if err := saveEd25519PrivateKey(privKey, keyPath, encrypt); err != nil {
		return nil, fmt.Errorf("saving private key for '%v' at path '%v': %w", name, keyPath, err)
	}
	if verbose {
		log.Printf("Ed25519 private key saved to %s\n", keyPath)
	}
	return privKey, nil
}

// ======== step 3: CSR ========

// Step3_MakeCertSigningRequestEd25519 writes odirCert/name.csr
// for the Ed25519 key privKey.
func Step3_MakeCertSigningRequestEd25519(privKey ed25519.PrivateKey, name string, email string, odirCert string) error {
	os.MkdirAll(odirCert, 0700)
	ownerOnly(odirCert)
	csrPath := fmt.Sprintf("%v%v%v.csr", odirCert, sep, name)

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
		EmailAddresses: []string{email},
	}
	csrBytes, err := x509.CreateCertificateRequest(nil, &csrTemplate, privKey)
	if err != nil {
		return fmt.Errorf("failed to create CSR: %v", err)
	}
	if err := saveCSR(csrPath, csrBytes); err != nil {
		return fmt.Errorf("failed to save CSR: %v", err)
	}
	return nil
}

// ======== step 4: cert ========

// loadCertEd25519 loads an old-style Ed25519 certificate.
func loadCertEd25519(certPath string) (*x509.Certificate, error) {
	data, err := os.ReadFile(certPath)
	if err != nil {
		return nil, fmt.Errorf("unable to read certificate '%v': %w", certPath, err)
	}
	return parseCertEd25519PEM(data, certPath)
}

func parseCertEd25519PEM(data []byte, certPath string) (*x509.Certificate, error) {
	block, _ := pem.Decode(data)
	if block == nil || block.Type != "CERTIFICATE" {
		return nil, fmt.Errorf("failed to decode CERTIFICATE PEM block from '%v'", certPath)
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("failed to parse certificate '%v': %w", certPath, err)
	}
	if cert.PublicKeyAlgorithm != x509.Ed25519 {
		return nil, fmt.Errorf("certificate '%v' is not an old-style Ed25519 certificate (public key algorithm %v); drop -old25519 to read hybrid certificates", certPath, cert.PublicKeyAlgorithm)
	}
	return cert, nil
}

// loadCAEd25519 loads the Ed25519 CA certificate, and the CA
// private key from keyPath unless caPrivKey is given. The key
// must match the certificate.
func loadCAEd25519(caPrivKey ed25519.PrivateKey, certPath, keyPath string) (*x509.Certificate, ed25519.PrivateKey, error) {
	caCert, err := loadCertEd25519(certPath)
	if err != nil {
		return nil, nil, err
	}
	if !caCert.IsCA {
		return nil, nil, fmt.Errorf("certificate '%v' is not a CA", certPath)
	}
	if caPrivKey == nil {
		caPrivKey, _, err = LoadEd25519PrivateKey(keyPath)
		if err != nil {
			return nil, nil, fmt.Errorf("failed to load the private key for the CA '%v': %v", keyPath, err)
		}
	}
	pub, _ := caCert.PublicKey.(ed25519.PublicKey)
	if !pub.Equal(caPrivKey.Public()) {
		return nil, nil, fmt.Errorf("CA private key '%v' does not match CA certificate '%v'", keyPath, certPath)
	}
	return caCert, caPrivKey, nil
}

// Step4_MakeCertificateEd25519 signs odirCerts/name.csr with the
// Ed25519 CA in odirCA, writing odirCerts/name.crt, and copies
// ca.crt into odirCerts. If caPrivKey is nil, odirCA/ca.key is
// loaded (prompting for its pass phrase if need be).
func Step4_MakeCertificateEd25519(caPrivKey ed25519.PrivateKey, odirCA string,
	name string, odirCerts string, goodForDur time.Duration, verbose bool) error {

	os.MkdirAll(odirCerts, 0700)
	ownerOnly(odirCerts)

	caPrivKeyPath := odirCA + sep + "ca.key"
	caCertPath := odirCA + sep + "ca.crt"
	csrInPath := fmt.Sprintf("%v%v%v.csr", odirCerts, sep, name)
	certOutPath := fmt.Sprintf("%v%v%v.crt", odirCerts, sep, name)

	// the CSR is just an intermediate; all its info goes into the cert.
	defer os.Remove(csrInPath)

	if verbose {
		fmt.Printf("\nLoading Ed25519 Certificate Authority...\n")
	}
	caCert, caKey, err := loadCAEd25519(caPrivKey, caCertPath, caPrivKeyPath)
	if err != nil {
		return fmt.Errorf("failed to load CA: %w", err)
	}
	csr, err := loadCSR(csrInPath)
	if err != nil {
		return fmt.Errorf("failed to load CSR: %w", err)
	}
	if err := csr.CheckSignature(); err != nil {
		return fmt.Errorf("CSR signature: %w", err)
	}
	if _, ok := csr.PublicKey.(ed25519.PublicKey); !ok {
		return fmt.Errorf("CSR '%v' does not hold an Ed25519 public key", csrInPath)
	}

	notAfter := time.Now().Add(goodForDur)
	if goodForDur == 0 {
		notAfter = maxValidityTime
	}
	certTemplate := x509.Certificate{
		SerialNumber:   big.NewInt(2),
		Subject:        csr.Subject,
		NotBefore:      time.Now(),
		NotAfter:       notAfter,
		KeyUsage:       x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:    []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth, x509.ExtKeyUsageServerAuth},
		DNSNames:       csr.DNSNames,
		IPAddresses:    csr.IPAddresses,
		EmailAddresses: csr.EmailAddresses,
	}
	certBytes, err := x509.CreateCertificate(nil, &certTemplate, caCert, csr.PublicKey, caKey)
	if err != nil {
		return fmt.Errorf("failed to create certificate: %w", err)
	}
	if err := writeCertPEM(certOutPath, certBytes); err != nil {
		return err
	}
	if verbose {
		log.Printf("Signed Ed25519 certificate saved to '%v'", certOutPath)
	}
	copyFileToDir(caCertPath, filepath.Dir(certOutPath))
	ownerOnly(certOutPath)
	return nil
}

// ======== step 5: view ========

// Step5_ViewCertificateEd25519 prints an old-style Ed25519
// certificate, or, given a private key file, checks that it
// loads (prompting for the pass phrase if it is encrypted)
// and prints its public key.
func Step5_ViewCertificateEd25519(path string) (cert *x509.Certificate, err error, wasPrivKey bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("unable to read certificate file: %v", err), false
	}
	if bytes.Contains(data, []byte("PRIVATE KEY-----")) {
		privKey, _, err := LoadEd25519PrivateKey(path)
		if err != nil {
			return nil, fmt.Errorf("failed to load Ed25519 private key '%v': %v", path, err), true
		}
		fmt.Printf("Successfully loaded Ed25519 private key file '%v'.\n", path)
		fmt.Printf("Ed25519 public key: %x\n", []byte(privKey.Public().(ed25519.PublicKey)))
		return nil, nil, true
	}
	cert, err = parseCertEd25519PEM(data, path)
	if err != nil {
		return nil, err, false
	}
	printCertificateDetailsEd25519(cert)
	return cert, nil, false
}

func printCertificateDetailsEd25519(cert *x509.Certificate) {
	fmt.Printf("Certificate:\n")
	fmt.Printf("    Data:\n")
	fmt.Printf("        Version: %d (%#x)\n", cert.Version, cert.Version-1)
	fmt.Printf("        Serial Number: %d (%#x)\n", cert.SerialNumber, cert.SerialNumber)
	fmt.Printf("        Signature Algorithm: %s\n", cert.SignatureAlgorithm)
	fmt.Printf("        Issuer: %s\n", cert.Issuer)
	fmt.Printf("        Validity\n")
	fmt.Printf("            Not Before: %s\n", cert.NotBefore.Format(time.RFC1123Z))
	fmt.Printf("            Not After : %s\n", cert.NotAfter.Format(time.RFC1123Z))
	fmt.Printf("        Subject: %s\n", cert.Subject)
	fmt.Printf("        Subject Public Key Info:\n")
	fmt.Printf("            Public Key Algorithm: %s\n", cert.PublicKeyAlgorithm)
	if pub, ok := cert.PublicKey.(ed25519.PublicKey); ok {
		fmt.Printf("                ED25519 Public-Key:\n")
		fmt.Printf("                pub:\n")
		fmt.Printf("                    %s\n", formatHexBytes(pub))
	} else {
		fmt.Printf("                Public Key not ED25519\n")
	}

	fmt.Printf("        X509v3 extensions:\n")
	printBasicConstraints(cert)
	printKeyUsage(cert)
	printExtendedKeyUsage(cert)
	for _, ext := range cert.Extensions {
		switch {
		case ext.Id.Equal([]int{2, 5, 29, 14}):
			printSubjectKeyIdentifier(ext)
		case ext.Id.Equal([]int{2, 5, 29, 35}):
			printAuthorityKeyIdentifier(ext)
		case ext.Id.Equal([]int{2, 5, 29, 17}):
			printSubjectAlternativeName(ext)
		}
	}
	fmt.Printf("    Signature Algorithm: %s\n", cert.SignatureAlgorithm)
	fmt.Printf("    Signature Value:\n")
	fmt.Printf("        %s\n", formatSignature(cert.Signature))
}

// ======== step 7: verify ========

// Step7_VerifyCertIsSignedByCertificateAuthorityEd25519 checks
// that the old-style certificate at verifyMeCertPath is signed
// by the old-style Ed25519 CA at caCertPath.
func Step7_VerifyCertIsSignedByCertificateAuthorityEd25519(verifyMeCertPath, caCertPath string, verbose bool) error {
	caCert, err := loadCertEd25519(caCertPath)
	if err != nil {
		return err
	}
	verifyMe, err := loadCertEd25519(verifyMeCertPath)
	if err != nil {
		return err
	}
	roots := x509.NewCertPool()
	roots.AddCert(caCert)
	_, err = verifyMe.Verify(x509.VerifyOptions{
		Roots:     roots,
		KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageAny},
	})
	if err != nil {
		return fmt.Errorf("certificate verification failed: %w", err)
	}
	if verbose {
		fmt.Println("The Ed25519 certificate is valid and signed by the Ed25519 CA.")
	}
	return nil
}

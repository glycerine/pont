package selfcert

import (
	"crypto/x509"
	"fmt"
	"os"
)

// Step7_VerifyCertIsSignedByCertificateAuthority checks that the
// hybrid certificate at verifyMeCertPath is signed by the hybrid
// CA at caCertPath with BOTH the ML-DSA-87 and the P-521 keys.
func Step7_VerifyCertIsSignedByCertificateAuthority(verifyMeCertPath, caCertPath string, verbose bool) error {

	if !fileExists(caCertPath) {
		return fmt.Errorf("path not found '%v'", caCertPath)
	}
	caCert, _, err := caLoadCert(caCertPath)
	if err != nil {
		return err
	}

	if !fileExists(verifyMeCertPath) {
		return fmt.Errorf("path not found '%v'", verifyMeCertPath)
	}
	verifyMeBytes, err := os.ReadFile(verifyMeCertPath)
	if err != nil {
		return fmt.Errorf("unable to read verifyMeCertPath '%v' file: %v", verifyMeCertPath, err)
	}
	verifyMe, err := ParseHybridCertificatePEM(verifyMeBytes)
	if err != nil {
		if looksLikeLegacyEd25519(verifyMeBytes) {
			return fmt.Errorf("failed to parse certificate '%v': %v%v", verifyMeCertPath, err, LegacyEd25519Hint)
		}
		return fmt.Errorf("failed to parse certificate '%v': %v", verifyMeCertPath, err)
	}

	err = VerifyHybrid(verifyMe, caCert, x509.VerifyOptions{
		KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageAny},
	})

	if verbose {
		if err != nil {
			fmt.Println("The certificate failed verification.")
		} else {
			fmt.Println("The certificate is valid and signed by the CA (both ML-DSA-87 and P-521).")
		}
	}
	return err
}

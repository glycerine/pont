package selfcert

import (
	"bytes"
	"fmt"
	"log"
	"os"
	"path/filepath"
)

// Step2_MakeHybridPrivateKey makes a new ML-DSA-87 + P-521 hybrid
// private key and saves it to odirCert/name.key.
// name might be "client" or "node"; odirCert default might be "static/certs/client".
func Step2_MakeHybridPrivateKey(name string, odirCert string, verbose, encrypt bool) (privKey *HybridPrivateKey, err error) {

	os.MkdirAll(odirCert, 0700)
	ownerOnly(odirCert)

	keyPath := fmt.Sprintf("%v%v%v.key", odirCert, sep, name)

	privKey, err = GenerateHybridKeyToPath(keyPath, verbose, encrypt, name)
	if err != nil {
		log.Fatalf("Error generating hybrid ML-DSA-87 + P-521 key: %v", err)
	}
	return
}

// GenerateHybridKeyToPath generates a hybrid key pair and saves
// the private key to privateKeyPath.
func GenerateHybridKeyToPath(privateKeyPath string, verbose, encrypt bool, name string) (*HybridPrivateKey, error) {
	privKey, err := GenerateHybridKey()
	if err != nil {
		return nil, err
	}
	if encrypt {
		fmt.Printf("Setting pass phrase for the '%v' private key in '%v'.\n", name, privateKeyPath)
	}
	if err := SaveHybridPrivateKey(privKey, privateKeyPath, encrypt); err != nil {
		return nil, fmt.Errorf("saving private key for '%v' at path '%v': %w", name, privateKeyPath, err)
	}
	if verbose {
		log.Printf("Private key saved to %s\n", privateKeyPath)
	}
	return privKey, nil
}

// SaveHybridPrivateKey writes k to path as one greenpack
// PEM block (see MarshalHybridPrivateKeyPEM). If encrypt, the
// PEM text is encrypted under a pass phrase read
// from the terminal (Argon2id + AES-GCM).
func SaveHybridPrivateKey(k *HybridPrivateKey, path string, encrypt bool) error {
	pemBytes, err := MarshalHybridPrivateKeyPEM(k)
	if err != nil {
		return err
	}
	odir := filepath.Dir(path)
	if err := os.MkdirAll(odir, 0700); err != nil {
		return fmt.Errorf("could not MkdirAll for odir='%v': '%v'", odir, err)
	}
	ownerOnly(odir)

	if encrypt {
		if err := SavePrivateKeyToPathUnderPassphrase(pemBytes, path); err != nil {
			return err
		}
		return ownerOnly(path)
	}
	fd, err := os.Create(path)
	if err != nil {
		return err
	}
	ownerOnly(path)
	if err := writeAll(fd, pemBytes); err != nil {
		fd.Close()
		return err
	}
	return fd.Close()
}

// LoadHybridPrivateKey loads a hybrid private key from path,
// prompting for the pass phrase if the file is encrypted.
// keyPEM is the un-encrypted PEM text of the key.
func LoadHybridPrivateKey(path string) (k *HybridPrivateKey, keyPEM []byte, err error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, fmt.Errorf("unable to read private key file: %w", err)
	}
	if bytes.Contains(data, []byte("BEGIN ENCRYPTED PRIVATE KEY")) {
		return LoadEncryptedHybridPrivateKey(path)
	}
	k, err = ParseHybridPrivateKeyPEM(data)
	if err != nil {
		if looksLikeLegacyEd25519(data) {
			return nil, nil, fmt.Errorf("private key file '%v': %w%v", path, err, LegacyEd25519Hint)
		}
		return nil, nil, fmt.Errorf("private key file '%v': %w", path, err)
	}
	return k, data, nil
}

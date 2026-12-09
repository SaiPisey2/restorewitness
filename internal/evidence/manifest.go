package evidence

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

const (
	manifestName = "manifest.json"
	sigName      = "manifest.sig"
	// ManifestSchema identifies the manifest format.
	ManifestSchema = "restorewitness.dev/manifest/v1"
)

// Manifest lists the sha256 of every bundle file and the signing key.
type Manifest struct {
	Schema      string            `json:"schema"`
	Files       map[string]string `json:"files"`
	PublicKey   string            `json:"publicKey"`
	Fingerprint string            `json:"fingerprint"`
	SignedAt    time.Time         `json:"signedAt"`
}

func hashFile(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

// Sign hashes the files in dir and writes manifest.json and manifest.sig.
func Sign(dir string, priv ed25519.PrivateKey, now time.Time) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, n := range []string{manifestName, sigName} {
		if fi, err := os.Lstat(filepath.Join(dir, n)); err == nil && !fi.Mode().IsRegular() {
			return fmt.Errorf("evidence: %s exists and is not a regular file", n)
		}
	}
	files := map[string]string{}
	for _, e := range entries {
		name := e.Name()
		if name == manifestName || name == sigName {
			continue
		}
		if !e.Type().IsRegular() {
			return fmt.Errorf("evidence: %s is not a regular file", name)
		}
		h, err := hashFile(filepath.Join(dir, name))
		if err != nil {
			return err
		}
		files[name] = h
	}
	pub := priv.Public().(ed25519.PublicKey)
	m := Manifest{
		Schema:      ManifestSchema,
		Files:       files,
		PublicKey:   base64.StdEncoding.EncodeToString(pub),
		Fingerprint: Fingerprint(pub),
		SignedAt:    now.UTC(),
	}
	body, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	body = append(body, '\n')
	if err := os.WriteFile(filepath.Join(dir, manifestName), body, 0o644); err != nil {
		return err
	}
	sig := base64.StdEncoding.EncodeToString(ed25519.Sign(priv, body)) + "\n"
	return os.WriteFile(filepath.Join(dir, sigName), []byte(sig), 0o644)
}

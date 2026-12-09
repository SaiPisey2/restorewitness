package evidence

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// VerifyResult is the outcome of verifying a bundle.
type VerifyResult struct {
	OK          bool
	Fingerprint string
	KeyPinned   bool
	Problems    []string
}

// Verify checks a bundle; only an unreadable dir is an error, all else is a Problem.
func Verify(dir, expectFingerprint string, pub ed25519.PublicKey) (VerifyResult, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return VerifyResult{}, err
	}
	var res VerifyResult
	problem := func(f string, a ...any) { res.Problems = append(res.Problems, fmt.Sprintf(f, a...)) }
	finish := func() (VerifyResult, error) {
		res.OK = len(res.Problems) == 0
		return res, nil
	}

	body, err := os.ReadFile(filepath.Join(dir, manifestName))
	if err != nil {
		problem("bad manifest: %v", err)
		return finish()
	}
	var m Manifest
	if err := json.Unmarshal(body, &m); err != nil {
		problem("bad manifest: %v", err)
		return finish()
	}
	if m.Schema != ManifestSchema {
		problem("bad manifest: unsupported schema")
		return finish()
	}
	raw, err := base64.StdEncoding.DecodeString(m.PublicKey)
	if err != nil || len(raw) != ed25519.PublicKeySize {
		problem("bad manifest: invalid public key")
		return finish()
	}
	key := ed25519.PublicKey(raw)
	res.Fingerprint = Fingerprint(key)

	pin := expectFingerprint
	if pin == "" && pub != nil {
		pin = Fingerprint(pub)
	}
	if pin != "" {
		if pin == res.Fingerprint {
			res.KeyPinned = true
		} else {
			problem("key mismatch: expected %s, bundle signed by %s", pin, res.Fingerprint)
		}
	}

	sigB, err := os.ReadFile(filepath.Join(dir, sigName))
	var sig []byte
	if err == nil {
		sig, err = base64.StdEncoding.DecodeString(strings.TrimSpace(string(sigB)))
	}
	if err != nil || !ed25519.Verify(key, body, sig) {
		problem("bad signature")
	}

	seen := map[string]bool{}
	for _, e := range entries {
		name := e.Name()
		if name == manifestName || name == sigName {
			continue
		}
		seen[name] = true
		want, ok := m.Files[name]
		switch {
		case !ok:
			problem("unexpected file: %s", name)
		case !e.Type().IsRegular():
			problem("not a regular file: %s", name)
		default:
			got, err := hashFile(filepath.Join(dir, name))
			if err != nil {
				problem("hash mismatch: %s: %v", name, err)
			} else if got != want {
				problem("hash mismatch: %s", name)
			}
		}
	}
	var missing []string
	for name := range m.Files {
		if !seen[name] {
			missing = append(missing, name)
		}
	}
	sort.Strings(missing)
	for _, name := range missing {
		problem("missing file: %s", name)
	}
	return finish()
}

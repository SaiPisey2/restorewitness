package evidence

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

var bundleFiles = []string{"report.json", "report.md", "junit.xml", "metrics.prom"}

func newBundle(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for _, f := range bundleFiles {
		if err := os.WriteFile(filepath.Join(dir, f), []byte("content of "+f+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func signedBundle(t *testing.T) (string, ed25519.PrivateKey) {
	t.Helper()
	priv, err := GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	dir := newBundle(t)
	if err := Sign(dir, priv, time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	return dir, priv
}

func pubOf(priv ed25519.PrivateKey) ed25519.PublicKey { return priv.Public().(ed25519.PublicKey) }

func TestFingerprintFormat(t *testing.T) {
	priv, err := GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	fp := Fingerprint(pubOf(priv))
	if !regexp.MustCompile(`^SHA256:[A-Za-z0-9+/]{43}$`).MatchString(fp) {
		t.Fatalf("bad fingerprint %q", fp)
	}
}

func TestKeyPairRoundTrip(t *testing.T) {
	priv, _ := GenerateKey()
	prefix := filepath.Join(t.TempDir(), "rw")
	if err := WriteKeyPair(prefix, priv); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(prefix + ".key")
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("key mode %v", st.Mode().Perm())
	}
	gotPriv, err := LoadPrivateKey(prefix + ".key")
	if err != nil || !gotPriv.Equal(priv) {
		t.Fatalf("private round trip: %v", err)
	}
	gotPub, err := LoadPublicKey(prefix + ".pub")
	if err != nil || !gotPub.Equal(pubOf(priv)) {
		t.Fatalf("public round trip: %v", err)
	}
	if err := WriteKeyPair(prefix, priv); err == nil {
		t.Fatal("expected refusal to overwrite")
	}
}

func TestSignVerifyOK(t *testing.T) {
	dir, priv := signedBundle(t)
	fp := Fingerprint(pubOf(priv))
	res, err := Verify(dir, fp, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !res.OK || !res.KeyPinned || res.Fingerprint != fp || len(res.Problems) != 0 {
		t.Fatalf("unexpected result %+v", res)
	}
	res, err = Verify(dir, "", pubOf(priv))
	if err != nil || !res.OK {
		t.Fatalf("verify with pub file: %+v %v", res, err)
	}
}

func TestVerifyUnpinnedStillOK(t *testing.T) {
	dir, priv := signedBundle(t)
	res, err := Verify(dir, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if !res.OK || res.KeyPinned || res.Fingerprint != Fingerprint(pubOf(priv)) {
		t.Fatalf("unexpected result %+v", res)
	}
}

func TestVerifyTamperCases(t *testing.T) {
	other, _ := GenerateKey()
	pinOfSigner := "@signer"
	cases := []struct {
		name   string
		mutate func(dir string) error
		expect string
		pub    ed25519.PublicKey
		want   string
	}{
		{"modified file", func(d string) error {
			return os.WriteFile(filepath.Join(d, "report.md"), []byte("tampered"), 0o644)
		}, "", nil, "hash mismatch: report.md"},
		{"deleted file", func(d string) error {
			return os.Remove(filepath.Join(d, "junit.xml"))
		}, "", nil, "missing file: junit.xml"},
		{"extra file", func(d string) error {
			return os.WriteFile(filepath.Join(d, "extra.txt"), []byte("x"), 0o644)
		}, "", nil, "unexpected file: extra.txt"},
		{"file replaced by dir", func(d string) error {
			if err := os.Remove(filepath.Join(d, "report.json")); err != nil {
				return err
			}
			return os.Mkdir(filepath.Join(d, "report.json"), 0o755)
		}, "", nil, "not a regular file: report.json"},
		{"manifest edited", func(d string) error {
			b, err := os.ReadFile(filepath.Join(d, "manifest.json"))
			if err != nil {
				return err
			}
			return os.WriteFile(filepath.Join(d, "manifest.json"), []byte(strings.Replace(string(b), "2026", "2027", 1)), 0o644)
		}, "", nil, "bad signature"},
		{"signature garbage", func(d string) error {
			return os.WriteFile(filepath.Join(d, "manifest.sig"), []byte("!!!notbase64\n"), 0o644)
		}, "", nil, "bad signature"},
		{"manifest not json", func(d string) error {
			return os.WriteFile(filepath.Join(d, "manifest.json"), []byte("{nope"), 0o644)
		}, "", nil, "bad manifest"},
		{"signature missing", func(d string) error {
			return os.Remove(filepath.Join(d, "manifest.sig"))
		}, "", nil, "bad signature"},
		{"symlink replacing listed file", func(d string) error {
			if err := os.Remove(filepath.Join(d, "report.md")); err != nil {
				return err
			}
			return os.Symlink("report.json", filepath.Join(d, "report.md"))
		}, "", nil, "not a regular file: report.md"},
		{"tampered file with correct pin", func(d string) error {
			return os.WriteFile(filepath.Join(d, "report.md"), []byte("tampered"), 0o644)
		}, pinOfSigner, nil, "hash mismatch: report.md"},
		{"swapped publicKey in manifest", func(d string) error {
			b, err := os.ReadFile(filepath.Join(d, "manifest.json"))
			if err != nil {
				return err
			}
			var m Manifest
			if err := json.Unmarshal(b, &m); err != nil {
				return err
			}
			m.PublicKey = base64.StdEncoding.EncodeToString(pubOf(other))
			nb, err := json.MarshalIndent(m, "", "  ")
			if err != nil {
				return err
			}
			return os.WriteFile(filepath.Join(d, "manifest.json"), append(nb, '\n'), 0o644)
		}, "", nil, "bad signature"},
		{"unsupported schema", func(d string) error {
			b, err := os.ReadFile(filepath.Join(d, "manifest.json"))
			if err != nil {
				return err
			}
			return os.WriteFile(filepath.Join(d, "manifest.json"), []byte(strings.Replace(string(b), "manifest/v1", "manifest/v9", 1)), 0o644)
		}, "", nil, "bad manifest: unsupported schema"},
		{"wrong pin", func(string) error { return nil }, Fingerprint(pubOf(other)), nil, "key mismatch: expected " + Fingerprint(pubOf(other))},
		{"wrong pub file", func(string) error { return nil }, "", pubOf(other), "key mismatch"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir, priv := signedBundle(t)
			if err := c.mutate(dir); err != nil {
				t.Fatal(err)
			}
			expect := c.expect
			if expect == pinOfSigner {
				expect = Fingerprint(pubOf(priv))
			}
			res, err := Verify(dir, expect, c.pub)
			if err != nil {
				t.Fatal(err)
			}
			if res.OK {
				t.Fatalf("expected failure, got %+v", res)
			}
			if res.KeyPinned != (c.expect == pinOfSigner) {
				t.Fatalf("KeyPinned = %v in %+v", res.KeyPinned, res)
			}
			found := false
			for _, p := range res.Problems {
				if strings.Contains(p, c.want) {
					found = true
				}
			}
			if !found {
				t.Fatalf("want problem %q in %v", c.want, res.Problems)
			}
		})
	}
}

func TestVerifyUnreadableDir(t *testing.T) {
	if _, err := Verify(filepath.Join(t.TempDir(), "nope"), "", nil); err == nil {
		t.Fatal("expected error")
	}
}

func TestSignRejectsSubdir(t *testing.T) {
	priv, _ := GenerateKey()
	dir := newBundle(t)
	os.Mkdir(filepath.Join(dir, "sub"), 0o755)
	if err := Sign(dir, priv, time.Now()); err == nil {
		t.Fatal("expected error for subdir")
	}
	dir = newBundle(t)
	os.Symlink("report.md", filepath.Join(dir, "link"))
	if err := Sign(dir, priv, time.Now()); err == nil {
		t.Fatal("expected error for symlink")
	}
}

func TestSignRejectsSymlinkedManifest(t *testing.T) {
	priv, _ := GenerateKey()
	dir := newBundle(t)
	if err := os.Symlink("report.md", filepath.Join(dir, "manifest.sig")); err != nil {
		t.Fatal(err)
	}
	if err := Sign(dir, priv, time.Now()); err == nil {
		t.Fatal("expected error for symlinked manifest.sig")
	}
}

func TestVerifyUnreadableFileReportsCause(t *testing.T) {
	dir, _ := signedBundle(t)
	p := filepath.Join(dir, "report.md")
	if err := os.Chmod(p, 0); err != nil {
		t.Fatal(err)
	}
	if f, err := os.Open(p); err == nil {
		f.Close()
		t.Skip("file still readable (root?)")
	}
	res, err := Verify(dir, "", nil)
	if err != nil || res.OK {
		t.Fatalf("got %+v %v", res, err)
	}
	if len(res.Problems) != 1 || !strings.HasPrefix(res.Problems[0], "hash mismatch: report.md: ") {
		t.Fatalf("problems %v", res.Problems)
	}
}

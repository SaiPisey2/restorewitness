package evidence

import (
	"crypto/ed25519"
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
	cases := []struct {
		name   string
		mutate func(t *testing.T, dir string)
		expect string
		pub    ed25519.PublicKey
		want   string
	}{
		{"modified file", func(t *testing.T, d string) {
			os.WriteFile(filepath.Join(d, "report.md"), []byte("tampered"), 0o644)
		}, "", nil, "hash mismatch: report.md"},
		{"deleted file", func(t *testing.T, d string) {
			os.Remove(filepath.Join(d, "junit.xml"))
		}, "", nil, "missing file: junit.xml"},
		{"extra file", func(t *testing.T, d string) {
			os.WriteFile(filepath.Join(d, "extra.txt"), []byte("x"), 0o644)
		}, "", nil, "unexpected file: extra.txt"},
		{"file replaced by dir", func(t *testing.T, d string) {
			os.Remove(filepath.Join(d, "report.json"))
			os.Mkdir(filepath.Join(d, "report.json"), 0o755)
		}, "", nil, "not a regular file: report.json"},
		{"manifest edited", func(t *testing.T, d string) {
			b, _ := os.ReadFile(filepath.Join(d, "manifest.json"))
			os.WriteFile(filepath.Join(d, "manifest.json"), []byte(strings.Replace(string(b), "2026", "2027", 1)), 0o644)
		}, "", nil, "bad signature"},
		{"signature garbage", func(t *testing.T, d string) {
			os.WriteFile(filepath.Join(d, "manifest.sig"), []byte("!!!notbase64\n"), 0o644)
		}, "", nil, "bad signature"},
		{"manifest not json", func(t *testing.T, d string) {
			os.WriteFile(filepath.Join(d, "manifest.json"), []byte("{nope"), 0o644)
		}, "", nil, "bad manifest"},
		{"wrong pin", func(t *testing.T, d string) {}, Fingerprint(pubOf(other)), nil, "key mismatch: expected " + Fingerprint(pubOf(other))},
		{"wrong pub file", func(t *testing.T, d string) {}, "", pubOf(other), "key mismatch"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir, _ := signedBundle(t)
			c.mutate(t, dir)
			res, err := Verify(dir, c.expect, c.pub)
			if err != nil {
				t.Fatal(err)
			}
			if res.OK || res.KeyPinned {
				t.Fatalf("expected failure, got %+v", res)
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

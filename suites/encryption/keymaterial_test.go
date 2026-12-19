package encryption_test

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

var identityOnAPage = regexp.MustCompile(`(?i)AGE-SECRET-KEY-(PQ-)?1[A-Z0-9]{20,}`)

func carriesKeyMaterial(surface []byte, materials []string) bool {
	if identityOnAPage.Match(surface) {
		return true
	}
	for _, m := range materials {
		raw := []byte(strings.TrimSpace(m))
		if len(raw) == 0 {
			continue
		}
		for _, rendering := range []string{
			string(raw),
			strings.ToLower(string(raw)),
			base64.StdEncoding.EncodeToString(raw),
			base64.RawStdEncoding.EncodeToString(raw),
			base64.RawURLEncoding.EncodeToString(raw),
			hex.EncodeToString(raw),
		} {
			if bytes.Contains(surface, []byte(rendering)) {
				return true
			}
		}
	}
	return false
}

func (d *deployment) keyMaterials() []string {
	var materials []string
	files := append([]string{}, d.keyFiles...)
	managed, _ := filepath.Glob(filepath.Join(d.work, "retained_copy_keys", "*.key"))
	files = append(files, managed...)
	for _, f := range files {
		if raw, err := os.ReadFile(f); err == nil {
			materials = append(materials, string(raw))
		}
	}
	return materials
}

func (d *deployment) assertNoKeyMaterialAnywhere() {
	if d.t.Failed() {
		return
	}
	materials := d.keyMaterials()
	if len(materials) == 0 {
		d.t.Errorf("no key file was found to scan for, so the scan below would prove nothing")
		return
	}
	if carriesKeyMaterial(d.transcript.buf.Bytes(), materials) {
		d.t.Errorf("key material is in what retnd printed during this case:\n%s", d.transcript.String())
	}
	keyDirs := map[string]bool{
		filepath.Join(d.work, "keys"):               true,
		filepath.Join(d.work, "retained_copy_keys"): true,
	}
	err := filepath.WalkDir(d.work, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if keyDirs[path] {
				return filepath.SkipDir
			}
			return nil
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if carriesKeyMaterial(raw, materials) {
			d.t.Errorf("key material is in %s", path)
		}
		return nil
	})
	if err != nil {
		d.t.Errorf("scanning %s: %v", d.work, err)
	}
}

func TestTheKeyMaterialScannerCanFail_1517(t *testing.T) {
	path := writeAgeIdentity(t, t.TempDir(), "k.txt")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	material := strings.TrimSpace(string(raw))
	clean := []byte("k1234: superseded, suite age/v1, 3 ACTIVE copies")
	if carriesKeyMaterial(clean, []string{material}) {
		t.Fatalf("the scanner sees key material in a line that has none")
	}
	for name, surface := range map[string][]byte{
		"the identity itself":        []byte("provider: " + material),
		"its base64 form":            []byte("provider: " + base64.StdEncoding.EncodeToString([]byte(material))),
		"its hex form":               []byte("provider: " + hex.EncodeToString([]byte(material))),
		"another identity shape":     []byte("AGE-SECRET-KEY-1QQQQQQQQQQQQQQQQQQQQQQQQQQQQQ"),
		"its lowercase form":         []byte("provider: " + strings.ToLower(material)),
		"another lowercase identity": []byte("age-secret-key-1qqqqqqqqqqqqqqqqqqqqqqqqqqqqq"),
	} {
		if !carriesKeyMaterial(surface, []string{material}) {
			t.Errorf("the scanner missed %s", name)
		}
	}
}

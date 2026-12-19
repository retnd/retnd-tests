package encryption_test

import (
	"crypto/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const bech32Charset = "qpzry9x8gf2tvdw0s3jn54khce6mua7l"

func bech32Polymod(values []byte) uint32 {
	generators := []uint32{0x3b6a57b2, 0x26508e6d, 0x1ea119fa, 0x3d4233dd, 0x2a1462b3}
	chk := uint32(1)
	for _, v := range values {
		top := chk >> 25
		chk = (chk&0x1ffffff)<<5 ^ uint32(v)
		for i := 0; i < 5; i++ {
			if (top>>uint(i))&1 == 1 {
				chk ^= generators[i]
			}
		}
	}
	return chk
}

func bech32Encode(hrp string, data []byte) string {
	var expanded []byte
	for _, c := range hrp {
		expanded = append(expanded, byte(c>>5))
	}
	expanded = append(expanded, 0)
	for _, c := range hrp {
		expanded = append(expanded, byte(c&31))
	}
	var fiveBit []byte
	acc, bits := 0, 0
	for _, b := range data {
		acc = acc<<8 | int(b)
		bits += 8
		for bits >= 5 {
			bits -= 5
			fiveBit = append(fiveBit, byte(acc>>uint(bits))&31)
		}
	}
	if bits > 0 {
		fiveBit = append(fiveBit, byte(acc<<uint(5-bits))&31)
	}
	poly := bech32Polymod(append(append(expanded, fiveBit...), 0, 0, 0, 0, 0, 0)) ^ 1
	var out strings.Builder
	out.WriteString(hrp + "1")
	for _, v := range fiveBit {
		out.WriteByte(bech32Charset[v])
	}
	for i := 0; i < 6; i++ {
		out.WriteByte(bech32Charset[byte(poly>>uint(5*(5-i)))&31])
	}
	return out.String()
}

func writeAgeIdentity(t *testing.T, dir, name string) string {
	t.Helper()
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		t.Fatalf("reading random bytes: %v", err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("creating %s: %v", dir, err)
	}
	path := filepath.Join(dir, name)
	identity := strings.ToUpper(bech32Encode("age-secret-key-", raw)) + "\n"
	if err := os.WriteFile(path, []byte(identity), 0o600); err != nil {
		t.Fatalf("writing %s: %v", path, err)
	}
	return path
}

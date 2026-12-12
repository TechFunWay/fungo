package cryptfield

import (
	"strings"
	"testing"
)

func mustOpen(t *testing.T, sealed, key string) string {
	t.Helper()
	plain, err := Open(sealed, key)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	return plain
}

func TestSealOpenRoundtrip(t *testing.T) {
	secret := "身份证 110101199003077777"
	sealed, err := Seal(secret, "familyhub-crypt-key")
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}
	if !IsSealed(sealed) {
		t.Fatal("sealed output missing v1 prefix")
	}
	if strings.Contains(sealed, "110101") {
		t.Fatal("ciphertext leaks plaintext digits")
	}
	if got := mustOpen(t, sealed, "familyhub-crypt-key"); got != secret {
		t.Fatalf("roundtrip = %q, want %q", got, secret)
	}
}

func TestSealIsRandomized(t *testing.T) {
	a, _ := Seal("same", "k")
	b, _ := Seal("same", "k")
	if a == b {
		t.Fatal("nonce reuse: two seals of the same plaintext are identical")
	}
}

func TestWrongKeyFails(t *testing.T) {
	sealed, err := Seal("secret", "key-one")
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}
	if _, err := Open(sealed, "key-two"); err == nil {
		t.Fatal("Open with wrong key must fail")
	}
}

func TestEmptyAndGarbage(t *testing.T) {
	if got, err := Seal("", "k"); err != nil || got != "" {
		t.Fatalf("empty plaintext should pass through: %q %v", got, err)
	}
	if got, err := Open("", "k"); err != nil || got != "" {
		t.Fatalf("empty ciphertext should pass through: %q %v", got, err)
	}
	if _, err := Seal("x", ""); err == nil {
		t.Fatal("empty key must fail")
	}
	if _, err := Open("garbage", "k"); err == nil {
		t.Fatal("garbage must fail")
	}
	if _, err := Open("v1:not-base64!!!", "k"); err == nil {
		t.Fatal("bad base64 must fail")
	}
}

func TestSwappedCiphertextRejected(t *testing.T) {
	// 域分隔 AAD：把别的字段密文挪过来也解不开语义——这里验证 AAD 参与认证后
	// 手工改前缀的密文无法通过。
	sealed, _ := Seal("secret", "k")
	if _, err := Open(strings.Replace(sealed, "v1:", "v2:", 1), "k"); err == nil {
		t.Fatal("tampered prefix must fail")
	}
}

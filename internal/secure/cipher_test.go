package secure

import (
	"bytes"
	"encoding/base64"
	"strings"
	"testing"
)

func TestEncryptDecryptRoundTrip(t *testing.T) {
	key := bytes.Repeat([]byte{0x42}, 32)
	c, err := NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	first, err := c.Encrypt([]byte("nh_send_secret"))
	if err != nil {
		t.Fatal(err)
	}
	second, err := c.Encrypt([]byte("nh_send_secret"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(first, Prefix) || !IsEncrypted(first) {
		t.Fatalf("ciphertext = %q", first)
	}
	if strings.Contains(first, "nh_send_secret") {
		t.Fatal("ciphertext contains plaintext")
	}
	if first == second {
		t.Fatal("encryptions must use unique nonces")
	}
	got, err := c.Decrypt(first)
	if err != nil || string(got) != "nh_send_secret" {
		t.Fatalf("got=%q err=%v", got, err)
	}
}

func TestDecryptWithWrongKeyFails(t *testing.T) {
	c, err := NewCipher(bytes.Repeat([]byte{0x42}, 32))
	if err != nil {
		t.Fatal(err)
	}
	encrypted, err := c.Encrypt([]byte("nh_send_secret"))
	if err != nil {
		t.Fatal(err)
	}

	wrong, err := NewCipher(bytes.Repeat([]byte{0x43}, 32))
	if err != nil {
		t.Fatal(err)
	}
	got, err := wrong.Decrypt(encrypted)
	if err == nil {
		t.Fatalf("decrypt with wrong key succeeded: %q", got)
	}
	if strings.Contains(err.Error(), "nh_send_secret") {
		t.Fatalf("error leaks plaintext: %v", err)
	}
}

func TestDecryptTamperedCiphertextFails(t *testing.T) {
	c, err := NewCipher(bytes.Repeat([]byte{0x42}, 32))
	if err != nil {
		t.Fatal(err)
	}
	encrypted, err := c.Encrypt([]byte("nh_send_secret"))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(encrypted, Prefix))
	if err != nil {
		t.Fatal(err)
	}
	raw[len(raw)-1] ^= 0x01
	tampered := Prefix + base64.RawURLEncoding.EncodeToString(raw)

	got, err := c.Decrypt(tampered)
	if err == nil {
		t.Fatalf("decrypt tampered ciphertext succeeded: %q", got)
	}
}

func TestNewCipherRejectsInvalidKeyLengths(t *testing.T) {
	for _, size := range []int{16, 31, 33} {
		c, err := NewCipher(bytes.Repeat([]byte{0x42}, size))
		if err == nil {
			t.Fatalf("NewCipher(%d bytes) succeeded: %v", size, c)
		}
	}
}

func TestDecryptRequiresPrefix(t *testing.T) {
	c, err := NewCipher(bytes.Repeat([]byte{0x42}, 32))
	if err != nil {
		t.Fatal(err)
	}
	if IsEncrypted("plain") {
		t.Fatal("IsEncrypted(plain) = true")
	}
	if got, err := c.Decrypt("plain"); err == nil {
		t.Fatalf("Decrypt(plain) succeeded: %q", got)
	}
}

func TestNilCipherReturnsError(t *testing.T) {
	var c *Cipher
	if _, err := c.Encrypt([]byte("secret")); err == nil {
		t.Fatal("nil Cipher.Encrypt succeeded")
	}
	if _, err := c.Decrypt(Prefix + "AAAA"); err == nil {
		t.Fatal("nil Cipher.Decrypt succeeded")
	}
}

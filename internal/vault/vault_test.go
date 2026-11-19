package vault

import (
	"errors"
	"testing"
)

func TestEncryptDecryptRotationAndBinding(t *testing.T) {
	k1, _ := GenerateKey()
	k2, _ := GenerateKey()

	old, err := ParseKeyring("1:"+k1, 1)
	if err != nil {
		t.Fatal(err)
	}
	ct, v, err := old.Encrypt([]byte("smtp-secret"), AAD("proj-a", "EMAIL"))
	if err != nil || v != 1 {
		t.Fatal(err, v)
	}

	// After rotation both keys are loaded; new writes use v2, v1 still opens.
	rotated, err := ParseKeyring("1:"+k1+",2:"+k2, 2)
	if err != nil {
		t.Fatal(err)
	}
	if pt, err := rotated.Decrypt(ct, 1, AAD("proj-a", "EMAIL")); err != nil || string(pt) != "smtp-secret" {
		t.Fatalf("v1 decrypt after rotation: %v %q", err, pt)
	}

	// Ciphertext copied to another project/channel must not open.
	if _, err := rotated.Decrypt(ct, 1, AAD("proj-b", "EMAIL")); !errors.Is(err, ErrDecryptFailed) {
		t.Fatalf("cross-project decrypt: %v", err)
	}
	if _, err := rotated.Decrypt(ct, 1, AAD("proj-a", "PUSH")); !errors.Is(err, ErrDecryptFailed) {
		t.Fatalf("cross-channel decrypt: %v", err)
	}
	if _, err := rotated.Decrypt(ct, 9, AAD("proj-a", "EMAIL")); !errors.Is(err, ErrUnknownVersion) {
		t.Fatalf("unknown version: %v", err)
	}

	empty, _ := ParseKeyring("", 1)
	if _, _, err := empty.Encrypt([]byte("x"), nil); !errors.Is(err, ErrNoKeys) {
		t.Fatal("empty keyring must refuse to encrypt")
	}
	if _, err := ParseKeyring("1:short", 1); err == nil {
		t.Fatal("short key accepted")
	}
	if _, err := ParseKeyring("1:"+k1, 2); err == nil {
		t.Fatal("missing active version accepted")
	}
}

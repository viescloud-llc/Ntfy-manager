package secret

import (
	"bytes"
	"strings"
	"testing"
)

const testSecret = "0123456789abcdef0123456789abcdef"

func TestBoxRoundTrip(t *testing.T) {
	box, err := New(testSecret)
	if err != nil {
		t.Fatal(err)
	}
	plain := []byte(`{"token":"tk_example"}`)
	a, _ := box.Seal(plain)
	b, _ := box.Seal(plain)
	if bytes.Equal(a, b) {
		t.Error("two encryptions of the same text must differ")
	}
	if bytes.Contains(a, []byte("tk_example")) {
		t.Error("ciphertext contains the plaintext")
	}
	got, err := box.Open(a)
	if err != nil || !bytes.Equal(got, plain) {
		t.Errorf("round trip failed: %q %v", got, err)
	}

	a[len(a)-1] ^= 1
	if _, err := box.Open(a); err != ErrDecrypt {
		t.Errorf("tampered data must not open, got %v", err)
	}
	other, _ := New(strings.Repeat("z", MinLength))
	if _, err := other.Open(b); err != ErrDecrypt {
		t.Errorf("another secret must not open the data, got %v", err)
	}
	if _, err := box.Open([]byte("short")); err != ErrDecrypt {
		t.Errorf("truncated data must not open, got %v", err)
	}
}

func TestSecretLength(t *testing.T) {
	if _, err := New("too short"); err == nil {
		t.Error("a short secret must be refused")
	}
}

func TestSessionHashDependsOnSecret(t *testing.T) {
	a, _ := New(testSecret)
	b, _ := New(strings.Repeat("z", MinLength))
	if bytes.Equal(a.SessionHash("token"), b.SessionHash("token")) {
		t.Error("session hashes must change with the secret")
	}
	if !bytes.Equal(a.SessionHash("token"), a.SessionHash("token")) {
		t.Error("session hashes must be stable")
	}
}

func TestPasswords(t *testing.T) {
	hash, err := HashPassword("correct horse battery")
	if err != nil {
		t.Fatal(err)
	}
	if !CheckPassword(hash, "correct horse battery") {
		t.Error("the right password must verify")
	}
	if CheckPassword(hash, "wrong") || CheckPassword("not a hash", "x") || CheckPassword("", "") {
		t.Error("a wrong password or a broken hash must not verify")
	}
	again, _ := HashPassword("correct horse battery")
	if hash == again {
		t.Error("each hash must use its own salt")
	}
}

func TestRandomStrings(t *testing.T) {
	a, b := Token(40), Token(40)
	if len(a) != 40 || a == b {
		t.Errorf("tokens must be random and of the requested length: %q %q", a, b)
	}
	if got := LowerToken(24); strings.ToLower(got) != got {
		t.Errorf("LowerToken returned upper-case characters: %q", got)
	}
}

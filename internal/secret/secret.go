// Package secret holds everything derived from APP_SECRET, plus password and key hashing.
package secret

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"math/big"
	"strings"

	"golang.org/x/crypto/argon2"
	"golang.org/x/crypto/hkdf"
)

// MinLength is the shortest APP_SECRET the application accepts.
const MinLength = 32

// ErrDecrypt means the data was not encrypted with this APP_SECRET, or is damaged.
var ErrDecrypt = errors.New("cannot decrypt: wrong APP_SECRET or damaged data")

// Box encrypts stored secrets and keys the session hashes.
type Box struct {
	aead       cipher.AEAD
	sessionKey []byte
}

// New derives independent keys from the application secret.
func New(appSecret string) (*Box, error) {
	if len(appSecret) < MinLength {
		return nil, fmt.Errorf("APP_SECRET must be at least %d characters", MinLength)
	}
	derive := func(info string) ([]byte, error) {
		key := make([]byte, 32)
		_, err := io.ReadFull(hkdf.New(sha256.New, []byte(appSecret), []byte("ntfy-manager/v1"), []byte(info)), key)
		return key, err
	}
	encKey, err := derive("encryption")
	if err != nil {
		return nil, err
	}
	sessionKey, err := derive("sessions")
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(encKey)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &Box{aead: aead, sessionKey: sessionKey}, nil
}

// Seal encrypts plaintext with AES-256-GCM. The nonce is stored in front of the ciphertext.
func (b *Box) Seal(plaintext []byte) ([]byte, error) {
	nonce := make([]byte, b.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	return b.aead.Seal(nonce, nonce, plaintext, nil), nil
}

// Open reverses Seal.
func (b *Box) Open(data []byte) ([]byte, error) {
	n := b.aead.NonceSize()
	if len(data) < n {
		return nil, ErrDecrypt
	}
	out, err := b.aead.Open(nil, data[:n], data[n:], nil)
	if err != nil {
		return nil, ErrDecrypt
	}
	return out, nil
}

// SessionHash is what is stored for a session token, so a database leak does not yield usable sessions.
func (b *Box) SessionHash(token string) []byte {
	m := hmac.New(sha256.New, b.sessionKey)
	m.Write([]byte(token))
	return m.Sum(nil)
}

// HashKey hashes a high-entropy API key or token. These are random, so a plain SHA-256 is enough.
func HashKey(key string) []byte {
	sum := sha256.Sum256([]byte(key))
	return sum[:]
}

// Equal compares two hashes in constant time.
func Equal(a, b []byte) bool {
	return subtle.ConstantTimeCompare(a, b) == 1
}

const (
	lower    = "abcdefghijklmnopqrstuvwxyz"
	alnum    = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	lowerNum = "abcdefghijklmnopqrstuvwxyz0123456789"
)

// RandomString returns n characters drawn uniformly from alphabet.
func RandomString(n int, alphabet string) string {
	out := make([]byte, n)
	max := big.NewInt(int64(len(alphabet)))
	for i := range out {
		v, err := rand.Int(rand.Reader, max)
		if err != nil {
			panic("crypto/rand failed: " + err.Error())
		}
		out[i] = alphabet[v.Int64()]
	}
	return string(out)
}

// Token returns a random alphanumeric string, about 5.95 bits per character.
func Token(n int) string { return RandomString(n, alnum) }

// LowerToken returns a random lower-case alphanumeric string.
func LowerToken(n int) string { return RandomString(n, lowerNum) }

// LowerLetters returns random lower-case letters.
func LowerLetters(n int) string { return RandomString(n, lower) }

// Argon2id parameters for admin passwords.
const (
	argonTime    = 2
	argonMemory  = 64 * 1024
	argonThreads = 2
	argonKeyLen  = 32
)

// HashPassword returns an encoded argon2id hash.
func HashPassword(password string) (string, error) {
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	key := argon2.IDKey([]byte(password), salt, argonTime, argonMemory, argonThreads, argonKeyLen)
	return fmt.Sprintf("argon2id$%d$%d$%d$%s$%s", argonTime, argonMemory, argonThreads,
		base64.RawStdEncoding.EncodeToString(salt), base64.RawStdEncoding.EncodeToString(key)), nil
}

// CheckPassword verifies a password against a hash from HashPassword.
func CheckPassword(encoded, password string) bool {
	parts := strings.Split(encoded, "$")
	if len(parts) != 6 || parts[0] != "argon2id" {
		return false
	}
	var t, m uint32
	var p uint8
	if _, err := fmt.Sscanf(parts[1]+" "+parts[2]+" "+parts[3], "%d %d %d", &t, &m, &p); err != nil {
		return false
	}
	salt, err1 := base64.RawStdEncoding.DecodeString(parts[4])
	want, err2 := base64.RawStdEncoding.DecodeString(parts[5])
	if err1 != nil || err2 != nil || len(want) == 0 {
		return false
	}
	got := argon2.IDKey([]byte(password), salt, t, m, p, uint32(len(want)))
	return subtle.ConstantTimeCompare(got, want) == 1
}

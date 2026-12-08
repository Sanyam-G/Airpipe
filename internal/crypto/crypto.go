package crypto

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"io"

	"golang.org/x/crypto/nacl/secretbox"
)

const (
	KeySize   = 32
	NonceSize = 24
)

func GenerateKey() ([]byte, error) {
	key := make([]byte, KeySize)
	if _, err := io.ReadFull(rand.Reader, key); err != nil {
		return nil, err
	}
	return key, nil
}

func GenerateNonce() ([]byte, error) {
	nonce := make([]byte, NonceSize)
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return nil, err
	}
	return nonce, nil
}

func KeyToBase64(key []byte) string {
	return base64.RawURLEncoding.EncodeToString(key)
}

func KeyFromBase64(encoded string) ([]byte, error) {
	return base64.RawURLEncoding.DecodeString(encoded)
}

// Overhead is what Encrypt adds to a plaintext: the nonce in front and the
// authentication tag.
const Overhead = NonceSize + secretbox.Overhead

// Encrypt returns nonce | secretbox(plaintext) in one buffer of the final size.
func Encrypt(plaintext, key []byte) ([]byte, error) {
	return EncryptTo(make([]byte, 0, len(plaintext)+Overhead), plaintext, key)
}

// EncryptTo appends nonce | secretbox(plaintext) to dst and returns the
// extended slice. It allocates nothing when dst has Overhead plus
// len(plaintext) bytes of spare capacity. dst and plaintext must not overlap.
func EncryptTo(dst, plaintext, key []byte) ([]byte, error) {
	if len(key) != KeySize {
		return nil, errors.New("invalid key size")
	}
	var keyArray [KeySize]byte
	var nonceArray [NonceSize]byte
	copy(keyArray[:], key)
	if _, err := io.ReadFull(rand.Reader, nonceArray[:]); err != nil {
		return nil, err
	}
	dst = append(dst, nonceArray[:]...)
	return secretbox.Seal(dst, plaintext, &nonceArray, &keyArray), nil
}

func Decrypt(ciphertext, key []byte) ([]byte, error) {
	if len(key) != KeySize {
		return nil, errors.New("invalid key size")
	}
	if len(ciphertext) < NonceSize {
		return nil, errors.New("ciphertext too short")
	}
	var keyArray [KeySize]byte
	var nonceArray [NonceSize]byte
	copy(keyArray[:], key)
	copy(nonceArray[:], ciphertext[:NonceSize])
	plaintext, ok := secretbox.Open(nil, ciphertext[NonceSize:], &nonceArray, &keyArray)
	if !ok {
		return nil, errors.New("decryption failed")
	}
	return plaintext, nil
}

func EncryptChunk(chunk, key []byte) ([]byte, error) {
	return Encrypt(chunk, key)
}

func DecryptChunk(encryptedChunk, key []byte) ([]byte, error) {
	return Decrypt(encryptedChunk, key)
}

package backup

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"errors"

	"golang.org/x/crypto/argon2"
)

// Encrypted backups: magic | salt(16) | nonce(12) | AES-256-GCM(ciphertext), key = Argon2id(password).
var magic = []byte("PIBODENC1\n")

func IsEncrypted(b []byte) bool { return bytes.HasPrefix(b, magic) }

func key(password string, salt []byte) []byte {
	return argon2.IDKey([]byte(password), salt, 3, 64*1024, 2, 32)
}

func Encrypt(password string, plain []byte) ([]byte, error) {
	if len(password) < 8 {
		return nil, errors.New("password must be at least 8 characters")
	}
	salt := make([]byte, 16)
	rand.Read(salt)
	block, err := aes.NewCipher(key(password, salt))
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, gcm.NonceSize())
	rand.Read(nonce)
	out := append(append(append([]byte{}, magic...), salt...), nonce...)
	return gcm.Seal(out, nonce, plain, magic), nil
}

func Decrypt(password string, b []byte) ([]byte, error) {
	if !IsEncrypted(b) {
		return nil, errors.New("not an encrypted PiBod backup")
	}
	b = b[len(magic):]
	if len(b) < 16+12+16 {
		return nil, errors.New("encrypted backup is truncated")
	}
	block, err := aes.NewCipher(key(password, b[:16]))
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	plain, err := gcm.Open(nil, b[16:28], b[28:], magic)
	if err != nil {
		return nil, errors.New("wrong password or damaged file")
	}
	return plain, nil
}

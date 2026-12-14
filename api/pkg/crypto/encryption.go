package crypto

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"io"
	"os"

	"github.com/rs/zerolog/log"
	"golang.org/x/crypto/ssh"
)

// defaultEncryptionKeyMaterial is the value the key is derived from when
// HELIX_ENCRYPTION_KEY is unset. It is public, so data encrypted under it is
// only obfuscated. It is kept so existing installs can still decrypt their
// data; see WarnIfDefaultEncryptionKey.
const defaultEncryptionKeyMaterial = "helix-default-encryption-key"

// UsingDefaultEncryptionKey reports whether secrets at rest are encrypted with
// the publicly known default key: HELIX_ENCRYPTION_KEY is unset or set to the
// default's source string.
func UsingDefaultEncryptionKey() bool {
	key := os.Getenv("HELIX_ENCRYPTION_KEY")
	return key == "" || key == defaultEncryptionKeyMaterial
}

// WarnIfDefaultEncryptionKey logs a prominent error at startup when secrets at
// rest use the publicly known default key. The key is not switched
// automatically: data already encrypted under the default would become
// unreadable.
func WarnIfDefaultEncryptionKey() {
	if !UsingDefaultEncryptionKey() {
		return
	}
	log.Error().Msg("HELIX_ENCRYPTION_KEY is not set: stored credentials (provider API keys, git tokens, " +
		"SSH keys, OAuth and subscription credentials) are encrypted with a publicly known default key, " +
		"so anyone with a copy of the database can decrypt them. Set HELIX_ENCRYPTION_KEY to the output of " +
		"`openssl rand -hex 32` on new installs. Existing installs must re-enter or re-encrypt stored " +
		"credentials after changing it, because data encrypted with the old key cannot be read with the new one.")
}

// DefaultEncryptionKey returns the key derived from the public default
// material, the key in use whenever HELIX_ENCRYPTION_KEY was unset. Data
// written before an operator set HELIX_ENCRYPTION_KEY is encrypted under it.
func DefaultEncryptionKey() []byte {
	hash := sha256.Sum256([]byte(defaultEncryptionKeyMaterial))
	return hash[:]
}

// GetEncryptionKey retrieves the encryption key from the HELIX_ENCRYPTION_KEY environment variable.
// If not set, returns a default key with a warning (not recommended for production).
func GetEncryptionKey() ([]byte, error) {
	if key := os.Getenv("HELIX_ENCRYPTION_KEY"); key != "" {
		if len(key) == 64 { // Hex-encoded 32-byte key
			decoded, err := hex.DecodeString(key)
			if err == nil && len(decoded) == 32 {
				return decoded, nil
			}
		}
		// Use SHA-256 hash of the key if not exactly 32 bytes hex
		hash := sha256.Sum256([]byte(key))
		return hash[:], nil
	}

	// Fallback: use SHA-256 of a default value (not recommended for production)
	log.Warn().Msg("HELIX_ENCRYPTION_KEY not set, using default encryption key (INSECURE)")
	return DefaultEncryptionKey(), nil
}

// EncryptAES256GCM encrypts data using AES-256-GCM with the provided key
func EncryptAES256GCM(plaintext []byte, key []byte) (string, error) {
	if len(key) != 32 {
		return "", fmt.Errorf("encryption key must be 32 bytes for AES-256")
	}

	block, err := aes.NewCipher(key)
	if err != nil {
		return "", fmt.Errorf("failed to create cipher: %w", err)
	}

	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", fmt.Errorf("failed to create GCM: %w", err)
	}

	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", fmt.Errorf("failed to generate nonce: %w", err)
	}

	ciphertext := gcm.Seal(nonce, nonce, plaintext, nil)
	return base64.StdEncoding.EncodeToString(ciphertext), nil
}

// aesGCMEnvelopeMinLen is the shortest decoded EncryptAES256GCM output: a
// 12-byte nonce and a 16-byte tag around an empty plaintext.
const aesGCMEnvelopeMinLen = 12 + 16

// IsAES256GCMEnvelope reports whether value has the shape of EncryptAES256GCM
// output (standard base64 of at least nonce plus tag). It says nothing about
// which key wrote it. A value without this shape cannot be ciphertext from
// this package.
func IsAES256GCMEnvelope(value string) bool {
	decoded, err := base64.StdEncoding.DecodeString(value)
	return err == nil && len(decoded) >= aesGCMEnvelopeMinLen
}

// DecryptAES256GCM decrypts data using AES-256-GCM with the provided key
func DecryptAES256GCM(ciphertextB64 string, key []byte) ([]byte, error) {
	if len(key) != 32 {
		return nil, fmt.Errorf("decryption key must be 32 bytes for AES-256")
	}

	ciphertext, err := base64.StdEncoding.DecodeString(ciphertextB64)
	if err != nil {
		return nil, fmt.Errorf("failed to decode base64: %w", err)
	}

	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("failed to create cipher: %w", err)
	}

	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("failed to create GCM: %w", err)
	}

	if len(ciphertext) < gcm.NonceSize() {
		return nil, fmt.Errorf("ciphertext too short")
	}

	nonce, ciphertext := ciphertext[:gcm.NonceSize()], ciphertext[gcm.NonceSize():]
	plaintext, err := gcm.Open(nil, nonce, ciphertext, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to decrypt: %w", err)
	}

	return plaintext, nil
}

// GenerateSSHKeyPair generates a new SSH key pair
// keyType can be "ed25519" or "rsa" (defaults to ed25519)
func GenerateSSHKeyPair(keyType string) (privateKeyPEM string, publicKeyOpenSSH string, err error) {
	if keyType == "" {
		keyType = "ed25519"
	}

	switch keyType {
	case "ed25519":
		return generateEd25519KeyPair()
	case "rsa":
		return generateRSAKeyPair()
	default:
		return "", "", fmt.Errorf("unsupported key type: %s (supported: ed25519, rsa)", keyType)
	}
}

func generateEd25519KeyPair() (string, string, error) {
	// Generate Ed25519 key pair
	publicKey, privateKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return "", "", fmt.Errorf("failed to generate ed25519 key: %w", err)
	}

	// Convert to SSH format
	sshPublicKey, err := ssh.NewPublicKey(publicKey)
	if err != nil {
		return "", "", fmt.Errorf("failed to create SSH public key: %w", err)
	}

	// Encode private key to PEM
	privateKeyBytes, err := x509.MarshalPKCS8PrivateKey(privateKey)
	if err != nil {
		return "", "", fmt.Errorf("failed to marshal private key: %w", err)
	}

	privateKeyPEM := pem.EncodeToMemory(&pem.Block{
		Type:  "PRIVATE KEY",
		Bytes: privateKeyBytes,
	})

	// Encode public key to OpenSSH format
	publicKeyOpenSSH := string(ssh.MarshalAuthorizedKey(sshPublicKey))

	return string(privateKeyPEM), publicKeyOpenSSH, nil
}

func generateRSAKeyPair() (string, string, error) {
	// Generate RSA key pair (4096 bits)
	privateKey, err := rsa.GenerateKey(rand.Reader, 4096)
	if err != nil {
		return "", "", fmt.Errorf("failed to generate RSA key: %w", err)
	}

	// Convert to SSH format
	sshPublicKey, err := ssh.NewPublicKey(&privateKey.PublicKey)
	if err != nil {
		return "", "", fmt.Errorf("failed to create SSH public key: %w", err)
	}

	// Encode private key to PEM
	privateKeyPEM := pem.EncodeToMemory(&pem.Block{
		Type:  "RSA PRIVATE KEY",
		Bytes: x509.MarshalPKCS1PrivateKey(privateKey),
	})

	// Encode public key to OpenSSH format
	publicKeyOpenSSH := string(ssh.MarshalAuthorizedKey(sshPublicKey))

	return string(privateKeyPEM), publicKeyOpenSSH, nil
}

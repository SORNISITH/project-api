package projectapi

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
)

// hashCode [Private]: what the database keeps of a secret code, to find its project.
func hashCode(code string) string {
	sum := sha256.Sum256([]byte("project-api code " + code))
	return hex.EncodeToString(sum[:20])
}

// cipher [Private]: encrypts with Config.Key.
func (m *Module) cipher() cipher.AEAD {
	key := sha256.Sum256(append([]byte("project-api links "), m.config.Key...))
	block, _ := aes.NewCipher(key[:]) // 32 bytes are always right
	aead, _ := cipher.NewGCMWithRandomNonce(block)
	return aead
}

// seal [Private]: returns the columns code and sealed for a secret code; without a Key the code stays readable.
func (m *Module) seal(id, code string) (hash, sealed string) {
	if len(m.config.Key) == 0 {
		return code, ""
	}
	return hashCode(code), base64.RawStdEncoding.EncodeToString(m.cipher().Seal(nil, nil, []byte(code), []byte(id)))
}

// unseal [Private]: returns the secret code of a row, "" when the Key is wrong.
func (m *Module) unseal(p Project) string {
	if p.Sealed == "" {
		return p.Code
	}
	secret, err := base64.RawStdEncoding.DecodeString(p.Sealed)
	if err != nil || len(m.config.Key) == 0 {
		return ""
	}
	code, err := m.cipher().Open(nil, nil, secret, []byte(p.ID))
	if err != nil {
		return ""
	}
	return string(code)
}

// sealOld [Private]: encrypts the codes from before Config.Key, the links stay the same.
func (m *Module) sealOld(ctx context.Context) error {
	if len(m.config.Key) == 0 {
		return nil
	}
	if len(m.config.Key) < 32 {
		return errors.New("Key needs 32 bytes or more")
	}
	old, err := m.projects.Find(ctx, "WHERE sealed = ''")
	for _, p := range old {
		hash, sealed := m.seal(p.ID, p.Code)
		_, e := m.projects.Exec(ctx, "UPDATE {t} SET code = ?, sealed = ? WHERE id = ? AND code = ?", hash, sealed, p.ID, p.Code)
		err = errors.Join(err, e)
	}
	return err
}

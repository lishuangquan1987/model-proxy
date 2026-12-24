package workbuddy

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
)

const (
	atRestSuite     = 1
	atRestNonceSize = 12
	atRestTagSize   = 16
)

// EncryptedField 是 WorkBuddy 凭据文件中 $wbEncrypted 包装的明文形态描述。
type EncryptedField struct {
	WBEncrypted int    `json:"$wbEncrypted"`
	Envelope    string `json:"envelope"`
}

// Envelope 是加密字段 envelope 经 base64 解码后的 JSON 信封。
type Envelope struct {
	Suite      int    `json:"suite"`
	KeyID      string `json:"keyId"`
	Nonce      string `json:"nonce"`
	AuthTag    string `json:"authTag"`
	Ciphertext string `json:"ciphertext"`
}

// deriveKey 按规格对 atRestSecretKey 的 UTF-8 字符串做 SHA-256（不是 base64 解码后的字节）。
func deriveKey(secretUTF8 string) ([]byte, error) {
	sum := sha256.Sum256([]byte(secretUTF8))
	return sum[:], nil
}

// keyIDFor 返回 key 的 SHA-256 前 16 位小写十六进制，用作信封 keyId。
func keyIDFor(key []byte) string {
	sum := sha256.Sum256(key)
	return hex.EncodeToString(sum[:])[:16]
}

func lp(s string) []byte {
	b := []byte(s)
	out := make([]byte, 4+len(b))
	binary.BigEndian.PutUint32(out[:4], uint32(len(b)))
	copy(out[4:], b)
	return out
}

// fieldAAD 按规格逐字节构造："WB-AAD\0" + 0x01 + lp("WBEV1") + lp("sym-v1") + u32be(suite) + lp(keyId) + 0x02 0x00 0x00。
// AAD 的编码不能有任何平台或大小写差异，否则 GCM 校验必然失败。
func fieldAAD(keyID string, suite int) ([]byte, error) {
	if suite != atRestSuite {
		return nil, fmt.Errorf("unsupported WorkBuddy encryption suite %d (expected %d); update model-proxy or WorkBuddy desktop", suite, atRestSuite)
	}
	out := []byte("WB-AAD\x00")
	out = append(out, 0x01)
	out = append(out, lp("WBEV1")...)
	out = append(out, lp("sym-v1")...)
	suiteBytes := make([]byte, 4)
	binary.BigEndian.PutUint32(suiteBytes, uint32(suite))
	out = append(out, suiteBytes...)
	out = append(out, lp(keyID)...)
	out = append(out, 0x02, 0x00, 0x00)
	return out, nil
}

var errKeyIDMismatch = errors.New("keyId mismatch: set WORKBUDDY_ELECTRON_BIN to the WorkBuddy desktop build that wrote the auth file")

func decodeEnvelopePart(name, value string, exactLen int) ([]byte, error) {
	if value == "" {
		if exactLen < 0 {
			return nil, nil
		}
		return nil, fmt.Errorf("WorkBuddy envelope %s is empty", name)
	}
	b, err := base64.StdEncoding.DecodeString(value)
	if err != nil {
		return nil, fmt.Errorf("decode WorkBuddy envelope %s: %w", name, err)
	}
	if exactLen >= 0 && len(b) != exactLen {
		return nil, fmt.Errorf("invalid WorkBuddy envelope %s length: got %d bytes, want %d", name, len(b), exactLen)
	}
	return b, nil
}

// DecryptField 校验信封参数并用 AES-256-GCM 解密单个字段；错误不会包含密钥或明文。
func DecryptField(key []byte, env Envelope) ([]byte, error) {
	if len(key) != 32 {
		return nil, fmt.Errorf("invalid WorkBuddy at-rest key length %d (want 32 bytes)", len(key))
	}
	aad, err := fieldAAD(env.KeyID, env.Suite)
	if err != nil {
		return nil, err
	}
	if env.KeyID != keyIDFor(key) {
		return nil, errKeyIDMismatch
	}
	nonce, err := decodeEnvelopePart("nonce", env.Nonce, atRestNonceSize)
	if err != nil {
		return nil, err
	}
	tag, err := decodeEnvelopePart("authTag", env.AuthTag, atRestTagSize)
	if err != nil {
		return nil, err
	}
	ct, err := decodeEnvelopePart("ciphertext", env.Ciphertext, -1)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("create WorkBuddy AES cipher: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("create WorkBuddy AES-GCM: %w", err)
	}
	sealed := make([]byte, 0, len(ct)+len(tag))
	sealed = append(sealed, ct...)
	sealed = append(sealed, tag...)
	plain, err := gcm.Open(nil, nonce, sealed, aad)
	if err != nil {
		return nil, fmt.Errorf("decrypt WorkBuddy credential: %w; verify WORKBUDDY_ELECTRON_BIN points to the WorkBuddy desktop build that wrote the auth file", err)
	}
	return plain, nil
}

func encryptedMarkerIsOne(v any) bool {
	switch n := v.(type) {
	case float64:
		return n == 1
	case json.Number:
		i, err := n.Int64()
		return err == nil && i == 1
	case int:
		return n == 1
	case int64:
		return n == 1
	}
	return false
}

// DecryptJSONValue 解析凭据字段：字符串原样返回，$wbEncrypted 包装则解密为字符串。
// 它检查包装标记、envelope 的 base64/JSON、suite 与 keyId，返回的错误不暴露密钥或明文。
func DecryptJSONValue(key []byte, v any) (string, error) {
	switch x := v.(type) {
	case nil:
		return "", nil
	case string:
		return x, nil
	case map[string]any:
		marker, ok := x["$wbEncrypted"]
		if !ok {
			return "", errors.New("WorkBuddy credential field is missing the $wbEncrypted marker; update model-proxy or the WorkBuddy desktop app")
		}
		if !encryptedMarkerIsOne(marker) {
			return "", errors.New("unsupported WorkBuddy encrypted field version ($wbEncrypted); update model-proxy or the WorkBuddy desktop app")
		}
		envStr, ok := x["envelope"].(string)
		if !ok || envStr == "" {
			return "", errors.New("WorkBuddy encrypted field has no envelope")
		}
		raw, err := base64.StdEncoding.DecodeString(envStr)
		if err != nil {
			return "", fmt.Errorf("decode WorkBuddy encrypted field envelope: %w", err)
		}
		var env Envelope
		if err := json.Unmarshal(raw, &env); err != nil {
			return "", fmt.Errorf("parse WorkBuddy encrypted field envelope: %w", err)
		}
		plain, err := DecryptField(key, env)
		if err != nil {
			return "", err
		}
		return string(plain), nil
	default:
		return "", fmt.Errorf("unexpected WorkBuddy credential field type %T", v)
	}
}

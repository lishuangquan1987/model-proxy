package workbuddy

import (
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"
)

const syntheticAtRestSecret = "synthetic-at-rest-secret-only-for-unit-test"

func TestAtRestAADVector(t *testing.T) {
	key, err := deriveKey(syntheticAtRestSecret)
	if err != nil {
		t.Fatal(err)
	}
	if got := hex.EncodeToString(key); got != "a1c5cd5b0a72f94421219b7c21cde41d54c9d52b01dcee1bc38f4fac4f8c4d10" {
		t.Fatal("derived key does not match the fixed vector")
	}
	keyID := keyIDFor(key)
	if keyID != "eb716cf3205fbc1d" {
		t.Fatalf("keyId = %q, want fixed vector keyId", keyID)
	}

	envBase64 := "eyJzdWl0ZSI6MSwia2V5SWQiOiJlYjcxNmNmMzIwNWZiYzFkIiwibm9uY2UiOiJBQkVpTTBSVlpuZUltYXE3IiwiYXV0aFRhZyI6IkhtR05UZ1Y0Uy9XbnhaejR2TDc3a0E9PSIsImNpcGhlcnRleHQiOiJpd1JUSGN4dG1zRytIbmZXaXlvaSJ9"
	raw, err := base64.StdEncoding.DecodeString(envBase64)
	if err != nil {
		t.Fatal(err)
	}
	var env Envelope
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatal(err)
	}
	if env.KeyID != keyID {
		t.Fatal("envelope keyId does not match the fixed vector")
	}
	plain, err := DecryptField(key, env)
	if err != nil {
		t.Fatal(err)
	}
	if string(plain) != "hello-workbuddy" {
		t.Fatal("decrypted plaintext does not match the fixed vector")
	}

	aad, err := fieldAAD(env.KeyID, env.Suite)
	if err != nil {
		t.Fatal(err)
	}
	if got := hex.EncodeToString(aad); got != "57422d41414400010000000557424556310000000673796d2d7631000000010000001065623731366366333230356662633164020000" {
		t.Fatal("field AAD does not match the fixed vector")
	}
}

func sealSyntheticEnvelope(t *testing.T, key []byte, suite int, nonce []byte, plaintext string) Envelope {
	t.Helper()
	keyID := keyIDFor(key)
	aad, err := fieldAAD(keyID, suite)
	if err != nil {
		t.Fatal(err)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		t.Fatal(err)
	}
	sealed := gcm.Seal(nil, nonce, []byte(plaintext), aad)
	tagAt := len(sealed) - gcm.Overhead()
	return Envelope{
		Suite:      suite,
		KeyID:      keyID,
		Nonce:      base64.StdEncoding.EncodeToString(nonce),
		AuthTag:    base64.StdEncoding.EncodeToString(sealed[tagAt:]),
		Ciphertext: base64.StdEncoding.EncodeToString(sealed[:tagAt]),
	}
}

func encryptedValue(t *testing.T, marker any, env Envelope) map[string]any {
	t.Helper()
	b, err := json.Marshal(env)
	if err != nil {
		t.Fatal(err)
	}
	return map[string]any{
		"$wbEncrypted": marker,
		"envelope":     base64.StdEncoding.EncodeToString(b),
	}
}

func TestDecryptJSONValueFixedVector(t *testing.T) {
	key, err := deriveKey(syntheticAtRestSecret)
	if err != nil {
		t.Fatal(err)
	}
	envBase64 := "eyJzdWl0ZSI6MSwia2V5SWQiOiJlYjcxNmNmMzIwNWZiYzFkIiwibm9uY2UiOiJBQkVpTTBSVlpuZUltYXE3IiwiYXV0aFRhZyI6IkhtR05UZ1Y0Uy9XbnhaejR2TDc3a0E9PSIsImNpcGhlcnRleHQiOiJpd1JUSGN4dG1zRytIbmZXaXlvaSJ9"

	for _, marker := range []any{float64(1), json.Number("1")} {
		plain, err := DecryptJSONValue(key, map[string]any{
			"$wbEncrypted": marker,
			"envelope":     envBase64,
		})
		if err != nil {
			t.Fatal(err)
		}
		if plain != "hello-workbuddy" {
			t.Fatal("decrypted value does not match the fixed vector")
		}
	}
}

func TestDecryptJSONValueRoundTripAndPlaintext(t *testing.T) {
	key, err := deriveKey(syntheticAtRestSecret)
	if err != nil {
		t.Fatal(err)
	}
	nonce, err := hex.DecodeString("00112233445566778899aabb")
	if err != nil {
		t.Fatal(err)
	}
	const plaintext = "synthetic-round-trip-你好"
	env := sealSyntheticEnvelope(t, key, 1, nonce, plaintext)

	got, err := DecryptJSONValue(key, encryptedValue(t, float64(1), env))
	if err != nil {
		t.Fatal(err)
	}
	if got != plaintext {
		t.Fatal("decrypted value does not match round-trip plaintext")
	}

	plain, err := DecryptJSONValue(nil, "synthetic-plaintext-token")
	if err != nil {
		t.Fatal(err)
	}
	if plain != "synthetic-plaintext-token" {
		t.Fatal("plaintext string was not returned unchanged")
	}
	empty, err := DecryptJSONValue(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if empty != "" {
		t.Fatal("nil field should decode to the empty string")
	}
}

func TestDecryptJSONValueWrongKeyDoesNotLeakSecrets(t *testing.T) {
	key, err := deriveKey(syntheticAtRestSecret)
	if err != nil {
		t.Fatal(err)
	}
	wrongKey, err := deriveKey("synthetic-wrong-at-rest-secret-for-unit-test")
	if err != nil {
		t.Fatal(err)
	}
	nonce, err := hex.DecodeString("00112233445566778899aabb")
	if err != nil {
		t.Fatal(err)
	}
	const plaintext = "synthetic-secret-plaintext-must-not-appear"
	env := sealSyntheticEnvelope(t, key, 1, nonce, plaintext)

	_, err = DecryptJSONValue(wrongKey, encryptedValue(t, float64(1), env))
	if err == nil {
		t.Fatal("decrypting with the wrong key should fail")
	}
	assertDecryptErrorIsSafe(t, err, wrongKey, plaintext)
	if !strings.Contains(err.Error(), "keyId mismatch") || !strings.Contains(err.Error(), "WORKBUDDY_ELECTRON_BIN") {
		t.Fatalf("wrong-key error should explain the keyId mismatch and how to fix it: %v", err)
	}

	// 让信封 keyId 与错误 key 匹配，以覆盖 GCM 认证失败的路径。
	forged := env
	forged.KeyID = keyIDFor(wrongKey)
	_, err = DecryptField(wrongKey, forged)
	if err == nil {
		t.Fatal("GCM authentication with the wrong key should fail")
	}
	assertDecryptErrorIsSafe(t, err, wrongKey, plaintext)
	if !strings.Contains(err.Error(), "WORKBUDDY_ELECTRON_BIN") {
		t.Fatalf("authentication failure should include an actionable hint: %v", err)
	}
}

func assertDecryptErrorIsSafe(t *testing.T, err error, key []byte, plaintext string) {
	t.Helper()
	text := err.Error()
	if strings.Contains(text, plaintext) {
		t.Fatal("decrypt error leaked plaintext")
	}
	if strings.Contains(text, hex.EncodeToString(key)) {
		t.Fatal("decrypt error leaked key material")
	}
}

func TestDecryptFieldRejectsTampering(t *testing.T) {
	key, err := deriveKey(syntheticAtRestSecret)
	if err != nil {
		t.Fatal(err)
	}
	nonce, err := hex.DecodeString("00112233445566778899aabb")
	if err != nil {
		t.Fatal(err)
	}
	const plaintext = "synthetic-tamper-target"
	base := sealSyntheticEnvelope(t, key, 1, nonce, plaintext)

	flip := func(s string) string {
		b, err := base64.StdEncoding.DecodeString(s)
		if err != nil {
			t.Fatal(err)
		}
		b[0] ^= 0xff
		return base64.StdEncoding.EncodeToString(b)
	}

	modified := []struct {
		name   string
		mutate func(*Envelope)
	}{
		{"ciphertext", func(e *Envelope) { e.Ciphertext = flip(e.Ciphertext) }},
		{"authTag", func(e *Envelope) { e.AuthTag = flip(e.AuthTag) }},
		{"nonce", func(e *Envelope) { e.Nonce = flip(e.Nonce) }},
	}
	for _, tc := range modified {
		t.Run(tc.name, func(t *testing.T) {
			env := base
			tc.mutate(&env)
			_, err := DecryptField(key, env)
			if err == nil {
				t.Fatal("tampered envelope should fail authentication")
			}
			assertDecryptErrorIsSafe(t, err, key, plaintext)
			if !strings.Contains(err.Error(), "WORKBUDDY_ELECTRON_BIN") {
				t.Fatalf("authentication failure should include an actionable hint: %v", err)
			}
		})
	}

	env := base
	env.KeyID = "0000000000000000"
	_, err = DecryptField(key, env)
	if err == nil {
		t.Fatal("mismatched envelope keyId should be rejected")
	}
	assertDecryptErrorIsSafe(t, err, key, plaintext)
	if !strings.Contains(err.Error(), "keyId mismatch") {
		t.Fatalf("keyId rejection should say keyId mismatch: %v", err)
	}
}

func TestDecryptFieldRejectsMalformedEncryptionParameters(t *testing.T) {
	key, err := deriveKey(syntheticAtRestSecret)
	if err != nil {
		t.Fatal(err)
	}
	nonce, err := hex.DecodeString("00112233445566778899aabb")
	if err != nil {
		t.Fatal(err)
	}
	base := sealSyntheticEnvelope(t, key, 1, nonce, "synthetic-malformed-target")

	cases := []struct {
		name   string
		mutate func(*Envelope)
		want   string
	}{
		{"unsupported suite", func(e *Envelope) { e.Suite = 2 }, "suite"},
		{"short nonce", func(e *Envelope) { e.Nonce = base64.StdEncoding.EncodeToString(make([]byte, 11)) }, "nonce"},
		{"long nonce", func(e *Envelope) { e.Nonce = base64.StdEncoding.EncodeToString(make([]byte, 13)) }, "nonce"},
		{"short auth tag", func(e *Envelope) { e.AuthTag = base64.StdEncoding.EncodeToString(make([]byte, 15)) }, "authTag"},
		{"long auth tag", func(e *Envelope) { e.AuthTag = base64.StdEncoding.EncodeToString(make([]byte, 17)) }, "authTag"},
		{"bad nonce base64", func(e *Envelope) { e.Nonce = "not-base64!!" }, "nonce"},
		{"bad auth tag base64", func(e *Envelope) { e.AuthTag = "not-base64!!" }, "authTag"},
		{"bad ciphertext base64", func(e *Envelope) { e.Ciphertext = "not-base64!!" }, "ciphertext"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := base
			tc.mutate(&env)
			_, err := DecryptField(key, env)
			if err == nil {
				t.Fatal("malformed envelope should be rejected")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error should name the malformed %s field: %v", tc.want, err)
			}
			assertDecryptErrorIsSafe(t, err, key, "synthetic-malformed-target")
		})
	}

	if _, err := fieldAAD(base.KeyID, 2); err == nil {
		t.Fatal("fieldAAD should reject unsupported suites")
	}
}

func TestDecryptJSONValueRejectsMalformedWrappers(t *testing.T) {
	key, err := deriveKey(syntheticAtRestSecret)
	if err != nil {
		t.Fatal(err)
	}
	nonce, err := hex.DecodeString("00112233445566778899aabb")
	if err != nil {
		t.Fatal(err)
	}
	good := encryptedValue(t, float64(1), sealSyntheticEnvelope(t, key, 1, nonce, "synthetic-wrapper-target"))

	withoutMarker := map[string]any{"envelope": good["envelope"]}
	badMarker := map[string]any{"$wbEncrypted": float64(2), "envelope": good["envelope"]}
	stringMarker := map[string]any{"$wbEncrypted": "1", "envelope": good["envelope"]}
	notStringEnvelope := map[string]any{"$wbEncrypted": float64(1), "envelope": float64(42)}
	emptyEnvelope := map[string]any{"$wbEncrypted": float64(1), "envelope": ""}
	badBase64 := map[string]any{"$wbEncrypted": float64(1), "envelope": "not-base64!!"}
	badJSON := map[string]any{
		"$wbEncrypted": float64(1),
		"envelope":     base64.StdEncoding.EncodeToString([]byte("{")),
	}

	cases := []struct {
		name string
		val  any
		want string
	}{
		{"missing marker", withoutMarker, "$wbEncrypted"},
		{"wrong marker value", badMarker, "$wbEncrypted"},
		{"string marker", stringMarker, "$wbEncrypted"},
		{"non-string envelope", notStringEnvelope, "envelope"},
		{"empty envelope", emptyEnvelope, "envelope"},
		{"bad envelope base64", badBase64, "envelope"},
		{"bad envelope json", badJSON, "envelope"},
		{"unexpected field type", float64(42), "type"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := DecryptJSONValue(key, tc.val)
			if err == nil {
				t.Fatal("malformed encrypted field should be rejected")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error should mention %q: %v", tc.want, err)
			}
			assertDecryptErrorIsSafe(t, err, key, "synthetic-wrapper-target")
		})
	}
}

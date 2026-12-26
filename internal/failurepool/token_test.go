package failurepool

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"tickd/internal/model"
)

func encodeTestToken(key []byte, payload any) string {
	data, err := json.Marshal(payload)
	if err != nil {
		panic(err)
	}
	payloadPart := base64.RawURLEncoding.EncodeToString(data)
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(payloadPart))
	signaturePart := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	return payloadPart + "." + signaturePart
}

func TestActionSignerSignVerify(t *testing.T) {
	signer, err := NewActionSigner([]byte("01234567890123456789012345678901"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 26, 9, 0, 0, 0, time.UTC)
	token, err := signer.Sign(model.FailurePoolActionIgnored, "pool-1", "task-中文", "run-1", now)
	if err != nil {
		t.Fatal(err)
	}
	claims, err := signer.Verify(token, now.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if claims.Action != model.FailurePoolActionIgnored || claims.PoolID != "pool-1" ||
		claims.TaskID != "task-中文" || claims.RunID != "run-1" ||
		!claims.ExpiresAt.Equal(now.Add(ActionTokenTTL)) {
		t.Fatalf("claims = %+v", claims)
	}
	// Verify with a different now does not mutate the token.
	claimsAgain, err := signer.Verify(token, now.Add(24*time.Hour))
	if err != nil || !claimsAgain.ExpiresAt.Equal(claims.ExpiresAt) {
		t.Fatalf("verify at another time = %+v err=%v", claimsAgain, err)
	}
	// Empty run ID is allowed for failures whose run has been purged.
	emptyRunToken, err := signer.Sign(model.FailurePoolActionHandled, "pool-2", "task-2", "", now)
	if err != nil {
		t.Fatal(err)
	}
	emptyClaims, err := signer.Verify(emptyRunToken, now)
	if err != nil || emptyClaims.RunID != "" || emptyClaims.Action != model.FailurePoolActionHandled {
		t.Fatalf("empty run claims = %+v err=%v", emptyClaims, err)
	}
}

func TestActionSignerRejectsInvalidTokens(t *testing.T) {
	secret := []byte("01234567890123456789012345678901")
	signer, err := NewActionSigner(secret)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 26, 9, 0, 0, 0, time.UTC)
	valid, err := signer.Sign(model.FailurePoolActionIgnored, "pool-1", "task-1", "run-1", now)
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.SplitN(valid, ".", 2)
	if len(parts) != 2 {
		t.Fatalf("valid token format = %q", valid)
	}
	tamperedPayload, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		t.Fatal(err)
	}
	var payload map[string]any
	if err := json.Unmarshal(tamperedPayload, &payload); err != nil {
		t.Fatal(err)
	}
	payload["pool_id"] = "pool-other"
	changedPayload, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	wrongPayloadToken := base64.RawURLEncoding.EncodeToString(changedPayload) + "." + parts[1]
	tamperedSignature := parts[0] + "." + base64.RawURLEncoding.EncodeToString([]byte(strings.Repeat("x", 32)))

	basePayload := func() map[string]any {
		return map[string]any{
			"v": 1, "action": "ignored", "pool_id": "pool-1", "task_id": "task-1",
			"run_id": "run-1", "exp": now.Add(time.Hour).Unix(),
		}
	}

	cases := []struct {
		name  string
		token string
		want  error
	}{
		{"tampered payload", wrongPayloadToken, ErrInvalidToken},
		{"tampered signature", tamperedSignature, ErrInvalidToken},
		{"missing dot", parts[0], ErrInvalidToken},
		{"extra dot", valid + ".x", ErrInvalidToken},
		{"bad base64 payload", "!!!." + parts[1], ErrInvalidToken},
		{"empty token", "", ErrInvalidToken},
	}
	otherSigner, err := NewActionSigner([]byte("abcdefghijklmnopqrstuvwxyz123456"))
	if err != nil {
		t.Fatal(err)
	}
	otherToken, err := otherSigner.Sign(model.FailurePoolActionIgnored, "pool-1", "task-1", "run-1", now)
	if err != nil {
		t.Fatal(err)
	}
	cases = append(cases, struct {
		name  string
		token string
		want  error
	}{"wrong key", otherToken, ErrInvalidToken})

	badPayloads := []struct {
		name   string
		mutate func(map[string]any)
	}{
		{"version", func(p map[string]any) { p["v"] = 2 }},
		{"action", func(p map[string]any) { p["action"] = "restored" }},
		{"empty pool", func(p map[string]any) { p["pool_id"] = "" }},
		{"empty task", func(p map[string]any) { p["task_id"] = "" }},
	}
	for _, tc := range badPayloads {
		payload := basePayload()
		tc.mutate(payload)
		cases = append(cases, struct {
			name  string
			token string
			want  error
		}{tc.name, encodeTestToken(signer.key, payload), ErrInvalidToken})
	}
	expiredPayload := basePayload()
	expiredPayload["exp"] = now.Unix()
	cases = append(cases, struct {
		name  string
		token string
		want  error
	}{"expired at now", encodeTestToken(signer.key, expiredPayload), ErrExpiredToken})
	expiredPayload["exp"] = now.Add(-time.Second).Unix()
	cases = append(cases, struct {
		name  string
		token string
		want  error
	}{"expired before now", encodeTestToken(signer.key, expiredPayload), ErrExpiredToken})

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := signer.Verify(tc.token, now)
			if !errors.Is(err, tc.want) {
				t.Fatalf("Verify() error = %v, want %v", err, tc.want)
			}
		})
	}

	if _, err := NewActionSigner(nil); err == nil {
		t.Fatal("NewActionSigner(nil) should fail")
	}
	if _, err := signer.Sign(model.FailurePoolActionRestored, "pool", "task", "run", now); err == nil {
		t.Fatal("Sign with unsupported action should fail")
	}
}

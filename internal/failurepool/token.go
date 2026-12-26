package failurepool

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"tickd/internal/model"
)

const ActionTokenTTL = 30 * 24 * time.Hour

var (
	ErrInvalidToken = errors.New("invalid failure action token")
	ErrExpiredToken = errors.New("expired failure action token")
)

type ActionTokenClaims struct {
	Action    model.FailurePoolAction
	PoolID    string
	TaskID    string
	RunID     string
	ExpiresAt time.Time
}

type actionTokenPayload struct {
	Version int    `json:"v"`
	Action  string `json:"action"`
	PoolID  string `json:"pool_id"`
	TaskID  string `json:"task_id"`
	RunID   string `json:"run_id"`
	Expires int64  `json:"exp"`
}

type ActionSigner struct {
	key []byte
}

func NewActionSigner(secretKey []byte) (*ActionSigner, error) {
	if len(secretKey) == 0 {
		return nil, errors.New("failure action signing key is required")
	}
	mac := hmac.New(sha256.New, secretKey)
	mac.Write([]byte("tickd-failure-action-key-v1"))
	return &ActionSigner{key: mac.Sum(nil)}, nil
}

func (s *ActionSigner) Sign(action model.FailurePoolAction, poolID, taskID, runID string, now time.Time) (string, error) {
	if s == nil || len(s.key) == 0 {
		return "", errors.New("failure action signer is not configured")
	}
	if action != model.FailurePoolActionIgnored && action != model.FailurePoolActionHandled {
		return "", fmt.Errorf("unsupported failure action %q", action)
	}
	if poolID == "" || taskID == "" {
		return "", errors.New("pool_id and task_id are required")
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	payload := actionTokenPayload{
		Version: 1,
		Action:  string(action),
		PoolID:  poolID,
		TaskID:  taskID,
		RunID:   runID,
		Expires: now.Add(ActionTokenTTL).UTC().Unix(),
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("marshal failure action token: %w", err)
	}
	payloadPart := base64.RawURLEncoding.EncodeToString(data)
	mac := hmac.New(sha256.New, s.key)
	mac.Write([]byte(payloadPart))
	signaturePart := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	return payloadPart + "." + signaturePart, nil
}

func (s *ActionSigner) Verify(token string, now time.Time) (*ActionTokenClaims, error) {
	if s == nil || len(s.key) == 0 {
		return nil, ErrInvalidToken
	}
	parts := strings.Split(token, ".")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return nil, ErrInvalidToken
	}
	payloadPart, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return nil, ErrInvalidToken
	}
	signature, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil, ErrInvalidToken
	}
	mac := hmac.New(sha256.New, s.key)
	mac.Write([]byte(parts[0]))
	if !hmac.Equal(signature, mac.Sum(nil)) {
		return nil, ErrInvalidToken
	}
	var payload actionTokenPayload
	if err := json.Unmarshal(payloadPart, &payload); err != nil {
		return nil, ErrInvalidToken
	}
	if payload.Version != 1 || payload.PoolID == "" || payload.TaskID == "" {
		return nil, ErrInvalidToken
	}
	action := model.FailurePoolAction(payload.Action)
	if action != model.FailurePoolActionIgnored && action != model.FailurePoolActionHandled {
		return nil, ErrInvalidToken
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	expiresAt := time.Unix(payload.Expires, 0).UTC()
	if payload.Expires <= 0 || !expiresAt.After(now.UTC()) {
		return nil, ErrExpiredToken
	}
	return &ActionTokenClaims{
		Action: action, PoolID: payload.PoolID, TaskID: payload.TaskID,
		RunID: payload.RunID, ExpiresAt: expiresAt,
	}, nil
}

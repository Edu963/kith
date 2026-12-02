// Package synapseadmin registers users on a Synapse homeserver through the
// shared-secret admin API. It is for development and tests only.
package synapseadmin

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha1" //nolint:gosec // Synapse's shared-secret registration protocol mandates HMAC-SHA1
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// Registered is the result of a registration.
type Registered struct {
	UserID      string `json:"user_id"`
	AccessToken string `json:"access_token"`
	DeviceID    string `json:"device_id"`
}

// ErrUserExists is returned when the username is taken.
var ErrUserExists = fmt.Errorf("user already exists")

// Register creates a user with the given password.
func Register(ctx context.Context, homeserver, sharedSecret, username, password string, admin bool) (*Registered, error) {
	base := strings.TrimRight(homeserver, "/") + "/_synapse/admin/v1/register"
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, base, nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	var nonce struct {
		Nonce string `json:"nonce"`
	}
	err = json.NewDecoder(resp.Body).Decode(&nonce)
	_ = resp.Body.Close()
	if err != nil {
		return nil, fmt.Errorf("decode nonce: %w", err)
	}
	adminStr := "notadmin"
	if admin {
		adminStr = "admin"
	}
	mac := hmac.New(sha1.New, []byte(sharedSecret))
	mac.Write([]byte(nonce.Nonce + "\x00" + username + "\x00" + password + "\x00" + adminStr))
	body, _ := json.Marshal(map[string]any{
		"nonce": nonce.Nonce, "username": username, "password": password,
		"admin": admin, "mac": hex.EncodeToString(mac.Sum(nil)),
	})
	req, _ = http.NewRequestWithContext(ctx, http.MethodPost, base, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode == http.StatusBadRequest && strings.Contains(string(raw), "M_USER_IN_USE") {
		return nil, ErrUserExists
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("register %s: %s: %s", username, resp.Status, raw)
	}
	var out Registered
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

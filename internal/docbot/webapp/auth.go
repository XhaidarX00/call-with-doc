package webapp

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

// WebAppUser represents the verified Telegram user extracted from Mini App initData.
type WebAppUser struct {
	ID        int64  `json:"id"`
	FirstName string `json:"first_name"`
	Username  string `json:"username"`
}

// ValidateInitData verifies Telegram WebApp initData HMAC-SHA256 signature and freshness.
func ValidateInitData(rawInitData, botToken string, maxAge time.Duration) (*WebAppUser, error) {
	rawInitData = strings.TrimSpace(rawInitData)
	if rawInitData == "" {
		return nil, errors.New("initData kosong (buka halaman ini dari tombol Telegram Mini App)")
	}
	vals, err := url.ParseQuery(rawInitData)
	if err != nil {
		return nil, fmt.Errorf("parse initData gagal: %w", err)
	}

	gotHash := strings.ToLower(strings.TrimSpace(vals.Get("hash")))
	if gotHash == "" {
		return nil, errors.New("hash initData tidak ditemukan")
	}

	keys := make([]string, 0, len(vals))
	for k := range vals {
		if k == "hash" {
			continue
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)

	lines := make([]string, 0, len(keys))
	for _, k := range keys {
		lines = append(lines, k+"="+vals.Get(k))
	}
	dataCheckString := strings.Join(lines, "\n")

	secretMAC := hmac.New(sha256.New, []byte("WebAppData"))
	secretMAC.Write([]byte(botToken))
	secretKey := secretMAC.Sum(nil)

	sigMAC := hmac.New(sha256.New, secretKey)
	sigMAC.Write([]byte(dataCheckString))
	expectedHex := hex.EncodeToString(sigMAC.Sum(nil))

	if !hmac.Equal([]byte(gotHash), []byte(expectedHex)) {
		return nil, errors.New("signature initData tidak valid")
	}

	if maxAge > 0 {
		authDateStr := vals.Get("auth_date")
		authUnix, err := strconv.ParseInt(authDateStr, 10, 64)
		if err != nil || authUnix <= 0 {
			return nil, errors.New("auth_date initData tidak valid")
		}
		if time.Since(time.Unix(authUnix, 0)) > maxAge {
			return nil, errors.New("sesi initData sudah kedaluwarsa, buka ulang Mini App")
		}
	}

	userRaw := vals.Get("user")
	if userRaw == "" {
		return nil, errors.New("data user tidak ada di initData")
	}
	var user WebAppUser
	if err := json.Unmarshal([]byte(userRaw), &user); err != nil || user.ID <= 0 {
		return nil, errors.New("format user di initData tidak valid")
	}
	return &user, nil
}

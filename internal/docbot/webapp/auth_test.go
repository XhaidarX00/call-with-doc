package webapp

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"testing"
	"time"
)

func buildSignedInitData(botToken string, authDate int64, userJSON string) string {
	vals := url.Values{}
	vals.Set("auth_date", fmt.Sprintf("%d", authDate))
	vals.Set("query_id", "AAHdF6IQAAAAAN0XohDhrOrc")
	vals.Set("user", userJSON)

	keys := make([]string, 0, len(vals))
	for k := range vals {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	lines := make([]string, 0, len(keys))
	for _, k := range keys {
		lines = append(lines, k+"="+vals.Get(k))
	}
	dcs := strings.Join(lines, "\n")

	secMAC := hmac.New(sha256.New, []byte("WebAppData"))
	secMAC.Write([]byte(botToken))
	secKey := secMAC.Sum(nil)

	sigMAC := hmac.New(sha256.New, secKey)
	sigMAC.Write([]byte(dcs))
	vals.Set("hash", hex.EncodeToString(sigMAC.Sum(nil)))
	return vals.Encode()
}

func TestValidateInitData(t *testing.T) {
	token := "123456:ABC-DEF1234ghIkl-zyx57W2v1u123ew11"
	raw := buildSignedInitData(token, time.Now().Unix(), `{"id":2099942562,"first_name":"Tester","username":"tester"}`)

	u, err := ValidateInitData(raw, token, 24*time.Hour)
	if err != nil {
		t.Fatalf("ValidateInitData valid gagal: %v", err)
	}
	if u.ID != 2099942562 || u.FirstName != "Tester" {
		t.Fatalf("user mismatch: %+v", u)
	}

	if _, err := ValidateInitData(raw, "wrong-token", 24*time.Hour); err == nil {
		t.Fatal("ValidateInitData seharusnya gagal untuk token salah")
	}

	expired := buildSignedInitData(token, time.Now().Add(-48*time.Hour).Unix(), `{"id":1,"first_name":"Old"}`)
	if _, err := ValidateInitData(expired, token, 24*time.Hour); err == nil {
		t.Fatal("ValidateInitData seharusnya menolak auth_date kedaluwarsa")
	}
}

package vk

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"net/url"
	"sort"
	"strconv"
	"strings"
)

// ErrInvalidLaunch is returned when launch params signature or fields are invalid.
var ErrInvalidLaunch = errors.New("invalid vk launch params")

// LaunchInfo holds the trusted fields extracted from signed VK launch params.
type LaunchInfo struct {
	VKUserID  int64
	Timestamp int64 // signed vk_ts in Unix seconds, zero when absent
}

// VerifyLaunch checks the HMAC-SHA256 sign of VK mini-app launch params and
// returns only parameters covered by the signature (vk_*).
func VerifyLaunch(rawQuery, secret string, appID int64) (LaunchInfo, error) {
	if secret == "" {
		return LaunchInfo{}, ErrInvalidLaunch
	}
	values, err := url.ParseQuery(strings.TrimPrefix(rawQuery, "?"))
	if err != nil {
		return LaunchInfo{}, ErrInvalidLaunch
	}
	sign := strings.TrimRight(values.Get("sign"), "=")
	if sign == "" {
		return LaunchInfo{}, ErrInvalidLaunch
	}

	// VK подписывает только параметры с префиксом vk_, отсортированные по имени,
	// со значениями в URL-кодировке (%20 для пробелов, %2C для запятых).
	// Проверяем оба варианта кодирования пробела (%20 и +), чтобы не зависеть от клиента VK.
	encodedValues := make(url.Values)
	rawEncoded := make([]string, 0)
	keys := make([]string, 0)
	for k := range values {
		if strings.HasPrefix(k, "vk_") {
			keys = append(keys, k)
		}
	}
	if len(keys) == 0 {
		return LaunchInfo{}, ErrInvalidLaunch
	}
	sort.Strings(keys)
	for _, k := range keys {
		encodedValues.Set(k, values.Get(k))
	}
	for _, k := range keys {
		v := strings.ReplaceAll(url.QueryEscape(values.Get(k)), "+", "%20")
		rawEncoded = append(rawEncoded, url.QueryEscape(k)+"="+v)
	}

	want1 := hmacBase64URL(secret, strings.Join(rawEncoded, "&"))
	want2 := hmacBase64URL(secret, encodedValues.Encode())
	ok1 := subtle.ConstantTimeCompare([]byte(sign), []byte(want1)) == 1
	ok2 := subtle.ConstantTimeCompare([]byte(sign), []byte(want2)) == 1
	if !ok1 && !ok2 {
		return LaunchInfo{}, ErrInvalidLaunch
	}

	gotAppID, err := strconv.ParseInt(values.Get("vk_app_id"), 10, 64)
	if err != nil || (appID > 0 && gotAppID != appID) {
		return LaunchInfo{}, ErrInvalidLaunch
	}
	vkUserID, err := strconv.ParseInt(values.Get("vk_user_id"), 10, 64)
	if err != nil || vkUserID <= 0 {
		return LaunchInfo{}, ErrInvalidLaunch
	}

	var ts int64
	if values.Has("vk_ts") {
		ts, err = strconv.ParseInt(values.Get("vk_ts"), 10, 64)
		if err != nil {
			return LaunchInfo{}, ErrInvalidLaunch
		}
	}
	return LaunchInfo{VKUserID: vkUserID, Timestamp: ts}, nil
}

func hmacBase64URL(secret, data string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(data))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

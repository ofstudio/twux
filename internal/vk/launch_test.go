package vk

import (
	"net/url"
	"sort"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestVerifyLaunchOfficialVector(t *testing.T) {
	// Официальный пример подписи из документации VK.
	raw := "vk_user_id=494075&vk_app_id=6736218&vk_is_app_user=1&vk_are_notifications_enabled=1&vk_language=ru&vk_access_token_settings=&vk_platform=android&sign=htQFduJpLxz7ribXRZpDFUH-XEUhC9rBPTJkjUFEkRA"

	info, err := VerifyLaunch(raw, "wvl68m4dR1UpLrVRli", 6736218)
	require.NoError(t, err)
	require.Equal(t, int64(494075), info.VKUserID)

	// Подмена любого vk_* параметра ломает подпись.
	_, err = VerifyLaunch(raw+"&extra=1", "wvl68m4dR1UpLrVRli", 6736218)
	require.NoError(t, err, "не-vk параметр не входит в подпись")
	tampered := "vk_user_id=1&" + raw
	_, err = VerifyLaunch(tampered, "wvl68m4dR1UpLrVRli", 6736218)
	require.ErrorIs(t, err, ErrInvalidLaunch)

	// Чужой app_id и чужой ключ отклоняются.
	_, err = VerifyLaunch(raw, "wvl68m4dR1UpLrVRli", 999999)
	require.ErrorIs(t, err, ErrInvalidLaunch)
	_, err = VerifyLaunch(raw, "wrong-secret", 6736218)
	require.ErrorIs(t, err, ErrInvalidLaunch)
	_, err = VerifyLaunch(raw, "", 6736218)
	require.ErrorIs(t, err, ErrInvalidLaunch)
	_, err = VerifyLaunch("", "wvl68m4dR1UpLrVRli", 6736218)
	require.ErrorIs(t, err, ErrInvalidLaunch)
}

func TestVerifyLaunchExtraParams(t *testing.T) {
	secret := "test-miniapp-secret"
	signFor := func(params url.Values) string {
		// В тесте используем %20-кодирование значений (как encodeURIComponent в VK).
		return hmacBase64URL(secret, encodeRFC3986(params))
	}
	base := func() url.Values {
		return url.Values{
			"vk_app_id":      {"54994709"},
			"vk_user_id":     {"10001"},
			"vk_ts":          {"1798143188"},
			"vk_start_param": {"start_0123456789abcdef"},
		}
	}

	t.Run("signed vk_start_param", func(t *testing.T) {
		p := base()
		p.Set("sign", signFor(p))
		info, err := VerifyLaunch(p.Encode(), secret, 54994709)
		require.NoError(t, err)
		require.Equal(t, int64(10001), info.VKUserID)
	})

	t.Run("unsigned start_param is ignored in signature", func(t *testing.T) {
		p := base()
		p.Del("vk_start_param")
		p.Set("start_param", "stop_abc123")
		p.Set("sign", signFor(p))
		info, err := VerifyLaunch(p.Encode(), secret, 54994709)
		require.NoError(t, err)
		require.Equal(t, int64(10001), info.VKUserID)
	})

	t.Run("percent encoded values sign", func(t *testing.T) {
		p := base()
		p.Set("vk_access_token_settings", "video,wall")
		p.Set("sign", hmacBase64URL(secret, encodeRFC3986(p)))
		_, err := VerifyLaunch(p.Encode(), secret, 54994709)
		require.NoError(t, err)
	})
}

func encodeRFC3986(v url.Values) string {
	keys := make([]string, 0, len(v))
	for k := range v {
		if strings.HasPrefix(k, "vk_") {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		val := strings.ReplaceAll(url.QueryEscape(v.Get(k)), "+", "%20")
		parts = append(parts, url.QueryEscape(k)+"="+val)
	}
	return strings.Join(parts, "&")
}

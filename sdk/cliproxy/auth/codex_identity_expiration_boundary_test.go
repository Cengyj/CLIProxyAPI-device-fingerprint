package auth

import (
	"testing"
	"time"

	"github.com/MoeForge/moego/base64"
	"github.com/MoeForge/moego/ojson"
)

func TestCodexIdentityCredentialExpirationBoundaries(t *testing.T) {
	expiry := time.Date(2026, 12, 12, 0, 19, 36, 0, time.UTC)
	jwt := func(exp time.Time) string {
		doc := ojson.NewDocString(`{}`)
		_ = doc.Set("exp", exp.Unix())
		return "e30." + base64.RawURLEncoding.EncodeToString(doc.Bytes()) + ".synthetic"
	}
	for _, kind := range []string{"jwt_earlier_outer", "jwt_later_outer", "opaque_outer", "expired_id_token", "rejected_current", "rejected_previous"} {
		t.Run(kind, func(t *testing.T) {
			auth := &Auth{ID: "boundary.json", Provider: "codex", Metadata: map[string]any{
				"access_token": jwt(expiry), "refresh_token": "synthetic-refresh", "expired": expiry.Add(-24 * time.Hour).Format(time.RFC3339),
				"account_id": "boundary-account", "chatgpt_user_id": "boundary-user", "codex_convergence_mode": "device",
			}}
			switch kind {
			case "jwt_later_outer":
				auth.Metadata["expired"] = expiry.Add(24 * time.Hour).Format(time.RFC3339)
			case "opaque_outer":
				auth.Metadata["access_token"] = "synthetic-opaque"
				auth.Metadata["expired"] = expiry.Format(time.RFC3339)
			case "expired_id_token":
				auth.Metadata["id_token"] = jwt(expiry.Add(-10 * 24 * time.Hour))
			case "rejected_current":
				auth.RejectedAccessToken = auth.Metadata["access_token"].(string)
			case "rejected_previous":
				auth.RejectedAccessToken = "synthetic-old-access-token"
			}
			wantExpiry := expiry
			if kind == "rejected_current" {
				wantExpiry = time.Unix(0, 0)
			}
			if got, ok := auth.AccessTokenExpirationTime(); !ok || !got.Equal(wantExpiry) {
				t.Fatalf("access expiration=(%v,%t), want %v", got, ok, wantExpiry)
			}
			for _, offset := range []time.Duration{-time.Nanosecond, 0, time.Nanosecond} {
				now := expiry.Add(offset)
				want := offset < 0 && kind != "rejected_current"
				if got := auth.HasValidAccessToken(now); got != want {
					t.Errorf("valid at exp%+dns=%t, want=%t", offset.Nanoseconds(), got, want)
				}
			}
		})
	}
}

func TestCodexIdentityProactiveRefresh96HourBoundary(t *testing.T) {
	expiry := time.Date(2026, 12, 12, 0, 19, 36, 0, time.UTC)
	doc := ojson.NewDocString(`{}`)
	_ = doc.Set("exp", expiry.Unix())
	auth := &Auth{ID: "refresh-boundary.json", Provider: "codex", Metadata: map[string]any{
		"access_token":  "e30." + base64.RawURLEncoding.EncodeToString(doc.Bytes()) + ".synthetic",
		"refresh_token": "synthetic-refresh", "expired": expiry.Add(-24 * time.Hour).Format(time.RFC3339),
	}}
	manager := NewManager(nil, nil, nil)
	boundary := expiry.Add(-96 * time.Hour)
	for _, offset := range []time.Duration{-time.Nanosecond, 0, time.Nanosecond} {
		now := boundary.Add(offset)
		wantDue := offset >= 0
		if got := manager.shouldRefresh(auth, now); got != wantDue {
			t.Errorf("refresh at lead boundary %+dns=%t, want=%t", offset.Nanoseconds(), got, wantDue)
		}
		wantNext := boundary
		if wantDue {
			wantNext = now
		}
		if got, ok := nextRefreshCheckAt(now, auth, time.Minute); !ok || !got.Equal(wantNext) {
			t.Errorf("next check=(%v,%t), want %v", got, ok, wantNext)
		}
		if !auth.HasValidAccessToken(now) {
			t.Error("proactive refresh must not imply that the access token is expired")
		}
	}
}

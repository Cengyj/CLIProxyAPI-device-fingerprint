package helps

import (
	"encoding/base64"
	"testing"

	codexauth "github.com/router-for-me/CLIProxyAPI/v8/internal/auth/codex"
)

func TestCodexTokenEvidenceKeepsIndependentSubjectValidation(t *testing.T) {
	for _, optional := range []string{`"aud":"client"`, `"aud":["client"]`, `"aud":42`, `"exp":"malformed"`, `"https://api.openai.com/auth":{"chatgpt_user_id":"member","chatgpt_subscription_last_checked":"bad-date"}`} {
		raw := `{"iss":" issuer ","sub":" member ",` + optional + `}`
		token := "e30." + base64.RawURLEncoding.EncodeToString([]byte(raw)) + ".sig"
		evidence := codexDeviceToken{raw: token}
		first, firstErr := evidence.claims()
		second, secondErr := evidence.claims()
		if first != second || firstErr != secondErr {
			t.Fatal("claims must be decoded once, including failed decodes")
		}
		got, gotOK := evidence.subject()
		want, wantOK := codexauth.ParseJWTSubject(token)
		if got != want || gotOK != wantOK {
			t.Fatalf("%s: got %+v %t, want %+v %t", optional, got, gotOK, want, wantOK)
		}
		if !gotOK {
			t.Fatal("malformed optional claims must not erase the independent subject")
		}
	}
}

func FuzzCodexTokenEvidenceSubjectCompatibility(f *testing.F) {
	for _, raw := range []string{
		`{}`, `null`, `{"iss":"issuer","sub":"member","aud":["client"]}`,
		`{"iss":"issuer","sub":"member","aud":42}`,
		`{"iss":"issuer","sub":"member","https://api.openai.com/auth":{"user_id":"user","chatgpt_user_id":" "}}`,
		`{"iss":"issuer","sub":"member","https://api.openai.com/auth":{"chatgpt_user_id":"\uD83D\uDE00"}}`,
		`{"iss":"issuer","sub":"member","SUB":"override"}`,
	} {
		f.Add(raw)
	}
	f.Fuzz(func(t *testing.T, raw string) {
		if len(raw) > 1<<16 {
			t.Skip()
		}
		token := "e30." + base64.RawURLEncoding.EncodeToString([]byte(raw)) + ".sig"
		evidence := codexDeviceToken{raw: token}
		_, _ = evidence.claims()
		got, gotOK := evidence.subject()
		want, wantOK := codexauth.ParseJWTSubject(token)
		if got != want || gotOK != wantOK {
			t.Fatalf("subject contract changed: got %+v %t, want %+v %t", got, gotOK, want, wantOK)
		}
	})
}

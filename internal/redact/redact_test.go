package redact

import (
	"errors"
	"strings"
	"testing"
)

func TestRedact(t *testing.T) {
	secrets := []string{"aas_et/AKppINbSECRET1", "ya29.a0SECRET2", "oauth2_4/0SECRET3", "SECRET4value", "SECRET5", "SECRET6"}
	in := "request failed with status 403: Error=BadAuthentication Token=" + secrets[0] +
		" Auth=" + secrets[1] + " cookie oauth_token=" + secrets[2] +
		" Authorization: Bearer " + secrets[3] + " https://x/upload?upload_id=" + secrets[4] + "&x=1 androidId=" + secrets[5]
	out := Error(errors.New(in))
	for _, s := range secrets {
		if strings.Contains(out, s) {
			t.Errorf("secret %q left in %q", s, out)
		}
	}
	if !strings.Contains(out, "status 403") || !strings.Contains(out, "BadAuthentication") {
		t.Errorf("useful text removed: %q", out)
	}
	long := String(strings.Repeat("x", 1000))
	if len(long) > MaxLen+3 {
		t.Errorf("not capped: %d", len(long))
	}
	if Error(nil) != "" {
		t.Error("nil")
	}
}

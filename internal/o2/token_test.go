package o2

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	authenticationv1 "k8s.io/api/authentication/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

func TestTokenCache(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "nested", "token.yaml")
	cache, err := LoadTokenCache(path)
	if err != nil || cache.Token != "" {
		t.Fatalf("absent = %+v, %v", cache, err)
	}
	expiry := time.Now().Add(time.Hour).Truncate(time.Second)
	if err := SaveTokenCache(path, &TokenCache{Endpoint: "https://o2", Token: "t", ExpiresAt: expiry}); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %v, %v", info.Mode().Perm(), err)
	}
	if dirInfo, err := os.Stat(filepath.Dir(path)); err != nil || dirInfo.Mode().Perm() != 0o700 {
		t.Errorf("dir mode = %v, %v", dirInfo.Mode().Perm(), err)
	}
	loaded, err := LoadTokenCache(path)
	if err != nil || loaded.Endpoint != "https://o2" || !loaded.ExpiresAt.Equal(expiry) {
		t.Errorf("loaded = %+v, %v", loaded, err)
	}
	if err := os.WriteFile(path, []byte("token: ["), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadTokenCache(path); err == nil {
		t.Error("bad cache: expected an error")
	}
	// A directory where the file should be fails to write.
	if err := SaveTokenCache(dir, &TokenCache{}); err == nil {
		t.Error("write to a directory: expected an error")
	}
	blocker := filepath.Join(dir, "file")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := SaveTokenCache(filepath.Join(blocker, "token.yaml"), &TokenCache{}); err == nil {
		t.Error("mkdir under a file: expected an error")
	}
}

func TestUnauthorizedHint(t *testing.T) {
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	for name, tc := range map[string]struct {
		cache TokenCache
		want  []string
		not   string
	}{
		"no token":        {cache: TokenCache{}, not: "run:"},
		"expired":         {cache: TokenCache{Token: "t", ExpiresAt: now.Add(-time.Hour)}, want: []string{"expired at 2026-12-15T11:00:00Z", "run: ocloud o2 login"}, not: "valid until"},
		"still valid":     {cache: TokenCache{Token: "t", ExpiresAt: now.Add(time.Hour)}, want: []string{"valid until 2026-12-15T13:00:00Z", "audience or permission"}, not: "expired"},
		"no expiry":       {cache: TokenCache{Token: "t"}, want: []string{"run: ocloud o2 login"}, not: "expired"},
		"service account": {cache: TokenCache{Token: "t", ServiceAccount: "oran-o2ims/test-client"}, want: []string{"run: ocloud o2 login --service-account oran-o2ims/test-client"}},
	} {
		got := tc.cache.UnauthorizedHint(now)
		if tc.not != "" && strings.Contains(got, tc.not) {
			t.Errorf("%s: %q should not contain %q", name, got, tc.not)
		}
		for _, want := range tc.want {
			if !strings.Contains(got, want) {
				t.Errorf("%s: %q should contain %q", name, got, want)
			}
		}
	}
}

func TestServiceAccountToken(t *testing.T) {
	ctx := context.Background()
	k := fake.NewClientset()
	// The fake clientset does not implement the token subresource.
	k.PrependReactor("create", "serviceaccounts", func(action k8stesting.Action) (bool, runtime.Object, error) {
		request, ok := action.(k8stesting.CreateAction).GetObject().(*authenticationv1.TokenRequest)
		if !ok {
			return false, nil, nil
		}
		if len(request.Spec.Audiences) != 1 || request.Spec.Audiences[0] != "resource-server" {
			return true, nil, errors.New("wrong audience")
		}
		request.Status.Token = "tok"
		request.Status.ExpirationTimestamp = metav1.NewTime(time.Now().Add(time.Hour))
		return true, request, nil
	})
	token, expiry, err := ServiceAccountToken(ctx, k, "oran-o2ims", "o2-client", []string{"resource-server"}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if token == "" || expiry.IsZero() {
		t.Errorf("token = %q, expiry = %v", token, expiry)
	}

	failing := fake.NewClientset()
	failing.PrependReactor("create", "serviceaccounts", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("forbidden")
	})
	if _, _, err := ServiceAccountToken(ctx, failing, "oran-o2ims", "o2-client", nil, time.Hour); err == nil {
		t.Error("forbidden: expected an error")
	}
}

func TestTokenFor(t *testing.T) {
	cache := &TokenCache{Endpoint: "https://o2.example.com/", Token: "t"}
	for endpoint, want := range map[string]string{
		"https://o2.example.com":       "t",
		"https://o2.example.com/":      "t",
		"https://o2.example.com.other": "",
		"https://other.example.com":    "",
		"":                             "",
	} {
		if got := cache.TokenFor(endpoint); got != want {
			t.Errorf("TokenFor(%q) = %q, want %q", endpoint, got, want)
		}
	}
}

func TestCheckTokenDuration(t *testing.T) {
	for _, tc := range []struct {
		d         time.Duration
		allowLong bool
		want      string
	}{
		{time.Hour, false, ""},
		{MinTokenDuration, false, ""},
		{MaxTokenDuration, false, ""},
		{5 * time.Minute, false, "too short"},
		{5 * time.Minute, true, "too short"},
		{100000 * time.Hour, false, "--allow-long-token"},
		{100000 * time.Hour, true, ""},
	} {
		err := CheckTokenDuration(tc.d, tc.allowLong)
		switch {
		case tc.want == "" && err != nil:
			t.Errorf("%s allowLong=%v: %v", tc.d, tc.allowLong, err)
		case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
			t.Errorf("%s allowLong=%v: got %v, want %q", tc.d, tc.allowLong, err, tc.want)
		}
	}
}

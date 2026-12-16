package o2

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	authenticationv1 "k8s.io/api/authentication/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/sebrandon1/go-toolbox/yamlx"

	"github.com/sebrandon1/ocloud-cli/internal/fileutil"
)

// TokenCache is a token saved for reuse.
type TokenCache struct {
	Endpoint  string    `json:"endpoint" yaml:"endpoint"`
	Token     string    `json:"token" yaml:"token"`
	ExpiresAt time.Time `json:"expiresAt,omitempty" yaml:"expiresAt,omitempty"`
	// ServiceAccount is the namespace/name the token was minted for, so a
	// rejected token can say which login to re-run. It is empty for a token
	// saved with --token.
	ServiceAccount string `json:"serviceAccount,omitempty" yaml:"serviceAccount,omitempty"`
}

// LoadTokenCache reads a cache file; a missing file is not an error.
func LoadTokenCache(path string) (*TokenCache, error) {
	var cache TokenCache
	if err := yamlx.LoadFile(path, &cache); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return &TokenCache{}, nil
		}
		return nil, fmt.Errorf("reading %s: %w", path, err)
	}
	return &cache, nil
}

// TokenFor returns the cached token if it was saved for endpoint, so a token
// is never sent anywhere else. A trailing slash does not make a difference.
func (c *TokenCache) TokenFor(endpoint string) string {
	if strings.TrimSuffix(c.Endpoint, "/") != strings.TrimSuffix(endpoint, "/") {
		return ""
	}
	return c.Token
}

// UnauthorizedHint says whether the saved token has expired and which login
// re-mints it, for appending to a rejected-token error. It is empty when the
// cache holds no token.
func (c *TokenCache) UnauthorizedHint(now time.Time) string {
	if c.Token == "" {
		return ""
	}
	renew := "run: " + c.RenewCommand()
	switch {
	case c.ExpiresAt.IsZero():
		return renew
	case now.After(c.ExpiresAt):
		return fmt.Sprintf("the saved token expired at %s; %s", c.ExpiresAt.UTC().Format(time.RFC3339), renew)
	default:
		return fmt.Sprintf("the saved token is valid until %s, so the rejection may be an audience or permission problem; %s",
			c.ExpiresAt.UTC().Format(time.RFC3339), renew)
	}
}

// RenewCommand is the login that re-mints the saved token.
func (c *TokenCache) RenewCommand() string {
	if c.ServiceAccount != "" {
		return "ocloud o2 login --service-account " + c.ServiceAccount
	}
	return "ocloud o2 login"
}

// SaveTokenCache writes the cache at mode 600, in a mode 700 directory.
func SaveTokenCache(path string, cache *TokenCache) error {
	body, err := yamlx.Marshal(cache)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("creating %s: %w", filepath.Dir(path), err)
	}
	if err := fileutil.WritePrivate(path, body); err != nil {
		return fmt.Errorf("writing %s: %w", path, err)
	}
	return nil
}

// Token lifetimes ocloud requests. The TokenRequest API refuses less than
// MinTokenDuration; MaxTokenDuration keeps a typo from minting a bearer
// token that lasts for years.
const (
	MinTokenDuration = 10 * time.Minute
	MaxTokenDuration = 24 * time.Hour
)

// CheckTokenDuration validates a requested token lifetime. allowLong lifts
// the MaxTokenDuration cap.
func CheckTokenDuration(d time.Duration, allowLong bool) error {
	switch {
	case d < MinTokenDuration:
		return fmt.Errorf("--duration %s is too short: the TokenRequest API needs at least %s", d, MinTokenDuration)
	case d > MaxTokenDuration && !allowLong:
		return fmt.Errorf("--duration %s is longer than %s: a bearer token that long is a standing credential; "+
			"pass --allow-long-token if you mean it", d, MaxTokenDuration)
	}
	return nil
}

// ServiceAccountToken mints a token for a service account with the
// TokenRequest API. audiences empty means the cluster's default audience;
// 5.x services check per-service audiences.
func ServiceAccountToken(ctx context.Context, k kubernetes.Interface, namespace, name string, audiences []string, duration time.Duration) (string, time.Time, error) {
	seconds := int64(duration.Seconds())
	request := &authenticationv1.TokenRequest{Spec: authenticationv1.TokenRequestSpec{
		Audiences:         audiences,
		ExpirationSeconds: &seconds,
	}}
	response, err := k.CoreV1().ServiceAccounts(namespace).CreateToken(ctx, name, request, metav1.CreateOptions{})
	if err != nil {
		return "", time.Time{}, fmt.Errorf("requesting a token for %s/%s: %w (does the service account exist?)", namespace, name, err)
	}
	return response.Status.Token, response.Status.ExpirationTimestamp.Time, nil
}

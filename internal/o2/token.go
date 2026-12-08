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

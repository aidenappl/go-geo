package geo

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/aidenappl/go-keyring"
)

// KeyName is the Keyring secret (or environment variable) holding an app's
// geo_sk_ key: "<APP>_GEO_API_KEY", upper case, dashes as underscores
// ("trailblaze-web" → TRAILBLAZE_WEB_GEO_API_KEY).
func KeyName(app string) string {
	return strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(app), "-", "_")) + "_GEO_API_KEY"
}

// NewFromKeyring builds a client with the app's key from KeyName(app),
// resolved the way go-keyring always does: the process environment first
// (local development, tests), then Keyring (KEYRING_URL,
// KEYRING_ACCESS_KEY_ID, KEYRING_SECRET_ACCESS_KEY). Errors name the secret
// and the cause, never the value.
func NewFromKeyring(ctx context.Context, app string, opts ...Option) (*Client, error) {
	name := KeyName(app)
	key, err := keyring.Resolve(ctx, name)
	if err != nil {
		// go-keyring's errors never carry the value.
		return nil, fmt.Errorf("geo: resolving %s: %w", name, err)
	}
	key = strings.TrimSpace(key)
	if !strings.HasPrefix(key, "geo_sk_") {
		return nil, fmt.Errorf("geo: %s is not a backend key (want geo_sk_…, got %s)", name, redactKey(key))
	}
	return New(key, opts...), nil
}

// MustNewFromKeyring is NewFromKeyring for service startup: it panics if the
// key can't be resolved.
func MustNewFromKeyring(app string, opts ...Option) *Client {
	c, err := NewFromKeyring(context.Background(), app, opts...)
	if err != nil {
		panic(err)
	}
	return c
}

// IsKeyMissing reports whether NewFromKeyring failed because the key isn't
// set anywhere (as opposed to Keyring rejecting its token or being down).
func IsKeyMissing(err error) bool { return errors.Is(err, keyring.ErrNotFound) }

// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package ghclient

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"net/http"
	"net/url"
	"os"
	"sync"
	"time"
)

const tokenMargin = 5 * time.Minute

// AppAuth mints a GitHub App installation token in-process and caches it
// until five minutes before it expires. The key is read from the PEM file
// named in Options.KeyFile; neither key nor token appears in any error.
type AppAuth struct {
	client *Client

	mu      sync.Mutex
	key     *rsa.PrivateKey
	token   string
	expires time.Time
}

// Invalidate drops the cached token (after a 401); a fresh mint can help.
func (a *AppAuth) Invalidate() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.token = ""
	return true
}

func (a *AppAuth) Token(ctx context.Context) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.token != "" && a.client.now().Before(a.expires.Add(-tokenMargin)) {
		return a.token, nil
	}
	if a.key == nil {
		k, err := loadKey(a.client.opt.KeyFile)
		if err != nil {
			return "", err
		}
		a.key = k
	}
	jwt, err := signJWT(a.key, a.client.opt.AppID, a.client.now())
	if err != nil {
		return "", errors.New("ghclient: cannot sign app JWT")
	}
	// The mint is not part of the request budget: it uses the app's own limit.
	ctx, cancel := context.WithTimeout(ctx, a.client.opt.Timeout)
	defer cancel()
	u := a.client.base.Scheme + "://" + a.client.base.Host + "/app/installations/" + url.PathEscape(a.client.opt.InstallationID) + "/access_tokens"
	status, _, body, err := a.client.exchange(ctx, "POST", u, jwt, nil)
	if err != nil {
		return "", err
	}
	if status != http.StatusCreated && status != http.StatusOK {
		return "", &GitHubError{status, "installation token: " + message(body)}
	}
	var out struct {
		Token     string    `json:"token"`
		ExpiresAt time.Time `json:"expires_at"`
	}
	if json.Unmarshal(body, &out) != nil || out.Token == "" {
		return "", errors.New("ghclient: bad installation token response")
	}
	a.token, a.expires = out.Token, out.ExpiresAt
	return a.token, nil
}

func loadKey(path string) (*rsa.PrivateKey, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, errors.New("ghclient: cannot read the app private key file")
	}
	block, _ := pem.Decode(data)
	if block == nil {
		return nil, errors.New("ghclient: app private key file is not PEM")
	}
	if k, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
		return k, nil
	}
	if k, err := x509.ParsePKCS8PrivateKey(block.Bytes); err == nil {
		if rk, ok := k.(*rsa.PrivateKey); ok {
			return rk, nil
		}
	}
	return nil, errors.New("ghclient: app private key is not an RSA key")
}

// signJWT builds an RS256 JWT: iss = app id, iat = now-60s, exp = now+9m.
func signJWT(key *rsa.PrivateKey, appID string, now time.Time) (string, error) {
	enc := base64.RawURLEncoding
	head, _ := json.Marshal(map[string]string{"alg": "RS256", "typ": "JWT"})
	claims, _ := json.Marshal(map[string]any{
		"iss": appID,
		"iat": now.Add(-60 * time.Second).Unix(),
		"exp": now.Add(9 * time.Minute).Unix(),
	})
	signing := enc.EncodeToString(head) + "." + enc.EncodeToString(claims)
	sum := sha256.Sum256([]byte(signing))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
	if err != nil {
		return "", err
	}
	return signing + "." + enc.EncodeToString(sig), nil
}

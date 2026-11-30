package glagol

import (
	"context"
	"crypto/sha256"
	"errors"
	"sync"
	"time"

	"openquasar/compatibility/cloud"
)

type TokenVerifier interface {
	VerifyToken(context.Context, string, string) (bool, error)
}

// PermissiveVerifier is an explicit development-only opt-in, never a fallback.
type PermissiveVerifier struct{}

func (PermissiveVerifier) VerifyToken(ctx context.Context, token, deviceID string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	return token != "" && len(token) <= 4096, nil
}

const maxTokenCacheEntries = 1024

type tokenCacheKey struct {
	token    [32]byte
	deviceID string
}
type tokenCacheEntry struct {
	valid     bool
	expiresAt time.Time
}
type CloudTokenVerifier struct {
	cloudClient cloud.OriginalYandex
	cacheTTL    time.Duration
	mu          sync.Mutex
	cache       map[tokenCacheKey]tokenCacheEntry
	inflight    chan struct{}
}

func NewCloudTokenVerifier(c cloud.OriginalYandex, ttl time.Duration) *CloudTokenVerifier {
	if ttl <= 0 {
		ttl = 5 * time.Minute
	}
	if ttl > time.Hour {
		ttl = time.Hour
	}
	return &CloudTokenVerifier{cloudClient: c, cacheTTL: ttl, cache: make(map[tokenCacheKey]tokenCacheEntry), inflight: make(chan struct{}, 16)}
}
func (v *CloudTokenVerifier) VerifyToken(ctx context.Context, token, deviceID string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if token == "" || len(token) > 4096 || deviceID == "" || len(deviceID) > 256 {
		return false, nil
	}
	if v.cloudClient == nil {
		return false, errors.New("token verifier has no cloud provider")
	}
	key := tokenCacheKey{sha256.Sum256([]byte(token)), deviceID}
	now := time.Now()
	v.mu.Lock()
	if e, ok := v.cache[key]; ok && now.Before(e.expiresAt) {
		v.mu.Unlock()
		return e.valid, nil
	}
	delete(v.cache, key)
	v.mu.Unlock()
	select {
	case v.inflight <- struct{}{}:
		defer func() { <-v.inflight }()
	case <-ctx.Done():
		return false, ctx.Err()
	}
	callCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	resp, err := v.cloudClient.CheckGlagolToken(callCtx, cloud.CheckTokenRequest{Token: token, DeviceID: deviceID})
	if err != nil {
		return false, err
	}
	if err = callCtx.Err(); err != nil {
		return false, err
	}
	if resp == nil || (resp.Status != "ok" && resp.Status != "error") {
		return false, errors.New("invalid token verifier response")
	}
	valid := resp.Status == "ok" && resp.Error == "" && (resp.Owner || resp.Guest)
	now = time.Now()
	v.mu.Lock()
	defer v.mu.Unlock()
	for k, e := range v.cache {
		if !now.Before(e.expiresAt) {
			delete(v.cache, k)
		}
	}
	if len(v.cache) >= maxTokenCacheEntries {
		var oldest tokenCacheKey
		var expiry time.Time
		for k, e := range v.cache {
			if expiry.IsZero() || e.expiresAt.Before(expiry) {
				oldest = k
				expiry = e.expiresAt
			}
		}
		delete(v.cache, oldest)
	}
	v.cache[key] = tokenCacheEntry{valid, now.Add(v.cacheTTL)}
	return valid, nil
}

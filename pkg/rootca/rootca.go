// Package rootca caches system and Quasar vendor root CA pools while detecting
// env changes, in-place PEM modifications, and deletions without exposing the
// shared cached CertPool instance to caller mutation.
package rootca

import (
	"crypto/sha256"
	"crypto/x509"
	"log"
	"os"
	"sync"
	"time"
)

var defaultVendorPaths = []string{
	"/system/vendor/quasar/ca-certificates.crt",
	"/system/vendor/quasar/certs/ca-certificates.crt",
	"/etc/ssl/certs/ca-certificates.crt",
}

type fileState struct {
	path      string
	exists    bool
	size      int64
	modNano   int64
	hasDigest bool
	digest    [32]byte
}

// Cache maintains a thread-safe cached *x509.CertPool with file-change detection.
type Cache struct {
	mu      sync.Mutex
	envVar  string
	paths   []string
	caEnv   string
	files   []fileState
	builtAt time.Time
	pool    *x509.CertPool
	gen     uint64
}

// NewCache creates a root CA cache watching envVar and candidate file paths.
func NewCache(envVar string, paths ...string) *Cache {
	if len(paths) == 0 {
		paths = defaultVendorPaths
	}
	return &Cache{envVar: envVar, paths: append([]string(nil), paths...)}
}

// DefaultCache is the shared process-wide cache for Quasar + system root CAs.
var DefaultCache = NewCache("CA_CERTIFICATES", defaultVendorPaths...)

func (c *Cache) statCandidates(caEnv string, checkContent bool) []fileState {
	out := make([]fileState, 0, 1+len(c.paths))
	add := func(p string, forceDigest bool) {
		if p == "" {
			return
		}
		st := fileState{path: p}
		info, err := os.Stat(p)
		if err != nil {
			out = append(out, st)
			return
		}
		st.exists = true
		st.size = info.Size()
		st.modNano = info.ModTime().UnixNano()
		if forceDigest || checkContent {
			if data, rErr := os.ReadFile(p); rErr == nil {
				st.hasDigest = true
				st.digest = sha256.Sum256(data)
			}
		}
		out = append(out, st)
	}
	// Hash candidates only within 2s of cache build to detect sub-second edits without ongoing read+hash overhead.
	// Keep the checked list strictly aligned with ensureLocked() so statesMatch compares 1:1.
	if caEnv != "" {
		add(caEnv, false)
		return out
	}
	for _, p := range c.paths {
		add(p, false)
	}
	return out
}

func statesMatch(prev, cur []fileState) bool {
	if len(prev) != len(cur) {
		return false
	}
	for i := range prev {
		x, y := prev[i], cur[i]
		if x.path != y.path || x.exists != y.exists || x.size != y.size || x.modNano != y.modNano {
			return false
		}
		if x.hasDigest && y.hasDigest && x.digest != y.digest {
			return false
		}
	}
	return true
}

func (c *Cache) ensureLocked() {
	caEnv := os.Getenv(c.envVar)
	now := time.Now()

	if c.pool != nil && caEnv == c.caEnv {
		cur := c.statCandidates(caEnv, now.Sub(c.builtAt) < 2*time.Second)
		if statesMatch(c.files, cur) {
			return
		}
	}

	cur := make([]fileState, 0, 1+len(c.paths))
	readCandidate := func(p string) (fileState, []byte, error) {
		st := fileState{path: p}
		info, err := os.Stat(p)
		if err != nil {
			return st, nil, err
		}
		st.exists = true
		st.size = info.Size()
		st.modNano = info.ModTime().UnixNano()
		data, rErr := os.ReadFile(p)
		if rErr != nil {
			return st, nil, rErr
		}
		st.hasDigest = true
		st.digest = sha256.Sum256(data)
		return st, data, nil
	}

	var pool *x509.CertPool
	if caEnv != "" {
		st, data, rErr := readCandidate(caEnv)
		cur = append(cur, st)
		if rErr != nil {
			// Fail closed when CA_CERTIFICATES is explicitly set but missing/unreadable.
			log.Printf("[rootca] %s=%q failed to load (%v); using empty root pool (fail-closed)", c.envVar, caEnv, rErr)
			pool = x509.NewCertPool()
		} else {
			envPool := x509.NewCertPool()
			if !envPool.AppendCertsFromPEM(data) {
				// Fail closed when CA_CERTIFICATES contains zero valid PEM certificates.
				log.Printf("[rootca] %s=%q contains no valid PEM certificates; using empty root pool (fail-closed)", c.envVar, caEnv)
				pool = x509.NewCertPool()
			} else {
				pool, _ = x509.SystemCertPool()
				if pool == nil {
					pool = x509.NewCertPool()
				}
				_ = pool.AppendCertsFromPEM(data)
			}
		}
	} else {
		pool, _ = x509.SystemCertPool()
		if pool == nil {
			pool = x509.NewCertPool()
		}
		for _, p := range c.paths {
			if p == "" {
				continue
			}
			st, data, rErr := readCandidate(p)
			if rErr == nil {
				_ = pool.AppendCertsFromPEM(data)
			}
			cur = append(cur, st)
		}
	}

	c.caEnv = caEnv
	c.files = cur
	c.builtAt = now
	c.pool = pool
	c.gen++
}

// Pool returns a safe defensive clone of the cached root CA pool, rebuilding it
// if CA_CERTIFICATES or any candidate file changed, appeared, or was removed.
// When CA_CERTIFICATES is explicitly set to a missing, unreadable, or invalid bundle, Pool fails closed
// with an empty *x509.CertPool rather than falling back to system or vendor certificates.
func (c *Cache) Pool() *x509.CertPool {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ensureLocked()
	return c.pool.Clone()
}

// PoolIfChanged checks cache freshness and returns a cloned pool only when knownGen differs
// from the current cache generation (or knownGen == 0), avoiding unnecessary CertPool clones.
func (c *Cache) PoolIfChanged(knownGen uint64) (*x509.CertPool, uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ensureLocked()
	if knownGen != 0 && c.gen == knownGen {
		return nil, c.gen
	}
	return c.pool.Clone(), c.gen
}

// Generation returns the monotonically increasing rebuild count for diagnostics/tests.
func (c *Cache) Generation() uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.gen
}

package api

import (
	"net"
	"strings"
	"sync"
	"time"
)

// AuthLimiter защищает сервер от подбора ключей и токенов (brute-force),
// отслеживая неудачные попытки аутентификации по IP и по device_id.
// OQ-A21: содержит ограничение количества записей (maxEntries), TTL-очистку
// и вытеснение неактивных ключей для предотвращения неограниченного роста памяти.
type AuthLimiter struct {
	mu            sync.Mutex
	failures      map[string][]time.Time
	order         []string
	maxFailures   int
	maxEntries    int
	window        time.Duration
	blockDuration time.Duration
	lastClean     time.Time
}

func NewAuthLimiter(maxFailures int, window, blockDuration time.Duration) *AuthLimiter {
	return NewAuthLimiterWithCap(maxFailures, window, blockDuration, 10000)
}

func NewAuthLimiterWithCap(maxFailures int, window, blockDuration time.Duration, maxEntries int) *AuthLimiter {
	if maxFailures <= 0 {
		maxFailures = 5
	}
	if window <= 0 {
		window = time.Minute
	}
	if blockDuration <= 0 {
		blockDuration = time.Minute
	}
	if maxEntries < 16 {
		maxEntries = 16
	}
	return &AuthLimiter{
		failures:      make(map[string][]time.Time),
		order:         make([]string, 0, 128),
		maxFailures:   maxFailures,
		maxEntries:    maxEntries,
		window:        window,
		blockDuration: blockDuration,
		lastClean:     time.Now(),
	}
}

func ExtractIP(addr string) string {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		host = addr
	}
	return strings.TrimSpace(host)
}

func (l *AuthLimiter) RecordFailure(key string) {
	if l == nil || key == "" {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()

	now := time.Now()
	// Периодическая очистка устаревших ключей (раз в 30 секунд или при переполнении)
	if now.Sub(l.lastClean) > 30*time.Second || len(l.failures) >= l.maxEntries {
		l.cleanupExpiredLocked(now)
		l.lastClean = now
	}

	cutoff := now.Add(-l.window)
	times := l.failures[key]
	var recent []time.Time
	for _, t := range times {
		if t.After(cutoff) {
			recent = append(recent, t)
		}
	}
	recent = append(recent, now)

	if len(times) == 0 {
		// Новый ключ: если после очистки все еще превышен лимит — вытесняем старейший
		for len(l.failures) >= l.maxEntries && len(l.order) > 0 {
			oldest := l.order[0]
			l.order = l.order[1:]
			delete(l.failures, oldest)
		}
		l.order = append(l.order, key)
	}
	l.failures[key] = recent
}

func (l *AuthLimiter) cleanupExpiredLocked(now time.Time) {
	ttl := l.window
	if l.blockDuration > ttl {
		ttl = l.blockDuration
	}
	cutoff := now.Add(-ttl)

	newOrder := make([]string, 0, len(l.order))
	for _, k := range l.order {
		times := l.failures[k]
		if len(times) == 0 || !times[len(times)-1].After(cutoff) {
			delete(l.failures, k)
		} else {
			newOrder = append(newOrder, k)
		}
	}
	l.order = newOrder
}

func (l *AuthLimiter) IsBlocked(key string) bool {
	if l == nil || key == "" {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	times := l.failures[key]
	if len(times) < l.maxFailures {
		return false
	}
	last := times[len(times)-1]
	if time.Since(last) < l.blockDuration {
		return true
	}
	delete(l.failures, key)
	return false
}

func (l *AuthLimiter) RecordSuccess(key string) {
	if l == nil || key == "" {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.failures, key)
}

// Len возвращает текущее количество отслеживаемых ключей (для тестов и метрик).
func (l *AuthLimiter) Len() int {
	if l == nil {
		return 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.failures)
}

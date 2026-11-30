package middleware

import (
	"sync"
	"time"
)

const (
	adminAuthMaxFailures    = 10
	adminAuthFailureWindow  = time.Minute
	adminAuthTrackedClients = 4096
)

type failureWindow struct {
	count int
	start time.Time
}

type authFailureLimiter struct {
	mu      sync.Mutex
	now     func() time.Time
	clients map[string]failureWindow
}

func newAuthFailureLimiter(now func() time.Time) *authFailureLimiter {
	return &authFailureLimiter{now: now, clients: make(map[string]failureWindow)}
}

func (l *authFailureLimiter) blockedFor(ip string) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()

	w, ok := l.clients[ip]
	if !ok || w.count < adminAuthMaxFailures {
		return 0
	}

	remaining := adminAuthFailureWindow - l.now().Sub(w.start)
	if remaining <= 0 {
		delete(l.clients, ip)
		return 0
	}
	return remaining
}

func (l *authFailureLimiter) recordFailure(ip string) {
	l.mu.Lock()
	defer l.mu.Unlock()

	now := l.now()
	w, ok := l.clients[ip]
	if ok && now.Sub(w.start) < adminAuthFailureWindow {
		w.count++
		l.clients[ip] = w
		return
	}

	if !ok && len(l.clients) >= adminAuthTrackedClients {
		l.evict(now)
	}
	l.clients[ip] = failureWindow{count: 1, start: now}
}

func (l *authFailureLimiter) evict(now time.Time) {
	oldestIP := ""
	var oldestStart time.Time

	for ip, w := range l.clients {
		if now.Sub(w.start) >= adminAuthFailureWindow {
			delete(l.clients, ip)
			continue
		}
		if oldestIP == "" || w.start.Before(oldestStart) {
			oldestIP, oldestStart = ip, w.start
		}
	}

	if len(l.clients) >= adminAuthTrackedClients {
		delete(l.clients, oldestIP)
	}
}

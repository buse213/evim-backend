package main

import (
	"context"
	"crypto/sha256"
	"log"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Limiter, bir anahtarın (IP, e-posta...) belli sürede kaç deneme yaptığını sayar.
type Limiter struct {
	mu   sync.Mutex
	hits map[string]*window
}

type window struct {
	count int
	ends  time.Time
}

var limiter = &Limiter{hits: map[string]*window{}}

// Denemeyi sayar. İzin varsa 0, yoksa beklenmesi gereken süreyi döner.
func (l *Limiter) try(key string, max int, per time.Duration) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	win := l.hits[key]
	if win == nil || !now.Before(win.ends) {
		win = &window{ends: now.Add(per)}
		l.hits[key] = win
	}
	if win.count >= max {
		return win.ends.Sub(now)
	}
	win.count++
	return 0
}

func (l *Limiter) reset(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.hits, key)
}

func (l *Limiter) cleanup() {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	for key, win := range l.hits {
		if !now.Before(win.ends) {
			delete(l.hits, key)
		}
	}
}

// Sınır aşıldıysa 429 cevabı yazar ve false döner.
func allow(w http.ResponseWriter, key string, max int, per time.Duration) bool {
	wait := limiter.try(key, max, per)
	if wait == 0 {
		return true
	}
	seconds := int(wait.Seconds()) + 1
	minutes := (seconds + 59) / 60
	w.Header().Set("Retry-After", strconv.Itoa(seconds))
	writeError(w, http.StatusTooManyRequests,
		"çok fazla deneme yaptın, "+strconv.Itoa(minutes)+" dakika sonra tekrar dene")
	return false
}

// Aynı IP adresinden gelen istekleri sınırlar.
func limitIP(name string, max int, per time.Duration, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// Sunucu ileride bir proxy arkasına alınırsa gerçek IP'yi proxy'den okumak gerekir.
		ip, _, err := net.SplitHostPort(r.RemoteAddr)
		if err != nil {
			ip = r.RemoteAddr
		}
		if allow(w, name+":ip:"+ip, max, per) {
			next(w, r)
		}
	}
}

// Giriş yapmış kullanıcının isteklerini sınırlar. requireAuth içinde kullanılır.
func limitUser(name string, max int, per time.Duration, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if allow(w, name+":user:"+currentUser(r).ID, max, per) {
			next(w, r)
		}
	}
}

// POST /auth/logout (oturumu sunucudan da siler)
func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	hash := sha256.Sum256([]byte(token))
	_, err := s.db.Exec(r.Context(), `DELETE FROM sessions WHERE token_hash = $1`, hash[:])
	if err != nil {
		serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"logged_out": true})
}

// Süresi dolmuş oturumları ve eski sayaçları düzenli temizler.
func (s *Server) cleanupLoop(ctx context.Context) {
	for {
		limiter.cleanup()
		if _, err := s.db.Exec(ctx, `DELETE FROM sessions WHERE expires_at < now()`); err != nil {
			log.Println("HATA: oturum temizliği:", err)
		}
		// Akış 30 günü gösterir, 90 günden eskisi tutulmaz.
		if _, err := s.db.Exec(ctx, `DELETE FROM activity WHERE created_at < now() - interval '90 days'`); err != nil {
			log.Println("HATA: akış temizliği:", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(10 * time.Minute):
		}
	}
}
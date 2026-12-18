package main

import (
	"context"
	"net/http"
	"sync"
	"time"

	"github.com/coder/websocket"
)

// Hub, hangi evi kimlerin canlı izlediğini tutar.
type Hub struct {
	mu       sync.Mutex
	watchers map[string]map[chan struct{}]bool
}

var hub = &Hub{watchers: map[string]map[chan struct{}]bool{}}

func (h *Hub) add(homeID string) chan struct{} {
	ch := make(chan struct{}, 1)
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.watchers[homeID] == nil {
		h.watchers[homeID] = map[chan struct{}]bool{}
	}
	h.watchers[homeID][ch] = true
	return ch
}

func (h *Hub) remove(homeID string, ch chan struct{}) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.watchers[homeID], ch)
	if len(h.watchers[homeID]) == 0 {
		delete(h.watchers, homeID)
	}
}

// Evi izleyen herkese "liste değişti" der.
func (h *Hub) notify(homeID string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for ch := range h.watchers[homeID] {
		select {
		case ch <- struct{}{}:
		default: // Zaten bekleyen bir haber var, ikincisine gerek yok.
		}
	}
}

// İşlem bittikten sonra evi izleyenlere haber verir.
func notifyAfter(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		next(w, r)
		hub.notify(r.PathValue("id"))
	}
}

// GET /homes/{id}/live (WebSocket)
func (s *Server) live(w http.ResponseWriter, r *http.Request) {
	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		return // Accept hata cevabını kendisi yazar.
	}
	defer conn.CloseNow()

	homeID := r.PathValue("id")
	changes := hub.add(homeID)
	defer hub.remove(homeID, changes)

	ctx := conn.CloseRead(r.Context()) // Telefon bağlantıyı kapatınca biter.
	ping := time.NewTicker(30 * time.Second)
	defer ping.Stop()

	for {
		var err error
		select {
		case <-ctx.Done():
			return
		case <-changes:
			err = withTimeout(ctx, func(ctx context.Context) error {
				return conn.Write(ctx, websocket.MessageText, []byte("changed"))
			})
		case <-ping.C: // Kopmuş bağlantıları fark etmek için.
			err = withTimeout(ctx, conn.Ping)
		}
		if err != nil {
			return
		}
	}
}

func withTimeout(ctx context.Context, f func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return f(ctx)
}
package main

import (
	"context"
	"log"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"
)

type Activity struct {
	ID       int64     `json:"id"`
	Kind     string    `json:"kind"` // shopping, expense, chore, pantry, receipt, bill, member
	UserName string    `json:"user_name"`
	Text     string    `json:"text"` // "250,00 TL «Market» masrafı ekledi"
	At       time.Time `json:"at"`
}

// Akışa bir satır yazar. İş zaten yapıldığı için hata olursa sadece günlüğe yazılır.
func (s *Server) logActivity(r *http.Request, homeID, kind, text string) {
	// İstek bitse de kayıt yarıda kalmasın.
	ctx := context.WithoutCancel(r.Context())
	_, err := s.db.Exec(ctx,
		`INSERT INTO activity (home_id, user_id, kind, text) VALUES ($1, $2, $3, $4)`,
		homeID, currentUser(r).ID, kind, text)
	if err != nil {
		log.Println("HATA: akış kaydı:", err)
	}
}

// GET /homes/{id}/activity (son 30 gün, en yenisi önce, en fazla 100)
func (s *Server) listActivity(w http.ResponseWriter, r *http.Request) {
	rows, err := s.db.Query(r.Context(),
		`SELECT a.id, a.kind, u.name, a.text, a.created_at
		 FROM activity a JOIN users u ON u.id = a.user_id
		 WHERE a.home_id = $1 AND a.created_at > now() - interval '30 days'
		 ORDER BY a.created_at DESC, a.id DESC LIMIT 100`, r.PathValue("id"))
	if err != nil {
		serverError(w, err)
		return
	}
	activity, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Activity])
	if err != nil {
		serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, activity)
}
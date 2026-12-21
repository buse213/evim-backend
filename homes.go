package main

import (
	"crypto/rand"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

type Home struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	InviteCode string `json:"invite_code"`
	Role       string `json:"role"`
}

type Member struct {
	ID       string    `json:"id"`
	Name     string    `json:"name"`
	Role     string    `json:"role"`
	JoinedAt time.Time `json:"joined_at"`
	IsMe     bool      `json:"is_me"`
}

// POST /homes
func (s *Server) createHome(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name string `json:"name"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" {
		writeError(w, http.StatusBadRequest, "ev adı boş olamaz")
		return
	}

	// Ev ve sahibi birlikte kaydedilir: biri başarısız olursa ikisi de iptal olur.
	tx, err := s.db.Begin(r.Context())
	if err != nil {
		serverError(w, err)
		return
	}
	defer tx.Rollback(r.Context())

	home := Home{Name: in.Name, InviteCode: rand.Text()[:8], Role: "owner"}
	err = tx.QueryRow(r.Context(),
		`INSERT INTO homes (name, invite_code) VALUES ($1, $2) RETURNING id`,
		home.Name, home.InviteCode).Scan(&home.ID)
	if err != nil {
		serverError(w, err)
		return
	}

	_, err = tx.Exec(r.Context(),
		`INSERT INTO home_members (home_id, user_id, role) VALUES ($1, $2, 'owner')`,
		home.ID, currentUser(r).ID)
	if err != nil {
		serverError(w, err)
		return
	}

	if err := tx.Commit(r.Context()); err != nil {
		serverError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, home)
}

// POST /homes/join
func (s *Server) joinHome(w http.ResponseWriter, r *http.Request) {
	var in struct {
		InviteCode string `json:"invite_code"`
	}
	if !readJSON(w, r, &in) {
		return
	}

	var home Home
	err := s.db.QueryRow(r.Context(),
		`SELECT id, name, invite_code FROM homes WHERE invite_code = $1`,
		strings.ToUpper(strings.TrimSpace(in.InviteCode))).
		Scan(&home.ID, &home.Name, &home.InviteCode)
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, http.StatusNotFound, "davet kodu geçersiz")
		return
	}
	if err != nil {
		serverError(w, err)
		return
	}

	home.Role = "member"
	tag, err := s.db.Exec(r.Context(),
		`INSERT INTO home_members (home_id, user_id, role) VALUES ($1, $2, 'member')
		 ON CONFLICT DO NOTHING`, home.ID, currentUser(r).ID)
	if err != nil {
		serverError(w, err)
		return
	}
	if tag.RowsAffected() == 0 {
		writeError(w, http.StatusConflict, "bu evin zaten üyesisin")
		return
	}
	s.logActivity(r, home.ID, "member", "eve katıldı")
	writeJSON(w, http.StatusOK, home)
}

// GET /homes
func (s *Server) listHomes(w http.ResponseWriter, r *http.Request) {
	rows, err := s.db.Query(r.Context(),
		`SELECT h.id, h.name, h.invite_code, m.role
		 FROM homes h JOIN home_members m ON m.home_id = h.id
		 WHERE m.user_id = $1 ORDER BY m.joined_at`, currentUser(r).ID)
	if err != nil {
		serverError(w, err)
		return
	}
	homes, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Home])
	if err != nil {
		serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, homes)
}

// GET /homes/{id}/members
func (s *Server) listMembers(w http.ResponseWriter, r *http.Request) {
	homeID := r.PathValue("id")

	// Üye olmayan biri evin var olduğunu bile öğrenemez: 404 döner.
	var isMember bool
	err := s.db.QueryRow(r.Context(),
		`SELECT EXISTS (SELECT 1 FROM home_members WHERE user_id = $1 AND home_id::text = $2)`,
		currentUser(r).ID, homeID).Scan(&isMember)
	if err != nil {
		serverError(w, err)
		return
	}
	if !isMember {
		writeError(w, http.StatusNotFound, "ev bulunamadı")
		return
	}

	rows, err := s.db.Query(r.Context(),
		`SELECT u.id, u.name, m.role, m.joined_at, u.id = $2
		 FROM home_members m JOIN users u ON u.id = m.user_id
		 WHERE m.home_id = $1 ORDER BY m.joined_at`, homeID, currentUser(r).ID)
	if err != nil {
		serverError(w, err)
		return
	}
	members, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Member])
	if err != nil {
		serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, members)
}
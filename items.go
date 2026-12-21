package main

import (
	"errors"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
)

type Item struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Done    bool   `json:"done"`
	AddedBy string `json:"added_by"`
}

// Adresteki evin üyesi olmayanları durdurur.
func (s *Server) requireMember(next http.HandlerFunc) http.HandlerFunc {
	return s.requireAuth(func(w http.ResponseWriter, r *http.Request) {
		var isMember bool
		err := s.db.QueryRow(r.Context(),
			`SELECT EXISTS (SELECT 1 FROM home_members WHERE user_id = $1 AND home_id::text = $2)`,
			currentUser(r).ID, r.PathValue("id")).Scan(&isMember)
		if err != nil {
			serverError(w, err)
			return
		}
		if !isMember {
			writeError(w, http.StatusNotFound, "ev bulunamadı")
			return
		}
		next(w, r)
	})
}

// GET /homes/{id}/items
func (s *Server) listItems(w http.ResponseWriter, r *http.Request) {
	rows, err := s.db.Query(r.Context(),
		`SELECT i.id, i.name, i.done, COALESCE(u.name, '')
		 FROM shopping_items i LEFT JOIN users u ON u.id = i.added_by
		 WHERE i.home_id = $1 ORDER BY i.done, i.created_at`, r.PathValue("id"))
	if err != nil {
		serverError(w, err)
		return
	}
	items, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Item])
	if err != nil {
		serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, items)
}

// POST /homes/{id}/items
func (s *Server) addItem(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name string `json:"name"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" || utf8.RuneCountInString(in.Name) > 100 {
		writeError(w, http.StatusBadRequest, "ürün adı 1 ile 100 karakter arasında olmalı")
		return
	}

	user := currentUser(r)
	item := Item{Name: in.Name, AddedBy: user.Name}
	err := s.db.QueryRow(r.Context(),
		`INSERT INTO shopping_items (home_id, name, added_by) VALUES ($1, $2, $3) RETURNING id`,
		r.PathValue("id"), in.Name, user.ID).Scan(&item.ID)
	if err != nil {
		serverError(w, err)
		return
	}
	s.logActivity(r, r.PathValue("id"), "shopping", "listeye ekledi: "+item.Name)
	writeJSON(w, http.StatusCreated, item)
}

// PATCH /homes/{id}/items/{itemID}
// Alındı işareti, adı ya da ikisi birden değişebilir.
func (s *Server) updateItem(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Done *bool   `json:"done"`
		Name *string `json:"name"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	if in.Done == nil && in.Name == nil {
		writeError(w, http.StatusBadRequest, "değişecek bir şey yok")
		return
	}
	if in.Name != nil {
		name := strings.TrimSpace(*in.Name)
		if name == "" || utf8.RuneCountInString(name) > 100 {
			writeError(w, http.StatusBadRequest, "ürün adı 1 ile 100 karakter arasında olmalı")
			return
		}
		in.Name = &name
	}

	var item Item
	err := s.db.QueryRow(r.Context(),
		`UPDATE shopping_items i SET done = COALESCE($1, i.done), name = COALESCE($4, i.name)
		 WHERE i.home_id = $2 AND i.id::text = $3
		 RETURNING i.id, i.name, i.done,
		     COALESCE((SELECT u.name FROM users u WHERE u.id = i.added_by), '')`,
		in.Done, r.PathValue("id"), r.PathValue("itemID"), in.Name).
		Scan(&item.ID, &item.Name, &item.Done, &item.AddedBy)
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, http.StatusNotFound, "ürün bulunamadı")
		return
	}
	if err != nil {
		serverError(w, err)
		return
	}
	if in.Done != nil && *in.Done {
		s.logActivity(r, r.PathValue("id"), "shopping", "aldı: "+item.Name)
	}
	writeJSON(w, http.StatusOK, item)
}

// POST /homes/{id}/items/clear-done (alınanları listeden kaldırır)
func (s *Server) clearDoneItems(w http.ResponseWriter, r *http.Request) {
	tag, err := s.db.Exec(r.Context(),
		`DELETE FROM shopping_items WHERE home_id = $1 AND done`, r.PathValue("id"))
	if err != nil {
		serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]int64{"removed": tag.RowsAffected()})
}

// DELETE /homes/{id}/items/{itemID}
func (s *Server) deleteItem(w http.ResponseWriter, r *http.Request) {
	tag, err := s.db.Exec(r.Context(),
		`DELETE FROM shopping_items WHERE home_id = $1 AND id::text = $2`,
		r.PathValue("id"), r.PathValue("itemID"))
	if err != nil {
		serverError(w, err)
		return
	}
	if tag.RowsAffected() == 0 {
		writeError(w, http.StatusNotFound, "ürün bulunamadı")
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"deleted": true})
}
package main

import (
	"errors"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
)

var barcodePattern = regexp.MustCompile(`^\d{8,14}$`)

type PantryItem struct {
	ID        string  `json:"id"`
	Name      string  `json:"name"`
	ExpiresOn *string `json:"expires_on"`
	AddedBy   string  `json:"added_by"`
}

// GET /homes/{id}/pantry (tarihi en yakın olan üstte)
func (s *Server) listPantry(w http.ResponseWriter, r *http.Request) {
	rows, err := s.db.Query(r.Context(),
		`SELECT p.id, p.name, p.expires_on::text, COALESCE(u.name, '')
		 FROM pantry_items p LEFT JOIN users u ON u.id = p.added_by
		 WHERE p.home_id = $1
		 ORDER BY p.expires_on NULLS LAST, p.created_at`, r.PathValue("id"))
	if err != nil {
		serverError(w, err)
		return
	}
	items, err := pgx.CollectRows(rows, pgx.RowToStructByPos[PantryItem])
	if err != nil {
		serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, items)
}

// GET /homes/{id}/products/{barcode} (bu barkodu daha önce öğrendik mi?)
func (s *Server) getProduct(w http.ResponseWriter, r *http.Request) {
	var name string
	err := s.db.QueryRow(r.Context(),
		`SELECT name FROM products WHERE home_id = $1 AND barcode = $2`,
		r.PathValue("id"), r.PathValue("barcode")).Scan(&name)
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, http.StatusNotFound, "bu barkod henüz tanınmıyor")
		return
	}
	if err != nil {
		serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"name": name})
}

// POST /homes/{id}/pantry
func (s *Server) addPantryItem(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name      string `json:"name"`
		Barcode   string `json:"barcode"`
		ExpiresOn string `json:"expires_on"`
	}
	if !readJSON(w, r, &in) {
		return
	}

	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" || utf8.RuneCountInString(in.Name) > 100 {
		writeError(w, http.StatusBadRequest, "ürün adı 1 ile 100 karakter arasında olmalı")
		return
	}
	if in.Barcode != "" && !barcodePattern.MatchString(in.Barcode) {
		writeError(w, http.StatusBadRequest, "geçersiz barkod")
		return
	}
	expires, ok := readExpiry(w, in.ExpiresOn)
	if !ok {
		return
	}

	tx, err := s.db.Begin(r.Context())
	if err != nil {
		serverError(w, err)
		return
	}
	defer tx.Rollback(r.Context())

	// Barkodu öğren. Adı değiştirildiyse yenisini hatırla.
	if in.Barcode != "" {
		_, err = tx.Exec(r.Context(),
			`INSERT INTO products (home_id, barcode, name) VALUES ($1, $2, $3)
			 ON CONFLICT (home_id, barcode) DO UPDATE SET name = EXCLUDED.name`,
			r.PathValue("id"), in.Barcode, in.Name)
		if err != nil {
			serverError(w, err)
			return
		}
	}

	var id string
	err = tx.QueryRow(r.Context(),
		`INSERT INTO pantry_items (home_id, name, expires_on, added_by)
		 VALUES ($1, $2, $3, $4) RETURNING id`,
		r.PathValue("id"), in.Name, expires, currentUser(r).ID).Scan(&id)
	if err != nil {
		serverError(w, err)
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		serverError(w, err)
		return
	}
	s.logActivity(r, r.PathValue("id"), "pantry", "dolaba ekledi: "+in.Name)
	writeJSON(w, http.StatusCreated, map[string]string{"id": id})
}

// PUT /homes/{id}/pantry/{itemID} (evdeki herkes düzeltebilir)
func (s *Server) updatePantryItem(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name      string `json:"name"`
		ExpiresOn string `json:"expires_on"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" || utf8.RuneCountInString(in.Name) > 100 {
		writeError(w, http.StatusBadRequest, "ürün adı 1 ile 100 karakter arasında olmalı")
		return
	}
	expires, ok := readExpiry(w, in.ExpiresOn)
	if !ok {
		return
	}
	tag, err := s.db.Exec(r.Context(),
		`UPDATE pantry_items SET name = $3, expires_on = $4
		 WHERE home_id = $1 AND id::text = $2`,
		r.PathValue("id"), r.PathValue("itemID"), in.Name, expires)
	if err != nil {
		serverError(w, err)
		return
	}
	if tag.RowsAffected() == 0 {
		writeError(w, http.StatusNotFound, "ürün bulunamadı")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"id": r.PathValue("itemID")})
}

// Son kullanma tarihini okur. Boşsa tarih yok demektir.
func readExpiry(w http.ResponseWriter, text string) (*time.Time, bool) {
	if text == "" {
		return nil, true
	}
	date, err := time.Parse("2006-01-02", text)
	if err != nil || date.Year() < 2000 || date.Year() > 2100 {
		writeError(w, http.StatusBadRequest, "geçerli bir tarih gir")
		return nil, false
	}
	return &date, true
}

// POST /homes/{id}/pantry/{itemID}/finish
// Ürünü dolaptan çıkarır. "buy" doğruysa alışveriş listesine ekler.
func (s *Server) finishPantryItem(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Buy bool `json:"buy"`
	}
	if !readJSON(w, r, &in) {
		return
	}

	tx, err := s.db.Begin(r.Context())
	if err != nil {
		serverError(w, err)
		return
	}
	defer tx.Rollback(r.Context())

	var name string
	err = tx.QueryRow(r.Context(),
		`DELETE FROM pantry_items WHERE home_id = $1 AND id::text = $2 RETURNING name`,
		r.PathValue("id"), r.PathValue("itemID")).Scan(&name)
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, http.StatusNotFound, "ürün bulunamadı")
		return
	}
	if err != nil {
		serverError(w, err)
		return
	}

	if in.Buy {
		// Listede zaten alınmayı bekliyorsa ikinci kez ekleme.
		_, err = tx.Exec(r.Context(),
			`INSERT INTO shopping_items (home_id, name, added_by)
			 SELECT $1, $2, $3
			 WHERE NOT EXISTS (
			     SELECT 1 FROM shopping_items
			     WHERE home_id = $1 AND NOT done AND lower(name) = lower($2)
			 )`, r.PathValue("id"), name, currentUser(r).ID)
		if err != nil {
			serverError(w, err)
			return
		}
	}
	if err := tx.Commit(r.Context()); err != nil {
		serverError(w, err)
		return
	}
	s.logActivity(r, r.PathValue("id"), "pantry", "bitti olarak işaretledi: "+name)
	writeJSON(w, http.StatusOK, map[string]bool{"finished": true})
}
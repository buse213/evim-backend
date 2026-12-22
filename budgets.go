package main

import (
	"net/http"
	"slices"
)

// GET /homes/{id}/budgets → {"market": 300000, "fatura": 150000}
func (s *Server) listBudgets(w http.ResponseWriter, r *http.Request) {
	rows, err := s.db.Query(r.Context(),
		`SELECT category, limit_kurus FROM budgets WHERE home_id = $1`, r.PathValue("id"))
	if err != nil {
		serverError(w, err)
		return
	}
	defer rows.Close()
	budgets := map[string]int64{}
	for rows.Next() {
		var category string
		var limit int64
		if err := rows.Scan(&category, &limit); err != nil {
			serverError(w, err)
			return
		}
		budgets[category] = limit
	}
	if err := rows.Err(); err != nil {
		serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, budgets)
}

// PUT /homes/{id}/budgets {"market": 300000}
// Bütün bütçeler bununla değişir. Listede olmayan kategorinin bütçesi kalkar.
// Evdeki herkes değiştirebilir, ortak bütçe.
func (s *Server) saveBudgets(w http.ResponseWriter, r *http.Request) {
	var in map[string]int64
	if !readJSON(w, r, &in) {
		return
	}
	for category, limit := range in {
		if !slices.Contains(categories, category) {
			writeError(w, http.StatusBadRequest, "geçersiz kategori")
			return
		}
		if limit <= 0 || limit > maxAmountKurus {
			writeError(w, http.StatusBadRequest, "geçerli bir tutar gir")
			return
		}
	}

	tx, err := s.db.Begin(r.Context())
	if err != nil {
		serverError(w, err)
		return
	}
	defer tx.Rollback(r.Context())

	if _, err := tx.Exec(r.Context(), `DELETE FROM budgets WHERE home_id = $1`, r.PathValue("id")); err != nil {
		serverError(w, err)
		return
	}
	for category, limit := range in {
		_, err := tx.Exec(r.Context(),
			`INSERT INTO budgets (home_id, category, limit_kurus) VALUES ($1, $2, $3)`,
			r.PathValue("id"), category, limit)
		if err != nil {
			serverError(w, err)
			return
		}
	}
	if err := tx.Commit(r.Context()); err != nil {
		serverError(w, err)
		return
	}
	s.logActivity(r, r.PathValue("id"), "expense", "aylık bütçeyi güncelledi")
	writeJSON(w, http.StatusOK, in)
}
package main

import (
	"crypto/sha256"
	"net/http"
	"strings"
	"unicode/utf8"

	"golang.org/x/crypto/bcrypt"
)

// Şifresi doğru mu? Yanlışsa cevabı kendisi yazar.
func (s *Server) checkPassword(w http.ResponseWriter, r *http.Request, password string) bool {
	var hash string
	err := s.db.QueryRow(r.Context(),
		`SELECT password_hash FROM users WHERE id = $1`, currentUser(r).ID).Scan(&hash)
	if err != nil {
		serverError(w, err)
		return false
	}
	if bcrypt.CompareHashAndPassword([]byte(hash), []byte(password)) != nil {
		writeError(w, http.StatusForbidden, "şifren yanlış")
		return false
	}
	return true
}

// Bu isteği yapan oturumun özeti.
func currentSession(r *http.Request) []byte {
	token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	hash := sha256.Sum256([]byte(token))
	return hash[:]
}

// PATCH /me (adını değiştirir)
func (s *Server) updateMe(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name string `json:"name"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" || utf8.RuneCountInString(in.Name) > 50 {
		writeError(w, http.StatusBadRequest, "ad 1 ile 50 karakter arasında olmalı")
		return
	}

	user := currentUser(r)
	user.Name = in.Name
	_, err := s.db.Exec(r.Context(), `UPDATE users SET name = $2 WHERE id = $1`, user.ID, user.Name)
	if err != nil {
		serverError(w, err)
		return
	}

	// Evdekilerin ekranında yeni ad hemen görünsün.
	rows, err := s.db.Query(r.Context(),
		`SELECT home_id::text FROM home_members WHERE user_id = $1`, user.ID)
	if err == nil {
		for rows.Next() {
			var homeID string
			if rows.Scan(&homeID) == nil {
				hub.notify(homeID)
			}
		}
		rows.Close()
	}
	writeJSON(w, http.StatusOK, user)
}

// POST /me/password
// Şifre değişince bu telefon dışındaki bütün oturumlar kapanır.
func (s *Server) changePassword(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Current string `json:"current"`
		New     string `json:"new"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	if len(in.New) < 8 || len(in.New) > 72 {
		writeError(w, http.StatusBadRequest, "yeni şifre 8 ile 72 karakter arasında olmalı")
		return
	}
	if in.New == in.Current {
		writeError(w, http.StatusBadRequest, "yeni şifre eskisiyle aynı olamaz")
		return
	}
	if !s.checkPassword(w, r, in.Current) {
		return
	}

	hash, err := bcrypt.GenerateFromPassword([]byte(in.New), bcrypt.DefaultCost)
	if err != nil {
		serverError(w, err)
		return
	}
	tx, err := s.db.Begin(r.Context())
	if err != nil {
		serverError(w, err)
		return
	}
	defer tx.Rollback(r.Context())

	userID := currentUser(r).ID
	if _, err := tx.Exec(r.Context(),
		`UPDATE users SET password_hash = $2 WHERE id = $1`, userID, string(hash)); err != nil {
		serverError(w, err)
		return
	}
	tag, err := tx.Exec(r.Context(),
		`DELETE FROM sessions WHERE user_id = $1 AND token_hash <> $2`, userID, currentSession(r))
	if err != nil {
		serverError(w, err)
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]int64{"closed_sessions": tag.RowsAffected()})
}

// POST /me/delete
// Masraf geçmişi bozulmasın diye kayıt silinmez, kimliği silinir:
// adı "Silinmiş hesap" olur, e-postası ve şifresi kaldırılır.
func (s *Server) deleteMe(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Password string `json:"password"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	if !s.checkPassword(w, r, in.Password) {
		return
	}

	tx, err := s.db.Begin(r.Context())
	if err != nil {
		serverError(w, err)
		return
	}
	defer tx.Rollback(r.Context())

	userID := currentUser(r).ID
	// Kilit: bu sırada bir eve katılamasın.
	if _, err := tx.Exec(r.Context(), `SELECT 1 FROM users WHERE id = $1 FOR UPDATE`, userID); err != nil {
		serverError(w, err)
		return
	}
	var homes int
	if err := tx.QueryRow(r.Context(),
		`SELECT count(*) FROM home_members WHERE user_id = $1`, userID).Scan(&homes); err != nil {
		serverError(w, err)
		return
	}
	if homes > 0 {
		writeError(w, http.StatusConflict, "önce bütün evlerden ayrılmalısın")
		return
	}

	steps := []string{
		`UPDATE users SET name = 'Silinmiş hesap', email = 'silindi-' || id || '@evim.invalid',
		     password_hash = '' WHERE id = $1`,
		`DELETE FROM sessions WHERE user_id = $1`,
	}
	for _, step := range steps {
		if _, err := tx.Exec(r.Context(), step, userID); err != nil {
			serverError(w, err)
			return
		}
	}
	if err := tx.Commit(r.Context()); err != nil {
		serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"deleted": true})
}
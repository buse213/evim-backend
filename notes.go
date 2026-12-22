package main

import (
	"errors"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
)

type Note struct {
	ID           string    `json:"id"`
	Title        string    `json:"title"`
	Body         string    `json:"body"`
	UpdatedBy    string    `json:"updated_by"` // Son düzenleyenin adı.
	UpdatedAt    time.Time `json:"updated_at"`
	VisibleTo    []string  `json:"visible_to"`    // Boşsa evdeki herkes.
	VisibleNames []string  `json:"visible_names"` // Görebilenlerin adları.
}

// Not bu kişiye görünüyor mu? ($me: isteği yapanın kimliği)
func noteVisible(me string) string {
	return `(cardinality(n.visible_to) = 0 OR ` + me + `::uuid = ANY(n.visible_to))`
}

// GET /homes/{id}/notes (başlığa göre sıralı)
func (s *Server) listNotes(w http.ResponseWriter, r *http.Request) {
	rows, err := s.db.Query(r.Context(),
		`SELECT n.id, n.title, n.body, u.name, n.updated_at, n.visible_to::text[],
		     ARRAY(SELECT v.name FROM unnest(n.visible_to) WITH ORDINALITY x(uid, i)
		         JOIN users v ON v.id = x.uid ORDER BY x.i)
		 FROM notes n JOIN users u ON u.id = n.updated_by
		 WHERE n.home_id = $1 AND `+noteVisible("$2")+`
		 ORDER BY lower(n.title), n.id`, r.PathValue("id"), currentUser(r).ID)
	if err != nil {
		serverError(w, err)
		return
	}
	notes, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Note])
	if err != nil {
		serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, notes)
}

type noteInput struct {
	Title     string   `json:"title"`
	Body      string   `json:"body"`
	VisibleTo []string `json:"visible_to"` // Boşsa evdeki herkes.
}

// Gelen notu okur ve denetler. Sorun varsa cevabı kendisi yazar.
func (s *Server) readNote(w http.ResponseWriter, r *http.Request) (noteInput, bool) {
	var in noteInput
	if !readJSON(w, r, &in) {
		return in, false
	}
	in.Title = strings.TrimSpace(in.Title)
	in.Body = strings.TrimSpace(in.Body)
	problem := ""
	switch {
	case in.Title == "" || utf8.RuneCountInString(in.Title) > 100:
		problem = "başlık 1 ile 100 karakter arasında olmalı"
	case in.Body == "" || utf8.RuneCountInString(in.Body) > 2000:
		problem = "not 1 ile 2000 karakter arasında olmalı"
	}
	if problem != "" {
		writeError(w, http.StatusBadRequest, problem)
		return in, false
	}
	if len(in.VisibleTo) == 0 {
		in.VisibleTo = []string{}
		return in, true
	}

	// Seçilenler evin üyesi olmalı. Yazan kişi her zaman görür,
	// yoksa kendi notunu göremez ve düzeltemezdi.
	wanted := uniq(append(in.VisibleTo, currentUser(r).ID))
	members, err := s.membersInOrder(r, r.PathValue("id"))
	if err != nil {
		serverError(w, err)
		return in, false
	}
	in.VisibleTo = []string{}
	for _, member := range members {
		if wanted[member] {
			in.VisibleTo = append(in.VisibleTo, member)
		}
	}
	if len(in.VisibleTo) != len(wanted) {
		writeError(w, http.StatusBadRequest, "seçilen kişi bu evde değil")
		return in, false
	}
	return in, true
}

// POST /homes/{id}/notes
func (s *Server) addNote(w http.ResponseWriter, r *http.Request) {
	in, ok := s.readNote(w, r)
	if !ok {
		return
	}
	var count int
	err := s.db.QueryRow(r.Context(),
		`SELECT count(*) FROM notes WHERE home_id = $1`, r.PathValue("id")).Scan(&count)
	if err != nil {
		serverError(w, err)
		return
	}
	if count >= 100 {
		writeError(w, http.StatusConflict, "panoda en fazla 100 not olabilir")
		return
	}
	var id string
	err = s.db.QueryRow(r.Context(),
		`INSERT INTO notes (home_id, title, body, updated_by, visible_to)
		 VALUES ($1, $2, $3, $4, $5::text[]::uuid[]) RETURNING id`,
		r.PathValue("id"), in.Title, in.Body, currentUser(r).ID, in.VisibleTo).Scan(&id)
	if err != nil {
		serverError(w, err)
		return
	}
	// İçerik akışa yazılmaz: şifre gibi şeyler orada görünmesin.
	// Herkese açık olmayan notun başlığı da yazılmaz.
	if len(in.VisibleTo) == 0 {
		s.logActivity(r, r.PathValue("id"), "note", "panoya not ekledi: "+in.Title)
	}
	writeJSON(w, http.StatusCreated, map[string]string{"id": id})
}

// PUT /homes/{id}/notes/{noteID} (notu görebilen herkes düzenleyebilir)
func (s *Server) updateNote(w http.ResponseWriter, r *http.Request) {
	in, ok := s.readNote(w, r)
	if !ok {
		return
	}
	tag, err := s.db.Exec(r.Context(),
		`UPDATE notes n SET title = $3, body = $4, updated_by = $5, updated_at = now(),
		     visible_to = $6::text[]::uuid[]
		 WHERE n.home_id = $1 AND n.id::text = $2 AND `+noteVisible("$5"),
		r.PathValue("id"), r.PathValue("noteID"), in.Title, in.Body, currentUser(r).ID, in.VisibleTo)
	if err != nil {
		serverError(w, err)
		return
	}
	if tag.RowsAffected() == 0 {
		writeError(w, http.StatusNotFound, "not bulunamadı")
		return
	}
	if len(in.VisibleTo) == 0 {
		s.logActivity(r, r.PathValue("id"), "note", "panodaki notu düzenledi: "+in.Title)
	}
	writeJSON(w, http.StatusOK, map[string]string{"id": r.PathValue("noteID")})
}

// DELETE /homes/{id}/notes/{noteID} (notu görebilen herkes silebilir)
func (s *Server) deleteNote(w http.ResponseWriter, r *http.Request) {
	var title string
	var public bool
	err := s.db.QueryRow(r.Context(),
		`DELETE FROM notes n WHERE n.home_id = $1 AND n.id::text = $2 AND `+noteVisible("$3")+`
		 RETURNING n.title, cardinality(n.visible_to) = 0`,
		r.PathValue("id"), r.PathValue("noteID"), currentUser(r).ID).Scan(&title, &public)
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, http.StatusNotFound, "not bulunamadı")
		return
	}
	if err != nil {
		serverError(w, err)
		return
	}
	if public {
		s.logActivity(r, r.PathValue("id"), "note", "panodan notu sildi: "+title)
	}
	writeJSON(w, http.StatusOK, map[string]bool{"deleted": true})
}
package main

import (
	"errors"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
)

type Chore struct {
	ID          string     `json:"id"`
	Title       string     `json:"title"`
	EveryDays   int        `json:"every_days"`
	NextDue     string     `json:"next_due"`
	RotationIDs []string   `json:"rotation_ids"`
	Rotation    []string   `json:"rotation"`     // Sıradaki kişilerin adları.
	Counts      []int64    `json:"counts"`       // Son 30 günde kaç kez yaptılar?
	TurnID      string     `json:"turn_id"`      // Sıra kimde?
	IsMyTurn    bool       `json:"is_my_turn"`
	LastDoneBy  *string    `json:"last_done_by"`
	LastDoneAt  *time.Time `json:"last_done_at"`
	CanEdit     bool       `json:"can_edit"` // Ekleyen ya da ev sahibi.
}

// Sıra: işi en uzun süredir yapmamış kişi. Hiç yapmamış olan önce gelir,
// eşitlikte sıralamadaki yeri belirler.
const choreTurn = `(SELECT r.uid FROM unnest(c.rotation) WITH ORDINALITY r(uid, i)
    ORDER BY (SELECT max(l.done_at) FROM chore_log l
              WHERE l.chore_id = c.id AND l.done_by = r.uid) NULLS FIRST, r.i
    LIMIT 1)`

const canEditChore = `(c.created_by = $2 OR EXISTS (SELECT 1 FROM home_members m
    WHERE m.home_id = c.home_id AND m.user_id = $2 AND m.role = 'owner'))`

// GET /homes/{id}/chores (günü en yakın olan üstte)
func (s *Server) listChores(w http.ResponseWriter, r *http.Request) {
	rows, err := s.db.Query(r.Context(),
		`SELECT c.id, c.title, c.every_days, c.next_due::text, c.rotation::text[],
		     ARRAY(SELECT u.name FROM unnest(c.rotation) WITH ORDINALITY r(uid, i)
		         JOIN users u ON u.id = r.uid ORDER BY r.i),
		     ARRAY(SELECT (SELECT count(*) FROM chore_log l
		                   WHERE l.chore_id = c.id AND l.done_by = r.uid
		                     AND l.done_at > now() - interval '30 days')
		         FROM unnest(c.rotation) WITH ORDINALITY r(uid, i) ORDER BY r.i),
		     `+choreTurn+`::text,
		     `+choreTurn+` = $2,
		     (SELECT u.name FROM chore_log l JOIN users u ON u.id = l.done_by
		      WHERE l.chore_id = c.id ORDER BY l.done_at DESC LIMIT 1),
		     (SELECT max(l.done_at) FROM chore_log l WHERE l.chore_id = c.id),
		     `+canEditChore+`
		 FROM chores c WHERE c.home_id = $1
		 ORDER BY c.next_due, c.created_at`,
		r.PathValue("id"), currentUser(r).ID)
	if err != nil {
		serverError(w, err)
		return
	}
	chores, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Chore])
	if err != nil {
		serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, chores)
}

type choreInput struct {
	Title     string   `json:"title"`
	EveryDays int      `json:"every_days"`
	Rotation  []string `json:"rotation"`
	NextDue   string   `json:"next_due"`
	due       time.Time
}

// Gelen işi okur ve denetler. Sıradakiler evin üyesi olmalı.
// Sorun varsa cevabı kendisi yazar.
func (s *Server) readChore(w http.ResponseWriter, r *http.Request) (choreInput, bool) {
	var in choreInput
	if !readJSON(w, r, &in) {
		return in, false
	}
	in.Title = strings.TrimSpace(in.Title)
	due, dueErr := time.Parse("2006-01-02", in.NextDue)
	in.due = due
	problem := ""
	switch {
	case in.Title == "" || utf8.RuneCountInString(in.Title) > 100:
		problem = "iş adı 1 ile 100 karakter arasında olmalı"
	case in.EveryDays < 1 || in.EveryDays > 365:
		problem = "sıklık 1 ile 365 gün arasında olmalı"
	case dueErr != nil || due.Year() < 2000 || due.Year() > 2100:
		problem = "geçerli bir tarih gir"
	case len(in.Rotation) == 0:
		problem = "en az bir kişi seç"
	}
	if problem != "" {
		writeError(w, http.StatusBadRequest, problem)
		return in, false
	}

	members, err := s.membersInOrder(r, r.PathValue("id"))
	if err != nil {
		serverError(w, err)
		return in, false
	}
	rotation := []string{}
	for _, member := range members { // Sıra, eve katılma sırasına göre.
		for _, person := range in.Rotation {
			if person == member {
				rotation = append(rotation, member)
				break
			}
		}
	}
	if len(rotation) != len(uniq(in.Rotation)) {
		writeError(w, http.StatusBadRequest, "seçilen kişi bu evde değil")
		return in, false
	}
	in.Rotation = rotation
	return in, true
}

func uniq(list []string) map[string]bool {
	seen := map[string]bool{}
	for _, item := range list {
		seen[item] = true
	}
	return seen
}

func (s *Server) membersInOrder(r *http.Request, homeID string) ([]string, error) {
	rows, err := s.db.Query(r.Context(),
		`SELECT user_id::text FROM home_members WHERE home_id = $1 ORDER BY joined_at, user_id`, homeID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// POST /homes/{id}/chores
func (s *Server) addChore(w http.ResponseWriter, r *http.Request) {
	in, ok := s.readChore(w, r)
	if !ok {
		return
	}
	var id string
	err := s.db.QueryRow(r.Context(),
		`INSERT INTO chores (home_id, title, every_days, rotation, next_due, created_by)
		 VALUES ($1, $2, $3, $4::text[]::uuid[], $5, $6) RETURNING id`,
		r.PathValue("id"), in.Title, in.EveryDays, in.Rotation, in.due, currentUser(r).ID).Scan(&id)
	if err != nil {
		serverError(w, err)
		return
	}
	s.logActivity(r, r.PathValue("id"), "chore", "yeni ev işi ekledi: "+in.Title)
	writeJSON(w, http.StatusCreated, map[string]string{"id": id})
}

// PUT /homes/{id}/chores/{choreID} (ekleyen ya da ev sahibi)
func (s *Server) updateChore(w http.ResponseWriter, r *http.Request) {
	in, ok := s.readChore(w, r)
	if !ok {
		return
	}
	tag, err := s.db.Exec(r.Context(),
		`UPDATE chores c SET title = $4, every_days = $5, rotation = $6::text[]::uuid[], next_due = $7
		 WHERE c.home_id = $1 AND c.id::text = $3 AND `+canEditChore,
		r.PathValue("id"), currentUser(r).ID, r.PathValue("choreID"),
		in.Title, in.EveryDays, in.Rotation, in.due)
	if err != nil {
		serverError(w, err)
		return
	}
	if tag.RowsAffected() == 0 {
		writeError(w, http.StatusNotFound, "iş bulunamadı")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"id": r.PathValue("choreID")})
}

// DELETE /homes/{id}/chores/{choreID} (ekleyen ya da ev sahibi)
func (s *Server) deleteChore(w http.ResponseWriter, r *http.Request) {
	tag, err := s.db.Exec(r.Context(),
		`DELETE FROM chores c WHERE c.home_id = $1 AND c.id::text = $3 AND `+canEditChore,
		r.PathValue("id"), currentUser(r).ID, r.PathValue("choreID"))
	if err != nil {
		serverError(w, err)
		return
	}
	if tag.RowsAffected() == 0 {
		writeError(w, http.StatusNotFound, "iş bulunamadı")
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"deleted": true})
}

// POST /homes/{id}/chores/{choreID}/done
// Evdeki herkes işaretleyebilir. Sonraki gün, bugünden itibaren sayılır.
func (s *Server) doneChore(w http.ResponseWriter, r *http.Request) {
	tx, err := s.db.Begin(r.Context())
	if err != nil {
		serverError(w, err)
		return
	}
	defer tx.Rollback(r.Context())

	// FOR UPDATE: iki kişi aynı anda basarsa ikincisi bekler.
	// Aynı kişi 10 dakika içinde ikinci kez basarsa sayılmaz (yanlışlıkla basma).
	var recent bool
	var title string
	err = tx.QueryRow(r.Context(),
		`SELECT EXISTS (SELECT 1 FROM chore_log l WHERE l.chore_id = c.id
		     AND l.done_by = $3 AND l.done_at > now() - interval '10 minutes'), c.title
		 FROM chores c WHERE c.home_id = $1 AND c.id::text = $2 FOR UPDATE`,
		r.PathValue("id"), r.PathValue("choreID"), currentUser(r).ID).Scan(&recent, &title)
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, http.StatusNotFound, "iş bulunamadı")
		return
	}
	if err != nil {
		serverError(w, err)
		return
	}
	// Yanlışlıkla iki kez basılınca iki kez sayılmasın.
	if recent {
		writeError(w, http.StatusConflict, "bunu az önce zaten işaretledin")
		return
	}

	_, err = tx.Exec(r.Context(),
		`INSERT INTO chore_log (chore_id, done_by) SELECT id, $2 FROM chores WHERE id::text = $1`,
		r.PathValue("choreID"), currentUser(r).ID)
	if err != nil {
		serverError(w, err)
		return
	}
	_, err = tx.Exec(r.Context(),
		`UPDATE chores SET next_due = CURRENT_DATE + every_days WHERE id::text = $1`,
		r.PathValue("choreID"))
	if err != nil {
		serverError(w, err)
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		serverError(w, err)
		return
	}
	s.logActivity(r, r.PathValue("id"), "chore", "yaptı: "+title)
	writeJSON(w, http.StatusOK, map[string]bool{"done": true})
}
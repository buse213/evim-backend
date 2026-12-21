package main

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
)

type Bill struct {
	ID           string   `json:"id"`
	Title        string   `json:"title"`
	Category     string   `json:"category"`
	AmountKurus  *int64   `json:"amount_kurus"` // Her ay değişiyorsa boş.
	PeriodMonths int      `json:"period_months"`
	NextDue      string   `json:"next_due"`
	SharedWith   []string `json:"shared_with"` // Boşsa evdeki herkes.
	IsMine       bool     `json:"is_mine"`
}

// Evdeki herkesin kimliği.
func memberIDs(ctx context.Context, db querier, homeID string) ([]string, error) {
	rows, err := db.Query(ctx,
		`SELECT user_id::text FROM home_members WHERE home_id = $1 ORDER BY user_id`, homeID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// Sonraki ödeme günü. Ayın 31'i seçildiyse şubatta 28'ine (ya da 29'una) iner,
// martta yeniden 31'ine döner.
func nextDue(current time.Time, dueDay, months int) time.Time {
	first := time.Date(current.Year(), current.Month()+time.Month(months), 1, 0, 0, 0, 0, time.UTC)
	lastDay := first.AddDate(0, 1, -1).Day()
	return first.AddDate(0, 0, min(dueDay, lastDay)-1)
}

// GET /homes/{id}/bills
func (s *Server) listBills(w http.ResponseWriter, r *http.Request) {
	rows, err := s.db.Query(r.Context(),
		`SELECT b.id, b.title, b.category, b.amount_kurus, b.period_months, b.next_due::text,
		     ARRAY(SELECT u.name FROM users u WHERE u.id = ANY(b.participants) ORDER BY u.name),
		     b.created_by = $2
		 FROM bills b WHERE b.home_id = $1 ORDER BY b.next_due, b.created_at`,
		r.PathValue("id"), currentUser(r).ID)
	if err != nil {
		serverError(w, err)
		return
	}
	bills, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Bill])
	if err != nil {
		serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, bills)
}

// POST /homes/{id}/bills
func (s *Server) addBill(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Title        string   `json:"title"`
		Category     string   `json:"category"`
		AmountKurus  *int64   `json:"amount_kurus"`
		PeriodMonths int      `json:"period_months"`
		NextDue      string   `json:"next_due"`
		Participants []string `json:"participants"`
	}
	if !readJSON(w, r, &in) {
		return
	}

	in.Title = strings.TrimSpace(in.Title)
	due, dueErr := time.Parse("2006-01-02", in.NextDue)
	problem := ""
	switch {
	case in.Title == "" || utf8.RuneCountInString(in.Title) > 100:
		problem = "ad 1 ile 100 karakter arasında olmalı"
	case !slices.Contains(categories, in.Category):
		problem = "geçersiz kategori"
	case in.AmountKurus != nil && (*in.AmountKurus <= 0 || *in.AmountKurus > maxAmountKurus):
		problem = "geçerli bir tutar gir"
	case in.PeriodMonths != 1 && in.PeriodMonths != 12:
		problem = "ödeme aylık ya da yıllık olmalı"
	case dueErr != nil || due.Year() < 2000 || due.Year() > 2100:
		problem = "geçerli bir tarih gir"
	}
	if problem != "" {
		writeError(w, http.StatusBadRequest, problem)
		return
	}

	members, err := memberIDs(r.Context(), s.db, r.PathValue("id"))
	if err != nil {
		serverError(w, err)
		return
	}
	participants := []string{}
	for _, member := range members { // Aynı kişi iki kez yazılsa da bir kez sayılır.
		if slices.Contains(in.Participants, member) {
			participants = append(participants, member)
		}
	}
	for _, person := range in.Participants {
		if !slices.Contains(members, person) {
			writeError(w, http.StatusBadRequest, "seçilen kişi bu evde değil")
			return
		}
	}

	var id string
	err = s.db.QueryRow(r.Context(),
		`INSERT INTO bills (home_id, title, category, amount_kurus, period_months, due_day, next_due, created_by, participants)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9::text[]::uuid[]) RETURNING id`,
		r.PathValue("id"), in.Title, in.Category, in.AmountKurus, in.PeriodMonths,
		due.Day(), due, currentUser(r).ID, participants).Scan(&id)
	if err != nil {
		serverError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]string{"id": id})
}

// DELETE /homes/{id}/bills/{billID} (sadece ekleyen silebilir)
func (s *Server) deleteBill(w http.ResponseWriter, r *http.Request) {
	tag, err := s.db.Exec(r.Context(),
		`DELETE FROM bills WHERE home_id = $1 AND id::text = $2 AND created_by = $3`,
		r.PathValue("id"), r.PathValue("billID"), currentUser(r).ID)
	if err != nil {
		serverError(w, err)
		return
	}
	if tag.RowsAffected() == 0 {
		writeError(w, http.StatusNotFound, "ödeme bulunamadı")
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"deleted": true})
}

// POST /homes/{id}/bills/{billID}/pay
// Faturayı ödeyen kişi olarak masraf ekler, bölüşenlere eşit böler
// ve sıradaki ödeme gününe geçer.
func (s *Server) payBill(w http.ResponseWriter, r *http.Request) {
	var in struct {
		AmountKurus int64  `json:"amount_kurus"`
		Due         string `json:"due"` // Hangi ayın ödemesi?
	}
	if !readJSON(w, r, &in) {
		return
	}
	if in.AmountKurus <= 0 || in.AmountKurus > maxAmountKurus {
		writeError(w, http.StatusBadRequest, "geçerli bir tutar gir")
		return
	}

	tx, err := s.db.Begin(r.Context())
	if err != nil {
		serverError(w, err)
		return
	}
	defer tx.Rollback(r.Context())

	// Bu sırada biri evden çıkarılamasın.
	if err := lockHome(r.Context(), tx, r.PathValue("id"), false); err != nil {
		serverError(w, err)
		return
	}

	// FOR UPDATE: aynı faturayı iki kişi aynı anda öderse ikincisi bekler.
	var id, title, category string
	var period, dueDay int
	var due time.Time
	var participants []string
	err = tx.QueryRow(r.Context(),
		`SELECT id, title, category, period_months, due_day, next_due, participants::text[]
		 FROM bills WHERE home_id = $1 AND id::text = $2 FOR UPDATE`,
		r.PathValue("id"), r.PathValue("billID")).
		Scan(&id, &title, &category, &period, &dueDay, &due, &participants)
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, http.StatusNotFound, "ödeme bulunamadı")
		return
	}
	if err != nil {
		serverError(w, err)
		return
	}
	if due.Format("2006-01-02") != in.Due {
		writeError(w, http.StatusConflict, "bu ödeme zaten yapılmış, listeyi yenile")
		return
	}

	if len(participants) == 0 { // Seçim yoksa herkes bölüşür.
		participants, err = memberIDs(r.Context(), tx, r.PathValue("id"))
		if err != nil {
			serverError(w, err)
			return
		}
	}

	me := currentUser(r).ID
	var expenseID string
	err = tx.QueryRow(r.Context(),
		`INSERT INTO expenses (home_id, title, category, amount_kurus, paid_by, created_by, spent_on)
		 VALUES ($1, $2, $3, $4, $5, $5, CURRENT_DATE) RETURNING id`,
		r.PathValue("id"), title, category, in.AmountKurus, me).Scan(&expenseID)
	if err != nil {
		serverError(w, err)
		return
	}
	for i, share := range splitEqually(in.AmountKurus, len(participants)) {
		_, err = tx.Exec(r.Context(),
			`INSERT INTO expense_shares (expense_id, user_id, share_kurus) VALUES ($1, $2, $3)`,
			expenseID, participants[i], share)
		if err != nil {
			serverError(w, err)
			return
		}
	}

	next := nextDue(due, dueDay, period)
	_, err = tx.Exec(r.Context(), `UPDATE bills SET next_due = $1 WHERE id = $2`, next, id)
	if err != nil {
		serverError(w, err)
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"next_due": next.Format("2006-01-02")})
}
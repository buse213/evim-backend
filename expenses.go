package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
)

const maxAmountKurus = 1_000_000_000 // 10 milyon TL

var categories = []string{"market", "fatura", "kira", "ulasim", "eglence", "diger"}

type Expense struct {
	ID          string   `json:"id"`
	Title       string   `json:"title"`
	Category    string   `json:"category"`
	AmountKurus int64    `json:"amount_kurus"`
	SpentOn     string   `json:"spent_on"`
	PaidBy      string   `json:"paid_by"`
	SharedWith  []string `json:"shared_with"`
	MyShare     int64    `json:"my_share_kurus"`
	IsMine      bool     `json:"is_mine"`
	PaidByID    string   `json:"paid_by_id"`
	SharedIDs   []string `json:"participant_ids"`
	Locked      bool     `json:"locked"` // İçindeki biri evden ayrıldıysa değiştirilemez.
}

type expenseInput struct {
	Title        string   `json:"title"`
	Category     string   `json:"category"`
	AmountKurus  int64    `json:"amount_kurus"`
	SpentOn      string   `json:"spent_on"`
	PaidBy       string   `json:"paid_by"`
	Participants []string `json:"participants"`
	// Alışveriş listesinden geliyorsa, masrafla birlikte listeden kalkacak ürünler.
	ShoppingItems []string `json:"shopping_items"`
	date          time.Time
}

// pgx.Tx ve pgxpool.Pool'un ortak kısmı.
type querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// Evdeki herkesin durumu: ödedikleri - payları + gönderdikleri - aldıkları.
func homeBalances(ctx context.Context, db querier, homeID string) ([]Balance, error) {
	rows, err := db.Query(ctx,
		`SELECT u.id, u.name, (
		     COALESCE((SELECT sum(e.amount_kurus) FROM expenses e
		         WHERE e.home_id = m.home_id AND e.paid_by = u.id), 0)
		     - COALESCE((SELECT sum(s.share_kurus) FROM expense_shares s
		         JOIN expenses e ON e.id = s.expense_id
		         WHERE e.home_id = m.home_id AND s.user_id = u.id), 0)
		     + COALESCE((SELECT sum(t.amount_kurus) FROM settlements t
		         WHERE t.home_id = m.home_id AND t.from_user = u.id), 0)
		     - COALESCE((SELECT sum(t.amount_kurus) FROM settlements t
		         WHERE t.home_id = m.home_id AND t.to_user = u.id), 0)
		 )::bigint
		 FROM home_members m JOIN users u ON u.id = m.user_id
		 WHERE m.home_id = $1 ORDER BY m.joined_at, u.id`, homeID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Balance])
}

// GET /homes/{id}/expenses
// ?month=2026-12 verilirse sadece o ayın masrafları gelir.
func (s *Server) listExpenses(w http.ResponseWriter, r *http.Request) {
	var month *time.Time
	if text := r.URL.Query().Get("month"); text != "" {
		start, err := time.Parse("2006-01", text)
		if err != nil || start.Year() < 2000 || start.Year() > 2100 {
			writeError(w, http.StatusBadRequest, "ay 2026-12 biçiminde olmalı")
			return
		}
		month = &start
	}

	rows, err := s.db.Query(r.Context(),
		`SELECT e.id, e.title, e.category, e.amount_kurus, e.spent_on::text, p.name,
		     ARRAY(SELECT u.name FROM expense_shares s JOIN users u ON u.id = s.user_id
		         WHERE s.expense_id = e.id ORDER BY u.name),
		     COALESCE((SELECT s.share_kurus FROM expense_shares s
		         WHERE s.expense_id = e.id AND s.user_id = $2), 0),
		     e.created_by = $2,
		     e.paid_by::text,
		     ARRAY(SELECT s.user_id::text FROM expense_shares s
		         WHERE s.expense_id = e.id ORDER BY s.user_id),
		     `+lockedExpense+`
		 FROM expenses e JOIN users p ON p.id = e.paid_by
		 WHERE e.home_id = $1
		   AND ($3::date IS NULL OR (e.spent_on >= $3 AND e.spent_on < $3::date + interval '1 month'))
		 ORDER BY e.spent_on DESC, e.created_at DESC LIMIT 500`,
		r.PathValue("id"), currentUser(r).ID, month)
	if err != nil {
		serverError(w, err)
		return
	}
	expenses, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Expense])
	if err != nil {
		serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, expenses)
}

// GET /homes/{id}/expenses/months
// Son 24 ayın toplamları, en yenisi önce: [{"month": "2026-12", "total_kurus": 125000}]
func (s *Server) expenseMonths(w http.ResponseWriter, r *http.Request) {
	type monthTotal struct {
		Month string `json:"month"`
		Total int64  `json:"total_kurus"`
	}
	rows, err := s.db.Query(r.Context(),
		`SELECT to_char(spent_on, 'YYYY-MM') AS month, sum(amount_kurus)::bigint
		 FROM expenses WHERE home_id = $1
		 GROUP BY month ORDER BY month DESC LIMIT 24`, r.PathValue("id"))
	if err != nil {
		serverError(w, err)
		return
	}
	months, err := pgx.CollectRows(rows, pgx.RowToStructByPos[monthTotal])
	if err != nil {
		serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, months)
}

// Masraftaki biri (ödeyen ya da bölüşen) artık evde değil mi?
// Öyleyse masraf silinir ya da değişirse kalanların hesabı tutmaz.
const lockedExpense = `EXISTS (
    SELECT 1 FROM (
        SELECT e.paid_by AS user_id
        UNION SELECT s.user_id FROM expense_shares s WHERE s.expense_id = e.id
    ) p
    WHERE p.user_id NOT IN (SELECT m.user_id FROM home_members m WHERE m.home_id = e.home_id))`

// Gelen masrafı okur ve denetler. Sorun varsa cevabı kendisi yazar.
func readExpense(w http.ResponseWriter, r *http.Request) (expenseInput, bool) {
	var in expenseInput
	if !readJSON(w, r, &in) {
		return in, false
	}

	in.Title = strings.TrimSpace(in.Title)
	slices.Sort(in.Participants)
	in.Participants = slices.Compact(in.Participants) // Aynı kişi iki kez sayılmasın.
	date, dateErr := time.Parse("2006-01-02", in.SpentOn)
	in.date = date
	problem := ""
	switch {
	case in.Title == "" || utf8.RuneCountInString(in.Title) > 100:
		problem = "açıklama 1 ile 100 karakter arasında olmalı"
	case !slices.Contains(categories, in.Category):
		problem = "geçersiz kategori"
	case in.AmountKurus <= 0 || in.AmountKurus > maxAmountKurus:
		problem = "geçerli bir tutar gir"
	case dateErr != nil || date.Year() < 2000 || date.After(time.Now().AddDate(0, 0, 1)):
		problem = "geçerli bir tarih gir"
	case len(in.Participants) == 0:
		problem = "en az bir kişi seç"
	}
	if problem != "" {
		writeError(w, http.StatusBadRequest, problem)
		return in, false
	}
	return in, true
}

// Ödeyen ve bölüşenler bu evde mi? Evi kilitledikten sonra çağrılmalı.
func checkPeople(w http.ResponseWriter, r *http.Request, tx pgx.Tx, in expenseInput) bool {
	members, err := memberIDs(r.Context(), tx, r.PathValue("id"))
	if err != nil {
		serverError(w, err)
		return false
	}
	for _, person := range append([]string{in.PaidBy}, in.Participants...) {
		if !slices.Contains(members, person) {
			writeError(w, http.StatusBadRequest, "seçilen kişi bu evde değil")
			return false
		}
	}
	return true
}

// Tutarı bölüşenlere eşit dağıtır.
func saveShares(r *http.Request, tx pgx.Tx, expenseID string, in expenseInput) error {
	for i, share := range splitEqually(in.AmountKurus, len(in.Participants)) {
		_, err := tx.Exec(r.Context(),
			`INSERT INTO expense_shares (expense_id, user_id, share_kurus) VALUES ($1, $2, $3)`,
			expenseID, in.Participants[i], share)
		if err != nil {
			return err
		}
	}
	return nil
}

// POST /homes/{id}/expenses
func (s *Server) addExpense(w http.ResponseWriter, r *http.Request) {
	in, ok := readExpense(w, r)
	if !ok {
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
	if !checkPeople(w, r, tx, in) {
		return
	}

	var id string
	err = tx.QueryRow(r.Context(),
		`INSERT INTO expenses (home_id, title, category, amount_kurus, paid_by, created_by, spent_on)
		 VALUES ($1, $2, $3, $4, $5, $6, $7) RETURNING id`,
		r.PathValue("id"), in.Title, in.Category, in.AmountKurus, in.PaidBy,
		currentUser(r).ID, in.date).Scan(&id)
	if err != nil {
		serverError(w, err)
		return
	}
	if err := saveShares(r, tx, id, in); err != nil {
		serverError(w, err)
		return
	}
	// Aynı işlemde: masraf eklenemezse ürünler de listede kalır.
	if len(in.ShoppingItems) > 0 {
		_, err = tx.Exec(r.Context(),
			`DELETE FROM shopping_items WHERE home_id = $1 AND done AND id::text = ANY($2)`,
			r.PathValue("id"), in.ShoppingItems)
		if err != nil {
			serverError(w, err)
			return
		}
	}
	if err := tx.Commit(r.Context()); err != nil {
		serverError(w, err)
		return
	}
	s.logActivity(r, r.PathValue("id"), "expense",
		fmt.Sprintf("%s «%s» masrafı ekledi", formatTL(in.AmountKurus), in.Title))
	writeJSON(w, http.StatusCreated, map[string]string{"id": id})
}

// Değiştirilecek ya da silinecek masrafı kilitleyip bulur.
// Sadece ekleyen dokunabilir. Sorun varsa cevabı kendisi yazar.
func findMyExpense(w http.ResponseWriter, r *http.Request, tx pgx.Tx) bool {
	if err := lockHome(r.Context(), tx, r.PathValue("id"), false); err != nil {
		serverError(w, err)
		return false
	}
	var locked bool
	err := tx.QueryRow(r.Context(),
		`SELECT `+lockedExpense+` FROM expenses e
		 WHERE e.home_id = $1 AND e.id::text = $2 AND e.created_by = $3 FOR UPDATE`,
		r.PathValue("id"), r.PathValue("expenseID"), currentUser(r).ID).Scan(&locked)
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, http.StatusNotFound, "masraf bulunamadı")
		return false
	}
	if err != nil {
		serverError(w, err)
		return false
	}
	if locked {
		writeError(w, http.StatusConflict, "bu masraftaki biri evden ayrıldı, değiştirilemez")
		return false
	}
	return true
}

// PUT /homes/{id}/expenses/{expenseID} (sadece ekleyen değiştirebilir)
func (s *Server) updateExpense(w http.ResponseWriter, r *http.Request) {
	in, ok := readExpense(w, r)
	if !ok {
		return
	}

	tx, err := s.db.Begin(r.Context())
	if err != nil {
		serverError(w, err)
		return
	}
	defer tx.Rollback(r.Context())

	if !findMyExpense(w, r, tx) || !checkPeople(w, r, tx, in) {
		return
	}
	id := r.PathValue("expenseID")
	_, err = tx.Exec(r.Context(),
		`UPDATE expenses SET title = $2, category = $3, amount_kurus = $4, paid_by = $5, spent_on = $6
		 WHERE id::text = $1`,
		id, in.Title, in.Category, in.AmountKurus, in.PaidBy, in.date)
	if err != nil {
		serverError(w, err)
		return
	}
	// Paylar baştan hesaplanır.
	if _, err := tx.Exec(r.Context(), `DELETE FROM expense_shares WHERE expense_id::text = $1`, id); err != nil {
		serverError(w, err)
		return
	}
	if err := saveShares(r, tx, id, in); err != nil {
		serverError(w, err)
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		serverError(w, err)
		return
	}
	s.logActivity(r, r.PathValue("id"), "expense",
		fmt.Sprintf("«%s» masrafını düzenledi (%s)", in.Title, formatTL(in.AmountKurus)))
	writeJSON(w, http.StatusOK, map[string]string{"id": id})
}

// DELETE /homes/{id}/expenses/{expenseID} (sadece ekleyen silebilir)
func (s *Server) deleteExpense(w http.ResponseWriter, r *http.Request) {
	tx, err := s.db.Begin(r.Context())
	if err != nil {
		serverError(w, err)
		return
	}
	defer tx.Rollback(r.Context())

	if !findMyExpense(w, r, tx) {
		return
	}
	var title string
	err = tx.QueryRow(r.Context(),
		`DELETE FROM expenses WHERE id::text = $1 RETURNING title`, r.PathValue("expenseID")).Scan(&title)
	if err != nil {
		serverError(w, err)
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		serverError(w, err)
		return
	}
	s.logActivity(r, r.PathValue("id"), "expense", "«"+title+"» masrafını sildi")
	writeJSON(w, http.StatusOK, map[string]bool{"deleted": true})
}

// GET /homes/{id}/balances
func (s *Server) getBalances(w http.ResponseWriter, r *http.Request) {
	balances, err := homeBalances(r.Context(), s.db, r.PathValue("id"))
	if err != nil {
		serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"me":        currentUser(r).ID,
		"balances":  balances,
		"transfers": settleUp(balances),
	})
}

// POST /homes/{id}/settlements ("borcumu verdim" ya da "paramı aldım")
func (s *Server) addSettlement(w http.ResponseWriter, r *http.Request) {
	var in struct {
		From        string `json:"from"`
		To          string `json:"to"`
		AmountKurus int64  `json:"amount_kurus"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	me := currentUser(r).ID
	if in.From != me && in.To != me {
		writeError(w, http.StatusForbidden, "sadece kendi ödemeni işaretleyebilirsin")
		return
	}

	tx, err := s.db.Begin(r.Context())
	if err != nil {
		serverError(w, err)
		return
	}
	defer tx.Rollback(r.Context())

	// Evi kilitle: iki kişi aynı ödemeyi aynı anda işaretlerse ikincisi bekler.
	_, err = tx.Exec(r.Context(),
		`SELECT 1 FROM homes WHERE id = $1 FOR UPDATE`, r.PathValue("id"))
	if err != nil {
		serverError(w, err)
		return
	}
	balances, err := homeBalances(r.Context(), tx, r.PathValue("id"))
	if err != nil {
		serverError(w, err)
		return
	}
	// Ödeme hâlâ geçerli mi? Arada başka masraf eklenmiş ya da ödenmiş olabilir.
	valid := slices.ContainsFunc(settleUp(balances), func(t Transfer) bool {
		return t.From == in.From && t.To == in.To &&
			in.AmountKurus > 0 && in.AmountKurus <= t.Kurus
	})
	if !valid {
		writeError(w, http.StatusConflict, "borç değişmiş, listeyi yenile")
		return
	}

	_, err = tx.Exec(r.Context(),
		`INSERT INTO settlements (home_id, from_user, to_user, amount_kurus)
		 VALUES ($1, $2, $3, $4)`,
		r.PathValue("id"), in.From, in.To, in.AmountKurus)
	if err != nil {
		serverError(w, err)
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		serverError(w, err)
		return
	}
	names := map[string]string{}
	for _, b := range balances {
		names[b.UserID] = b.Name
	}
	s.logActivity(r, r.PathValue("id"), "expense",
		fmt.Sprintf("ödeşti olarak işaretledi: %s → %s, %s", names[in.From], names[in.To], formatTL(in.AmountKurus)))
	writeJSON(w, http.StatusCreated, map[string]bool{"settled": true})
}
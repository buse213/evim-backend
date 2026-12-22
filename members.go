package main

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"
)

// Masraf, ödeme ya da üye değişikliği yapan herkes önce evi kilitler.
// Masraf ekleyenler birbirini beklemez (FOR SHARE), ama üye çıkarılırken
// (FOR UPDATE) yeni masraf eklenemez. Böylece hesap hep tutarlı kalır.
func lockHome(ctx context.Context, tx pgx.Tx, homeID string, forUpdate bool) error {
	mode := "FOR SHARE"
	if forUpdate {
		mode = "FOR UPDATE"
	}
	_, err := tx.Exec(ctx, `SELECT 1 FROM homes WHERE id = $1 `+mode, homeID)
	return err
}

func (s *Server) isOwner(ctx context.Context, homeID, userID string) (bool, error) {
	var owner bool
	err := s.db.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM home_members
		     WHERE home_id = $1 AND user_id = $2 AND role = 'owner')`,
		homeID, userID).Scan(&owner)
	return owner, err
}

func formatTL(kurus int64) string {
	if kurus < 0 {
		kurus = -kurus
	}
	return fmt.Sprintf("%d,%02d TL", kurus/100, kurus%100)
}

// POST /homes/{id}/leave
func (s *Server) leaveHome(w http.ResponseWriter, r *http.Request) {
	s.removeMember(w, r, currentUser(r).ID)
}

// DELETE /homes/{id}/members/{userID} (sadece ev sahibi)
func (s *Server) kickMember(w http.ResponseWriter, r *http.Request) {
	userID := r.PathValue("userID")
	if userID == currentUser(r).ID {
		writeError(w, http.StatusBadRequest, "kendini çıkaramazsın, evden ayrıl")
		return
	}
	owner, err := s.isOwner(r.Context(), r.PathValue("id"), currentUser(r).ID)
	if err != nil {
		serverError(w, err)
		return
	}
	if !owner {
		writeError(w, http.StatusForbidden, "üyeleri sadece ev sahibi çıkarabilir")
		return
	}
	s.removeMember(w, r, userID)
}

func (s *Server) removeMember(w http.ResponseWriter, r *http.Request, userID string) {
	ctx, homeID := r.Context(), r.PathValue("id")
	self := userID == currentUser(r).ID

	tx, err := s.db.Begin(ctx)
	if err != nil {
		serverError(w, err)
		return
	}
	defer tx.Rollback(ctx)

	if err := lockHome(ctx, tx, homeID, true); err != nil {
		serverError(w, err)
		return
	}

	var role, name string
	err = tx.QueryRow(ctx,
		`SELECT m.role, u.name FROM home_members m JOIN users u ON u.id = m.user_id
		 WHERE m.home_id = $1 AND m.user_id::text = $2`, homeID, userID).Scan(&role, &name)
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, http.StatusNotFound, "bu kişi evde değil")
		return
	}
	if err != nil {
		serverError(w, err)
		return
	}

	// Borcu ya da alacağı olan çıkarsa kalanların hesabı tutmaz.
	balances, err := homeBalances(ctx, tx, homeID)
	if err != nil {
		serverError(w, err)
		return
	}
	for _, b := range balances {
		if b.UserID != userID || b.Kurus == 0 {
			continue
		}
		what := "borcu"
		if b.Kurus > 0 {
			what = "alacağı"
		}
		msg := fmt.Sprintf("%s hesaplaşmadan çıkarılamaz: %s %s var", name, formatTL(b.Kurus), what)
		if self {
			msg = fmt.Sprintf("%s %s var, ayrılmadan önce hesaplaşmalısın", formatTL(b.Kurus), what)
		}
		writeError(w, http.StatusConflict, msg)
		return
	}

	steps := []string{
		// Kimsenin göremeyeceği "sadece ben" fişleri silinir.
		`DELETE FROM receipts WHERE home_id = $1 AND created_by::text = $2 AND is_private`,
		// Sadece onun ödediği düzenli ödemeler silinir, diğerlerinden çıkarılır.
		`DELETE FROM bills WHERE home_id = $1 AND participants = ARRAY[$2::uuid]`,
		`UPDATE bills SET participants = array_remove(participants, $2::uuid)
		 WHERE home_id = $1 AND $2::uuid = ANY(participants)`,
		// Sadece onun görebildiği notlar silinir. Liste boşalırsa not
		// herkese açılırdı, bu yüzden silmek şart.
		`DELETE FROM notes WHERE home_id = $1 AND visible_to = ARRAY[$2::uuid]`,
		`UPDATE notes SET visible_to = array_remove(visible_to, $2::uuid)
		 WHERE home_id = $1 AND $2::uuid = ANY(visible_to)`,
		// Ev işlerinin sırasından çıkarılır. Sırada tek oysa iş silinir.
		`DELETE FROM chores WHERE home_id = $1 AND rotation = ARRAY[$2::uuid]`,
		`UPDATE chores SET rotation = array_remove(rotation, $2::uuid)
		 WHERE home_id = $1 AND $2::uuid = ANY(rotation)`,
		`DELETE FROM home_members WHERE home_id = $1 AND user_id::text = $2`,
	}
	for _, step := range steps {
		if _, err := tx.Exec(ctx, step, homeID, userID); err != nil {
			serverError(w, err)
			return
		}
	}

	// Ev sahibi ayrıldıysa en eski üye ev sahibi olur. Kimse kalmadıysa ev silinir.
	result := "ayrıldı"
	if role == "owner" {
		tag, err := tx.Exec(ctx,
			`UPDATE home_members SET role = 'owner'
			 WHERE home_id = $1 AND user_id = (
			     SELECT user_id FROM home_members WHERE home_id = $1
			     ORDER BY joined_at, user_id LIMIT 1)`, homeID)
		if err != nil {
			serverError(w, err)
			return
		}
		if tag.RowsAffected() == 0 {
			if _, err := tx.Exec(ctx, `DELETE FROM homes WHERE id = $1`, homeID); err != nil {
				serverError(w, err)
				return
			}
			result = "ev silindi"
		}
	}

	if err := tx.Commit(ctx); err != nil {
		serverError(w, err)
		return
	}
	switch {
	case result == "ev silindi": // Akış da evle birlikte silindi.
	case self:
		s.logActivity(r, homeID, "member", "evden ayrıldı")
	default:
		s.logActivity(r, homeID, "member", "evden çıkardı: "+name)
	}
	hub.notify(homeID)
	writeJSON(w, http.StatusOK, map[string]string{"result": result})
}

// POST /homes/{id}/invite-code (sadece ev sahibi)
// Eski kod geçersiz olur. Çıkarılan biri eski kodla geri giremez.
func (s *Server) renewInviteCode(w http.ResponseWriter, r *http.Request) {
	owner, err := s.isOwner(r.Context(), r.PathValue("id"), currentUser(r).ID)
	if err != nil {
		serverError(w, err)
		return
	}
	if !owner {
		writeError(w, http.StatusForbidden, "davet kodunu sadece ev sahibi yenileyebilir")
		return
	}
	code := rand.Text()[:8]
	_, err = s.db.Exec(r.Context(),
		`UPDATE homes SET invite_code = $2 WHERE id = $1`, r.PathValue("id"), code)
	if err != nil {
		serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"invite_code": code})
}
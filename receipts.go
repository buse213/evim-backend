package main

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
)

const maxPhotoSize = 5 << 20 // 5 MB

type Receipt struct {
	ID             string  `json:"id"`
	Product        string  `json:"product"`
	Store          string  `json:"store"`
	AmountKurus    *int64  `json:"amount_kurus"`
	PurchaseDate   string  `json:"purchase_date"`
	WarrantyMonths int     `json:"warranty_months"`
	WarrantyEnd    *string `json:"warranty_end"`
	IsPrivate      bool    `json:"is_private"`
	AddedBy        string  `json:"added_by"`
	IsMine         bool    `json:"is_mine"`
	HasPhoto       bool    `json:"has_photo"`
}

// GET /homes/{id}/receipts
func (s *Server) listReceipts(w http.ResponseWriter, r *http.Request) {
	// Özel fişleri yalnızca ekleyen görür. Garantisi önce bitecek olan üstte.
	rows, err := s.db.Query(r.Context(),
		`SELECT r.id, r.product, r.store, r.amount_kurus, r.purchase_date::text,
		     r.warranty_months,
		     CASE WHEN r.warranty_months > 0
		         THEN (r.purchase_date + make_interval(months => r.warranty_months))::date::text
		     END AS warranty_end,
		     r.is_private, u.name, r.created_by = $2,
		     EXISTS (SELECT 1 FROM receipt_photos p WHERE p.receipt_id = r.id)
		 FROM receipts r JOIN users u ON u.id = r.created_by
		 WHERE r.home_id = $1 AND (NOT r.is_private OR r.created_by = $2)
		 ORDER BY warranty_end NULLS LAST, r.created_at`,
		r.PathValue("id"), currentUser(r).ID)
	if err != nil {
		serverError(w, err)
		return
	}
	receipts, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Receipt])
	if err != nil {
		serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, receipts)
}

type receiptInput struct {
	Product        string `json:"product"`
	Store          string `json:"store"`
	AmountKurus    *int64 `json:"amount_kurus"`
	PurchaseDate   string `json:"purchase_date"`
	WarrantyMonths int    `json:"warranty_months"`
	IsPrivate      bool   `json:"is_private"`
	date           time.Time
}

// Gelen fişi okur ve denetler. Sorun varsa cevabı kendisi yazar.
func readReceipt(w http.ResponseWriter, r *http.Request) (receiptInput, bool) {
	var in receiptInput
	if !readJSON(w, r, &in) {
		return in, false
	}

	in.Product = strings.TrimSpace(in.Product)
	in.Store = strings.TrimSpace(in.Store)
	date, dateErr := time.Parse("2006-01-02", in.PurchaseDate)
	in.date = date
	problem := ""
	switch {
	case in.Product == "" || utf8.RuneCountInString(in.Product) > 100:
		problem = "ürün adı 1 ile 100 karakter arasında olmalı"
	case utf8.RuneCountInString(in.Store) > 100:
		problem = "mağaza adı çok uzun"
	case dateErr != nil || date.Year() < 2000:
		problem = "geçerli bir tarih gir"
	case date.After(time.Now().AddDate(0, 0, 1)): // Saat farkı için 1 gün pay.
		problem = "alış tarihi gelecekte olamaz"
	case in.AmountKurus != nil && *in.AmountKurus < 0:
		problem = "tutar eksi olamaz"
	case in.WarrantyMonths < 0 || in.WarrantyMonths > 120:
		problem = "garanti süresi 0 ile 120 ay arasında olmalı"
	}
	if problem != "" {
		writeError(w, http.StatusBadRequest, problem)
		return in, false
	}
	return in, true
}

// POST /homes/{id}/receipts
func (s *Server) addReceipt(w http.ResponseWriter, r *http.Request) {
	in, ok := readReceipt(w, r)
	if !ok {
		return
	}
	var id string
	err := s.db.QueryRow(r.Context(),
		`INSERT INTO receipts
		     (home_id, created_by, product, store, amount_kurus, purchase_date, warranty_months, is_private)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8) RETURNING id`,
		r.PathValue("id"), currentUser(r).ID, in.Product, in.Store, in.AmountKurus,
		in.date, in.WarrantyMonths, in.IsPrivate).Scan(&id)
	if err != nil {
		serverError(w, err)
		return
	}
	// "Sadece ben" fişleri akışa düşmez, başkaları görmesin.
	if !in.IsPrivate {
		s.logActivity(r, r.PathValue("id"), "receipt", "fiş ekledi: "+in.Product)
	}
	writeJSON(w, http.StatusCreated, map[string]string{"id": id})
}

// PUT /homes/{id}/receipts/{receiptID} (sadece ekleyen değiştirebilir)
func (s *Server) updateReceipt(w http.ResponseWriter, r *http.Request) {
	in, ok := readReceipt(w, r)
	if !ok {
		return
	}
	tag, err := s.db.Exec(r.Context(),
		`UPDATE receipts SET product = $4, store = $5, amount_kurus = $6,
		     purchase_date = $7, warranty_months = $8, is_private = $9
		 WHERE home_id = $1 AND id::text = $2 AND created_by = $3`,
		r.PathValue("id"), r.PathValue("receiptID"), currentUser(r).ID,
		in.Product, in.Store, in.AmountKurus, in.date, in.WarrantyMonths, in.IsPrivate)
	if err != nil {
		serverError(w, err)
		return
	}
	if tag.RowsAffected() == 0 {
		writeError(w, http.StatusNotFound, "fiş bulunamadı")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"id": r.PathValue("receiptID")})
}

// DELETE /homes/{id}/receipts/{receiptID} (sadece ekleyen silebilir)
func (s *Server) deleteReceipt(w http.ResponseWriter, r *http.Request) {
	tag, err := s.db.Exec(r.Context(),
		`DELETE FROM receipts WHERE home_id = $1 AND id::text = $2 AND created_by = $3`,
		r.PathValue("id"), r.PathValue("receiptID"), currentUser(r).ID)
	if err != nil {
		serverError(w, err)
		return
	}
	if tag.RowsAffected() == 0 {
		writeError(w, http.StatusNotFound, "fiş bulunamadı")
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"deleted": true})
}

// PUT /homes/{id}/receipts/{receiptID}/photo (gövde: JPEG ya da PNG)
func (s *Server) putPhoto(w http.ResponseWriter, r *http.Request) {
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxPhotoSize))
	var tooBig *http.MaxBytesError
	if errors.As(err, &tooBig) {
		writeError(w, http.StatusRequestEntityTooLarge, "fotoğraf en fazla 5 MB olabilir")
		return
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, "fotoğraf okunamadı")
		return
	}

	// Gönderenin söylediğine değil, dosyanın içeriğine bakılır.
	contentType := http.DetectContentType(data)
	if contentType != "image/jpeg" && contentType != "image/png" {
		writeError(w, http.StatusUnsupportedMediaType, "sadece JPEG ve PNG yüklenebilir")
		return
	}

	tag, err := s.db.Exec(r.Context(),
		`INSERT INTO receipt_photos (receipt_id, content_type, data)
		 SELECT id, $4, $5 FROM receipts
		 WHERE home_id = $1 AND id::text = $2 AND created_by = $3
		 ON CONFLICT (receipt_id) DO UPDATE
		 SET content_type = EXCLUDED.content_type, data = EXCLUDED.data`,
		r.PathValue("id"), r.PathValue("receiptID"), currentUser(r).ID, contentType, data)
	if err != nil {
		serverError(w, err)
		return
	}
	if tag.RowsAffected() == 0 {
		writeError(w, http.StatusNotFound, "fiş bulunamadı")
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"saved": true})
}

// GET /homes/{id}/receipts/{receiptID}/photo
func (s *Server) getPhoto(w http.ResponseWriter, r *http.Request) {
	var contentType string
	var data []byte
	err := s.db.QueryRow(r.Context(),
		`SELECT p.content_type, p.data
		 FROM receipt_photos p JOIN receipts r ON r.id = p.receipt_id
		 WHERE r.home_id = $1 AND r.id::text = $2 AND (NOT r.is_private OR r.created_by = $3)`,
		r.PathValue("id"), r.PathValue("receiptID"), currentUser(r).ID).
		Scan(&contentType, &data)
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, http.StatusNotFound, "fotoğraf bulunamadı")
		return
	}
	if err != nil {
		serverError(w, err)
		return
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private, no-store")
	w.Write(data)
}
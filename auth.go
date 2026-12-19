package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"net/mail"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/crypto/bcrypt"
)

type Server struct {
	db *pgxpool.Pool
}

type User struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Email string `json:"email"`
}

type ctxKey struct{}

// E-posta kayıtlı değilken de aynı süre harcansın diye kullanılan sahte hash.
var dummyHash, _ = bcrypt.GenerateFromPassword([]byte("sahte-sifre"), bcrypt.DefaultCost)

// POST /auth/register
func (s *Server) register(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name     string `json:"name"`
		Email    string `json:"email"`
		Password string `json:"password"`
	}
	if !readJSON(w, r, &in) {
		return
	}

	in.Name = strings.TrimSpace(in.Name)
	in.Email = strings.ToLower(strings.TrimSpace(in.Email))
	addr, err := mail.ParseAddress(in.Email)
	if in.Name == "" || err != nil || addr.Address != in.Email {
		writeError(w, http.StatusBadRequest, "geçerli bir ad ve e-posta gir")
		return
	}
	// bcrypt en fazla 72 bayt kabul eder.
	if len(in.Password) < 8 || len(in.Password) > 72 {
		writeError(w, http.StatusBadRequest, "şifre 8 ile 72 karakter arasında olmalı")
		return
	}

	hash, err := bcrypt.GenerateFromPassword([]byte(in.Password), bcrypt.DefaultCost)
	if err != nil {
		serverError(w, err)
		return
	}

	user := User{Name: in.Name, Email: in.Email}
	err = s.db.QueryRow(r.Context(),
		`INSERT INTO users (name, email, password_hash) VALUES ($1, $2, $3) RETURNING id`,
		in.Name, in.Email, string(hash)).Scan(&user.ID)

	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" { // UNIQUE ihlali
		writeError(w, http.StatusConflict, "bu e-posta zaten kayıtlı")
		return
	}
	if err != nil {
		serverError(w, err)
		return
	}
	s.startSession(w, r, http.StatusCreated, user)
}

// POST /auth/login
func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Email    string `json:"email"`
		Password string `json:"password"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	in.Email = strings.ToLower(strings.TrimSpace(in.Email))
	if len(in.Email) > 254 { // Bir e-posta bundan uzun olamaz.
		writeError(w, http.StatusUnauthorized, "e-posta veya şifre hatalı")
		return
	}

	// Aynı hesaba 15 dakikada en fazla 5 hatalı deneme.
	attempts := "login:email:" + in.Email
	if !allow(w, attempts, 5, 15*time.Minute) {
		return
	}

	var user User
	hash := string(dummyHash)
	err := s.db.QueryRow(r.Context(),
		`SELECT id, name, email, password_hash FROM users WHERE email = $1`,
		in.Email).Scan(&user.ID, &user.Name, &user.Email, &hash)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		serverError(w, err)
		return
	}

	wrongPassword := bcrypt.CompareHashAndPassword([]byte(hash), []byte(in.Password)) != nil
	if err != nil || wrongPassword {
		writeError(w, http.StatusUnauthorized, "e-posta veya şifre hatalı")
		return
	}
	limiter.reset(attempts)
	s.startSession(w, r, http.StatusOK, user)
}

// GET /me
func (s *Server) me(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, currentUser(r))
}

// Rastgele bir token üretir; veritabanına yalnızca özetini kaydeder.
func (s *Server) startSession(w http.ResponseWriter, r *http.Request, status int, user User) {
	token := rand.Text()
	hash := sha256.Sum256([]byte(token))
	_, err := s.db.Exec(r.Context(),
		`INSERT INTO sessions (token_hash, user_id, expires_at) VALUES ($1, $2, $3)`,
		hash[:], user.ID, time.Now().Add(30*24*time.Hour))
	if err != nil {
		serverError(w, err)
		return
	}
	writeJSON(w, status, map[string]any{"token": token, "user": user})
}

// Giriş yapılmadan erişilmemesi gereken adresleri korur.
func (s *Server) requireAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok {
			writeError(w, http.StatusUnauthorized, "giriş yapmalısın")
			return
		}

		var user User
		hash := sha256.Sum256([]byte(token))
		err := s.db.QueryRow(r.Context(),
			`SELECT u.id, u.name, u.email
			 FROM sessions s JOIN users u ON u.id = s.user_id
			 WHERE s.token_hash = $1 AND s.expires_at > now()`, hash[:]).
			Scan(&user.ID, &user.Name, &user.Email)
		if errors.Is(err, pgx.ErrNoRows) {
			writeError(w, http.StatusUnauthorized, "oturum geçersiz")
			return
		}
		if err != nil {
			serverError(w, err)
			return
		}
		next(w, r.WithContext(context.WithValue(r.Context(), ctxKey{}, user)))
	}
}

func currentUser(r *http.Request) User {
	return r.Context().Value(ctxKey{}).(User)
}

func readJSON(w http.ResponseWriter, r *http.Request, dst any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // en fazla 1 MB
	if err := json.NewDecoder(r.Body).Decode(dst); err != nil {
		writeError(w, http.StatusBadRequest, "geçersiz JSON")
		return false
	}
	return true
}

func writeJSON(w http.ResponseWriter, status int, data any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(data)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

// Ayrıntı terminale yazılır, kullanıcıya gösterilmez.
func serverError(w http.ResponseWriter, err error) {
	log.Println("HATA:", err)
	writeError(w, http.StatusInternalServerError, "sunucu hatası")
}
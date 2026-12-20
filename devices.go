package main

import (
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
)

const (
	pairingTime = 10 * time.Minute
	maxDevices  = 256
)

// Eşleştirme kodları kısa ömürlüdür, bellekte tutmak yeterli.
var pairing = struct {
	sync.Mutex
	codes map[string]pairingCode
}{codes: map[string]pairingCode{}}

type pairingCode struct {
	homeID  string
	expires time.Time
}

type Device struct {
	MAC       string `json:"mac"`
	IP        string `json:"ip"`
	Hostname  string `json:"hostname"`
	Vendor    string `json:"vendor"`
	Kind      string `json:"kind"`
	RandomMAC bool   `json:"random_mac"`
	Label     string `json:"label"`
	Known     bool   `json:"known"`
	Online    bool   `json:"online"`
}

// POST /homes/{id}/scanner/code (sadece ev sahibi)
// Bilgisayardaki tarayıcıyı eve bağlamak için tek kullanımlık kod üretir.
func (s *Server) createPairingCode(w http.ResponseWriter, r *http.Request) {
	var isOwner bool
	err := s.db.QueryRow(r.Context(),
		`SELECT EXISTS (SELECT 1 FROM home_members
		     WHERE home_id = $1 AND user_id = $2 AND role = 'owner')`,
		r.PathValue("id"), currentUser(r).ID).Scan(&isOwner)
	if err != nil {
		serverError(w, err)
		return
	}
	if !isOwner {
		writeError(w, http.StatusForbidden, "tarayıcıyı sadece ev sahibi bağlayabilir")
		return
	}

	code := rand.Text()[:8]
	now := time.Now()
	pairing.Lock()
	for old, p := range pairing.codes { // Evin eski kodu ve süresi dolanlar silinir.
		if p.homeID == r.PathValue("id") || now.After(p.expires) {
			delete(pairing.codes, old)
		}
	}
	pairing.codes[code] = pairingCode{homeID: r.PathValue("id"), expires: now.Add(pairingTime)}
	pairing.Unlock()
	writeJSON(w, http.StatusCreated, map[string]string{"code": code})
}

// POST /scanner/pair (kodu verir, kalıcı anahtar alır)
func (s *Server) pairScanner(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Code string `json:"code"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	code := strings.ToUpper(strings.TrimSpace(in.Code))
	pairing.Lock()
	p, ok := pairing.codes[code]
	delete(pairing.codes, code) // Kod bir kez kullanılır.
	pairing.Unlock()
	if !ok || time.Now().After(p.expires) {
		writeError(w, http.StatusNotFound, "kod geçersiz ya da süresi dolmuş")
		return
	}

	// Bu anahtar sadece bu eve cihaz listesi göndermeye yarar.
	token := rand.Text()
	hash := sha256.Sum256([]byte(token))
	_, err := s.db.Exec(r.Context(),
		`INSERT INTO scanners (home_id, token_hash) VALUES ($1, $2)
		 ON CONFLICT (home_id) DO UPDATE SET token_hash = EXCLUDED.token_hash`,
		p.homeID, hash[:])
	if err != nil {
		serverError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]string{"token": token})
}

// POST /scanner/report (tarayıcı, bulduğu cihazları gönderir)
func (s *Server) reportDevices(w http.ResponseWriter, r *http.Request) {
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok {
		writeError(w, http.StatusUnauthorized, "tarayıcı anahtarı gerekli")
		return
	}
	hash := sha256.Sum256([]byte(token))
	var homeID string
	err := s.db.QueryRow(r.Context(),
		`SELECT home_id FROM scanners WHERE token_hash = $1`, hash[:]).Scan(&homeID)
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, http.StatusUnauthorized, "tarayıcı anahtarı geçersiz")
		return
	}
	if err != nil {
		serverError(w, err)
		return
	}

	var in struct {
		Devices []Device `json:"devices"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	if len(in.Devices) > maxDevices {
		writeError(w, http.StatusBadRequest, "çok fazla cihaz")
		return
	}
	for i := range in.Devices {
		d := &in.Devices[i]
		mac, macErr := net.ParseMAC(d.MAC)
		_, ipErr := netip.ParseAddr(d.IP)
		if macErr != nil || ipErr != nil {
			writeError(w, http.StatusBadRequest, "geçersiz cihaz adresi")
			return
		}
		d.MAC = mac.String()
		d.Hostname, d.Vendor, d.Kind = limit(d.Hostname), limit(d.Vendor), limit(d.Kind)
	}

	tx, err := s.db.Begin(r.Context())
	if err != nil {
		serverError(w, err)
		return
	}
	defer tx.Rollback(r.Context())
	for _, d := range in.Devices {
		_, err = tx.Exec(r.Context(),
			`INSERT INTO devices (home_id, mac, ip, hostname, vendor, kind, random_mac, last_seen)
			 VALUES ($1, $2, $3, $4, $5, $6, $7, now())
			 ON CONFLICT (home_id, mac) DO UPDATE SET ip = EXCLUDED.ip,
			     hostname = EXCLUDED.hostname, vendor = EXCLUDED.vendor,
			     kind = EXCLUDED.kind, last_seen = EXCLUDED.last_seen`,
			homeID, d.MAC, d.IP, d.Hostname, d.Vendor, d.Kind, d.RandomMAC)
		if err != nil {
			serverError(w, err)
			return
		}
	}
	_, err = tx.Exec(r.Context(),
		`UPDATE scanners SET last_report = now() WHERE home_id = $1`, homeID)
	if err != nil {
		serverError(w, err)
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		serverError(w, err)
		return
	}
	hub.notify(homeID)
	writeJSON(w, http.StatusOK, map[string]int{"saved": len(in.Devices)})
}

// Ağdan gelen yazılara güvenilmez: bozuksa düzeltilir, uzunsa kesilir.
func limit(text string) string {
	text = strings.ReplaceAll(strings.ToValidUTF8(text, ""), "\x00", "")
	if letters := []rune(text); len(letters) > 100 {
		return string(letters[:100])
	}
	return text
}

// GET /homes/{id}/devices
func (s *Server) listDevices(w http.ResponseWriter, r *http.Request) {
	var lastReport *time.Time // Hiç tarama yapılmadıysa boş.
	err := s.db.QueryRow(r.Context(),
		`SELECT last_report FROM scanners WHERE home_id = $1`, r.PathValue("id")).Scan(&lastReport)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		serverError(w, err)
		return
	}
	paired := err == nil

	// Bağlı: son taramada görülmüş ve tarama son 15 dakika içinde yapılmış.
	rows, err := s.db.Query(r.Context(),
		`SELECT d.mac, d.ip, d.hostname, d.vendor, d.kind, d.random_mac, d.label, d.known,
		     d.last_seen >= s.last_report AND s.last_report > now() - interval '15 minutes' AS online
		 FROM devices d JOIN scanners s ON s.home_id = d.home_id
		 WHERE d.home_id = $1
		 ORDER BY d.known, online DESC, lower(d.label), d.mac`, r.PathValue("id"))
	if err != nil {
		serverError(w, err)
		return
	}
	devices, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Device])
	if err != nil {
		serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"paired":      paired,
		"last_report": lastReport,
		"devices":     devices,
	})
}

// PATCH /homes/{id}/devices/{mac} (isim ver ve tanıdık olarak işaretle)
func (s *Server) nameDevice(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Label string `json:"label"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	in.Label = strings.TrimSpace(in.Label)
	if in.Label == "" || utf8.RuneCountInString(in.Label) > 50 {
		writeError(w, http.StatusBadRequest, "isim 1 ile 50 karakter arasında olmalı")
		return
	}
	tag, err := s.db.Exec(r.Context(),
		`UPDATE devices SET label = $1, known = true WHERE home_id = $2 AND mac = $3`,
		in.Label, r.PathValue("id"), r.PathValue("mac"))
	s.deviceResult(w, tag.RowsAffected(), err)
}

// DELETE /homes/{id}/devices/{mac} (listeden sil; ağdaysa yeniden görünür)
func (s *Server) forgetDevice(w http.ResponseWriter, r *http.Request) {
	tag, err := s.db.Exec(r.Context(),
		`DELETE FROM devices WHERE home_id = $1 AND mac = $2`,
		r.PathValue("id"), r.PathValue("mac"))
	s.deviceResult(w, tag.RowsAffected(), err)
}

func (s *Server) deviceResult(w http.ResponseWriter, changed int64, err error) {
	switch {
	case err != nil:
		serverError(w, err)
	case changed == 0:
		writeError(w, http.StatusNotFound, "cihaz bulunamadı")
	default:
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	}
}
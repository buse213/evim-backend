package main

// Bu testler sunucuyu gerçek bir veritabanıyla uçtan uca dener.
// Geliştirme verine dokunmamak için ayrı bir "evim_test" veritabanı
// kullanılır ve her çalıştırmada sıfırlanır.
// Docker'daki veritabanı kapalıysa bu testler atlanır.

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/crypto/bcrypt"
)

const testPassword = "deneme1234"

var (
	testDB     *pgxpool.Pool
	testServer *httptest.Server
	testHash   string
)

func TestMain(m *testing.M) {
	if err := setupTestDB(); err != nil {
		fmt.Println("UYARI: veritabanı testleri atlanacak:", err)
		fmt.Println("Çalıştırmak için önce: docker compose up -d")
	}
	code := m.Run()
	if testServer != nil {
		testServer.Close()
		testDB.Close()
	}
	os.Exit(code)
}

func envOr(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}

func setupTestDB() error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// Test veritabanı yoksa oluşturulur.
	admin, err := pgx.Connect(ctx, envOr("TEST_ADMIN_DATABASE_URL", "postgres://evim:evim_dev@127.0.0.1:5433/evim"))
	if err != nil {
		return err
	}
	var exists bool
	err = admin.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_database WHERE datname = 'evim_test')`).Scan(&exists)
	if err == nil && !exists {
		_, err = admin.Exec(ctx, `CREATE DATABASE evim_test`)
	}
	admin.Close(ctx)
	if err != nil {
		return err
	}

	pool, err := pgxpool.New(ctx, envOr("TEST_DATABASE_URL", "postgres://evim:evim_dev@127.0.0.1:5433/evim_test"))
	if err != nil {
		return err
	}
	// Güvenlik: adı "_test" ile bitmeyen bir veritabanı asla silinmez.
	var name string
	if err := pool.QueryRow(ctx, `SELECT current_database()`).Scan(&name); err != nil {
		pool.Close()
		return err
	}
	if !strings.HasSuffix(name, "_test") {
		pool.Close()
		return fmt.Errorf("%q bir test veritabanı değil, silinmedi", name)
	}
	if _, err := pool.Exec(ctx, `DROP SCHEMA public CASCADE; CREATE SCHEMA public;`); err != nil {
		pool.Close()
		return err
	}
	if _, err := pool.Exec(ctx, schema); err != nil {
		pool.Close()
		return err
	}

	hash, err := bcrypt.GenerateFromPassword([]byte(testPassword), bcrypt.MinCost)
	if err != nil {
		pool.Close()
		return err
	}
	testHash = string(hash)
	testDB = pool
	testServer = httptest.NewServer((&Server{db: pool}).routes())
	return nil
}

// Testteki bir kullanıcı. Kayıt adresi saatte 10 kayıtla sınırlı olduğu için
// kullanıcılar doğrudan veritabanına eklenir.
type user struct {
	t     *testing.T
	id    string
	name  string
	email string
	token string
}

func newUser(t *testing.T, name string) *user {
	t.Helper()
	if testServer == nil {
		t.Skip("veritabanı yok")
	}
	u := &user{t: t, name: name, token: rand.Text()}
	u.email = strings.ToLower(name+"-"+rand.Text()[:8]) + "@test.com"
	ctx := context.Background()
	err := testDB.QueryRow(ctx,
		`INSERT INTO users (name, email, password_hash) VALUES ($1, $2, $3) RETURNING id`,
		name, u.email, testHash).Scan(&u.id)
	if err != nil {
		t.Fatal(err)
	}
	u.addSession(u.token)
	return u
}

func (u *user) addSession(token string) {
	hash := sha256.Sum256([]byte(token))
	_, err := testDB.Exec(context.Background(),
		`INSERT INTO sessions (token_hash, user_id, expires_at) VALUES ($1, $2, now() + interval '1 day')`,
		hash[:], u.id)
	if err != nil {
		u.t.Fatal(err)
	}
}

// İsteği gönderir, durum kodunu ve cevabı döner.
func (u *user) call(method, path string, body any) (int, []byte) {
	u.t.Helper()
	var reader io.Reader
	if body != nil {
		data, _ := json.Marshal(body)
		reader = bytes.NewReader(data)
	}
	req, _ := http.NewRequest(method, testServer.URL+path, reader)
	req.Header.Set("Authorization", "Bearer "+u.token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		u.t.Fatal(err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, data
}

// İsteği gönderir. Durum kodu beklenen değilse test durur.
// out verilirse cevap ona okunur.
func (u *user) must(method, path string, body any, want int, out ...any) {
	u.t.Helper()
	status, data := u.call(method, path, body)
	if status != want {
		u.t.Fatalf("%s %s (%s): %d bekleniyordu, %d geldi: %s", method, path, u.name, want, status, data)
	}
	if len(out) > 0 {
		if err := json.Unmarshal(data, out[0]); err != nil {
			u.t.Fatalf("%s %s cevabı okunamadı: %v: %s", method, path, err, data)
		}
	}
}

// Hata cevabındaki mesaj, beklenen ifadeyi içermeli.
func (u *user) fails(method, path string, body any, want int, text string) {
	u.t.Helper()
	status, data := u.call(method, path, body)
	if status != want || !strings.Contains(string(data), text) {
		u.t.Fatalf("%s %s (%s): %d ve %q bekleniyordu, %d geldi: %s",
			method, path, u.name, want, text, status, data)
	}
}

// Sahibi evi kurar, diğerleri davet koduyla katılır.
func newHome(owner *user, members ...*user) string {
	owner.t.Helper()
	var home Home
	owner.must("POST", "/homes", map[string]string{"name": "Test evi"}, http.StatusCreated, &home)
	for _, m := range members {
		m.must("POST", "/homes/join", map[string]string{"invite_code": home.InviteCode}, http.StatusOK)
	}
	return home.ID
}

func balances(u *user, home string) map[string]int64 {
	u.t.Helper()
	var out struct {
		Balances []Balance `json:"balances"`
	}
	u.must("GET", "/homes/"+home+"/balances", nil, http.StatusOK, &out)
	result := map[string]int64{}
	for _, b := range out.Balances {
		result[b.Name] = b.Kurus
	}
	return result
}

func expense(title string, amount int64, paidBy *user, people ...*user) map[string]any {
	ids := []string{}
	for _, p := range people {
		ids = append(ids, p.id)
	}
	return map[string]any{
		"title": title, "category": "market", "amount_kurus": amount,
		"spent_on": time.Now().Format("2006-01-02"), "paid_by": paidBy.id, "participants": ids,
	}
}

func idOf(t *testing.T, data map[string]string) string {
	t.Helper()
	if data["id"] == "" {
		t.Fatal("cevapta id yok")
	}
	return data["id"]
}

func TestHomeAccess(t *testing.T) {
	buse, ayse, yabanci := newUser(t, "Buse"), newUser(t, "Ayşe"), newUser(t, "Yabancı")
	home := newHome(buse, ayse)

	// Üye olmayan, evin var olduğunu bile öğrenemez.
	yabanci.fails("GET", "/homes/"+home+"/items", nil, http.StatusNotFound, "ev bulunamadı")
	yabanci.fails("GET", "/homes/"+home+"/members", nil, http.StatusNotFound, "ev bulunamadı")
	ayse.fails("POST", "/homes/join", map[string]string{"invite_code": "YANLIS99"}, http.StatusNotFound, "geçersiz")

	var members []Member
	ayse.must("GET", "/homes/"+home+"/members", nil, http.StatusOK, &members)
	if len(members) != 2 || members[0].Role != "owner" || !members[1].IsMe {
		t.Fatalf("üyeler yanlış: %+v", members)
	}

	// Giriş yapmadan hiçbir şey yapılamaz.
	anon := &user{t: t, name: "anonim", token: "yok"}
	anon.fails("GET", "/homes", nil, http.StatusUnauthorized, "oturum geçersiz")
}

func TestExpensesAndBalances(t *testing.T) {
	buse, ayse, can := newUser(t, "Buse"), newUser(t, "Ayşe"), newUser(t, "Can")
	home := newHome(buse, ayse, can)
	path := "/homes/" + home + "/expenses"

	var created map[string]string
	buse.must("POST", path, expense("Market", 10000, buse, buse, ayse, can), http.StatusCreated, &created)
	id := idOf(t, created)

	// 100 TL üçe bölünür: 33,34 + 33,33 + 33,33. Artan kuruş birine düşer,
	// kime düştüğü önemli değil. Toplam hep sıfır olmalı.
	got := balances(buse, home)
	if got["Buse"]+got["Ayşe"]+got["Can"] != 0 || got["Buse"] < 6666 || got["Buse"] > 6667 ||
		got["Ayşe"] > -3333 || got["Ayşe"] < -3334 {
		t.Fatalf("borçlar yanlış: %v", got)
	}

	// Sadece ekleyen düzenleyebilir.
	ayse.fails("PUT", path+"/"+id, expense("X", 100, ayse, ayse), http.StatusNotFound, "bulunamadı")
	buse.must("PUT", path+"/"+id, expense("Market", 6000, buse, buse, ayse), http.StatusOK)
	got = balances(buse, home)
	if got["Buse"] != 3000 || got["Ayşe"] != -3000 || got["Can"] != 0 {
		t.Fatalf("düzenlemeden sonra borçlar yanlış: %v", got)
	}

	// Evde olmayan biri seçilemez, boş açıklama olmaz.
	yabanci := newUser(t, "Yabancı")
	buse.fails("POST", path, expense("X", 100, buse, yabanci), http.StatusBadRequest, "bu evde değil")
	buse.fails("POST", path, expense("", 100, buse, buse), http.StatusBadRequest, "açıklama")

	// Ödeştik: borç kapanır. Aynı ödeme ikinci kez işaretlenemez.
	pay := map[string]any{"from": ayse.id, "to": buse.id, "amount_kurus": 3000}
	ayse.must("POST", "/homes/"+home+"/settlements", pay, http.StatusCreated)
	ayse.fails("POST", "/homes/"+home+"/settlements", pay, http.StatusConflict, "borç değişmiş")
	can.fails("POST", "/homes/"+home+"/settlements",
		map[string]any{"from": ayse.id, "to": buse.id, "amount_kurus": 1}, http.StatusForbidden, "kendi ödemeni")
	for name, kurus := range balances(buse, home) {
		if kurus != 0 {
			t.Fatalf("%s için borç kalmamalıydı: %d", name, kurus)
		}
	}

	ayse.fails("DELETE", path+"/"+id, nil, http.StatusNotFound, "bulunamadı")
	buse.must("DELETE", path+"/"+id, nil, http.StatusOK)
}

func TestLeavingHome(t *testing.T) {
	buse, ayse, can := newUser(t, "Buse"), newUser(t, "Ayşe"), newUser(t, "Can")
	home := newHome(buse, ayse, can)
	base := "/homes/" + home

	var created map[string]string
	buse.must("POST", base+"/expenses", expense("Pizza", 9000, buse, buse, ayse, can), http.StatusCreated, &created)
	pizza := idOf(t, created)

	// Borcu olan ayrılamaz, çıkarılamaz. Sadece ev sahibi çıkarabilir.
	can.fails("POST", base+"/leave", nil, http.StatusConflict, "30,00 TL borcu var")
	buse.fails("DELETE", base+"/members/"+can.id, nil, http.StatusConflict, "hesaplaşmadan çıkarılamaz")
	ayse.fails("DELETE", base+"/members/"+can.id, nil, http.StatusForbidden, "sadece ev sahibi")
	buse.fails("DELETE", base+"/members/"+buse.id, nil, http.StatusBadRequest, "evden ayrıl")

	// Can'in gizli fişi silinir, paylaştığı fiş kalır.
	fis := func(name string, private bool) map[string]any {
		return map[string]any{"product": name, "purchase_date": "2026-12-01", "warranty_months": 24, "is_private": private}
	}
	can.must("POST", base+"/receipts", fis("Gizli", true), http.StatusCreated)
	can.must("POST", base+"/receipts", fis("Ortak", false), http.StatusCreated)

	can.must("POST", base+"/settlements", map[string]any{"from": can.id, "to": buse.id, "amount_kurus": 3000}, http.StatusCreated)
	buse.must("DELETE", base+"/members/"+can.id, nil, http.StatusOK)
	can.fails("GET", base+"/items", nil, http.StatusNotFound, "ev bulunamadı")

	var receipts []Receipt
	buse.must("GET", base+"/receipts", nil, http.StatusOK, &receipts)
	var count int
	testDB.QueryRow(context.Background(), `SELECT count(*) FROM receipts WHERE home_id = $1`, home).Scan(&count)
	if len(receipts) != 1 || receipts[0].Product != "Ortak" || count != 1 {
		t.Fatalf("Can'in gizli fişi silinmeliydi: görünen %d, toplam %d", len(receipts), count)
	}

	// Can'in olduğu masraf artık değiştirilemez, yoksa kalanların hesabı bozulur.
	var expenses []Expense
	buse.must("GET", base+"/expenses", nil, http.StatusOK, &expenses)
	if !expenses[0].Locked {
		t.Fatal("ayrılanın olduğu masraf kilitli olmalı")
	}
	buse.fails("DELETE", base+"/expenses/"+pizza, nil, http.StatusConflict, "evden ayrıldı")

	// Ev sahibi ayrılınca sahiplik sıradakine geçer, son kişi ayrılınca ev silinir.
	ayse.must("POST", base+"/settlements", map[string]any{"from": ayse.id, "to": buse.id, "amount_kurus": 3000}, http.StatusCreated)
	buse.must("POST", base+"/leave", nil, http.StatusOK)
	var members []Member
	ayse.must("GET", base+"/members", nil, http.StatusOK, &members)
	if len(members) != 1 || members[0].Role != "owner" {
		t.Fatalf("Ayşe ev sahibi olmalıydı: %+v", members)
	}
	var result map[string]string
	ayse.must("POST", base+"/leave", nil, http.StatusOK, &result)
	if result["result"] != "ev silindi" {
		t.Fatalf("ev silinmeliydi: %v", result)
	}
}

func TestInviteCodeRenewal(t *testing.T) {
	buse, ayse, can := newUser(t, "Buse"), newUser(t, "Ayşe"), newUser(t, "Can")
	var home Home
	buse.must("POST", "/homes", map[string]string{"name": "Ev"}, http.StatusCreated, &home)
	ayse.must("POST", "/homes/join", map[string]string{"invite_code": home.InviteCode}, http.StatusOK)

	ayse.fails("POST", "/homes/"+home.ID+"/invite-code", nil, http.StatusForbidden, "sadece ev sahibi")
	var renewed map[string]string
	buse.must("POST", "/homes/"+home.ID+"/invite-code", nil, http.StatusOK, &renewed)
	can.fails("POST", "/homes/join", map[string]string{"invite_code": home.InviteCode}, http.StatusNotFound, "geçersiz")
	can.must("POST", "/homes/join", map[string]string{"invite_code": renewed["invite_code"]}, http.StatusOK)
}

func TestChoreRotation(t *testing.T) {
	buse, ayse := newUser(t, "Buse"), newUser(t, "Ayşe")
	home := newHome(buse, ayse)
	base := "/homes/" + home + "/chores"

	var created map[string]string
	buse.must("POST", base, map[string]any{
		"title": "Bulaşık", "every_days": 1, "rotation": []string{ayse.id, buse.id},
		"next_due": time.Now().Format("2006-01-02"),
	}, http.StatusCreated, &created)
	done := base + "/" + idOf(t, created) + "/done"

	turn := func() string {
		t.Helper()
		var chores []Chore
		buse.must("GET", base, nil, http.StatusOK, &chores)
		for i, id := range chores[0].RotationIDs {
			if id == chores[0].TurnID {
				return chores[0].Rotation[i]
			}
		}
		t.Fatal("sıra kimsede değil")
		return ""
	}

	// Sıra eve katılma sırasıyla başlar: önce Buse.
	if got := turn(); got != "Buse" {
		t.Fatalf("ilk sıra Buse'de olmalıydı, %s", got)
	}
	buse.must("POST", done, nil, http.StatusOK)
	if got := turn(); got != "Ayşe" {
		t.Fatalf("Buse yapınca sıra Ayşe'ye geçmeliydi, %s", got)
	}
	// Aynı kişi hemen tekrar basarsa sayılmaz, başkası basabilir.
	buse.fails("POST", done, nil, http.StatusConflict, "az önce")
	ayse.must("POST", done, nil, http.StatusOK)
	if got := turn(); got != "Buse" {
		t.Fatalf("Ayşe yapınca sıra Buse'ye dönmeliydi, %s", got)
	}

	// Buse'nin sırasında Ayşe yaparsa sıra Buse'de kalır.
	testDB.Exec(context.Background(), `UPDATE chore_log SET done_at = done_at - interval '1 hour'`)
	ayse.must("POST", done, nil, http.StatusOK)
	if got := turn(); got != "Buse" {
		t.Fatalf("başkası yapınca sıra değişmemeliydi, %s", got)
	}
}

func TestPermissions(t *testing.T) {
	buse, ayse := newUser(t, "Buse"), newUser(t, "Ayşe")
	home := newHome(buse, ayse)
	base := "/homes/" + home

	// Düzenli ödemeyi ekleyen ya da ev sahibi düzenler.
	bill := map[string]any{"title": "İnternet", "category": "fatura", "period_months": 1,
		"next_due": "2027-01-05", "participants": []string{}}
	var created map[string]string
	ayse.must("POST", base+"/bills", bill, http.StatusCreated, &created)
	billPath := base + "/bills/" + idOf(t, created)
	buse.must("PUT", billPath, bill, http.StatusOK)
	buse.must("POST", base+"/bills", bill, http.StatusCreated, &created)
	ayse.fails("PUT", base+"/bills/"+idOf(t, created), bill, http.StatusNotFound, "bulunamadı")

	// Gizli fişi başkası göremez ve düzenleyemez.
	ayse.must("POST", base+"/receipts", map[string]any{"product": "Ütü", "purchase_date": "2026-12-01",
		"warranty_months": 24, "is_private": true}, http.StatusCreated, &created)
	var receipts []Receipt
	buse.must("GET", base+"/receipts", nil, http.StatusOK, &receipts)
	if len(receipts) != 0 {
		t.Fatal("gizli fiş başkasına görünmemeli")
	}
	buse.fails("PUT", base+"/receipts/"+idOf(t, created), map[string]any{"product": "X",
		"purchase_date": "2026-12-01"}, http.StatusNotFound, "bulunamadı")

	// Tarayıcıyı sadece ev sahibi bağlar.
	ayse.fails("POST", base+"/scanner/code", nil, http.StatusForbidden, "sadece ev sahibi")
}

func TestProfile(t *testing.T) {
	buse := newUser(t, "Buse")
	other := &user{t: t, id: buse.id, name: "Buse (diğer telefon)", token: rand.Text()}
	other.addSession(other.token)

	var me User
	buse.must("PATCH", "/me", map[string]string{"name": "  Busecik "}, http.StatusOK, &me)
	if me.Name != "Busecik" {
		t.Fatalf("ad kırpılmalıydı: %q", me.Name)
	}

	// Şifre değişince diğer telefondaki oturum kapanır, bu telefon açık kalır.
	buse.fails("POST", "/me/password", map[string]string{"current": "yanlis123", "new": "yenisifre99"},
		http.StatusForbidden, "şifren yanlış")
	buse.must("POST", "/me/password", map[string]string{"current": testPassword, "new": "yenisifre99"}, http.StatusOK)
	buse.must("GET", "/me", nil, http.StatusOK)
	other.fails("GET", "/me", nil, http.StatusUnauthorized, "oturum geçersiz")

	// Evdeyken hesap silinemez. Silinince adı kalır, e-postası ve oturumu gider.
	home := newHome(buse)
	buse.fails("POST", "/me/delete", map[string]string{"password": "yenisifre99"}, http.StatusConflict, "evlerden ayrıl")
	buse.must("POST", "/homes/"+home+"/leave", nil, http.StatusOK)
	buse.must("POST", "/me/delete", map[string]string{"password": "yenisifre99"}, http.StatusOK)
	buse.fails("GET", "/me", nil, http.StatusUnauthorized, "oturum geçersiz")
	var name, email string
	testDB.QueryRow(context.Background(), `SELECT name, email FROM users WHERE id = $1`, buse.id).Scan(&name, &email)
	if name != "Silinmiş hesap" || strings.Contains(email, "test.com") {
		t.Fatalf("kimlik silinmeliydi: %q %q", name, email)
	}
}

func TestShoppingToExpense(t *testing.T) {
	buse, ayse := newUser(t, "Buse"), newUser(t, "Ayşe")
	home := newHome(buse, ayse)
	base := "/homes/" + home

	var sut, ekmek, peynir Item
	buse.must("POST", base+"/items", map[string]string{"name": "Süt"}, http.StatusCreated, &sut)
	buse.must("POST", base+"/items", map[string]string{"name": "Ekmek"}, http.StatusCreated, &ekmek)
	ayse.must("POST", base+"/items", map[string]string{"name": "Peynir"}, http.StatusCreated, &peynir)

	// Ad düzeltilir, alındı işareti değişmez.
	var renamed Item
	ayse.must("PATCH", base+"/items/"+sut.ID, map[string]string{"name": " Laktozsuz süt "}, http.StatusOK, &renamed)
	if renamed.Name != "Laktozsuz süt" || renamed.Done {
		t.Fatalf("ad düzeltilmeliydi: %+v", renamed)
	}
	ayse.fails("PATCH", base+"/items/"+sut.ID, map[string]string{"name": " "}, http.StatusBadRequest, "ürün adı")

	for _, item := range []Item{sut, ekmek} {
		buse.must("PATCH", base+"/items/"+item.ID, map[string]bool{"done": true}, http.StatusOK)
	}

	// Masraf geçersizse (tutar yok) ürünler listede kalır.
	bad := expense("Market", 0, buse, buse, ayse)
	bad["shopping_items"] = []string{sut.ID, ekmek.ID, peynir.ID}
	buse.fails("POST", base+"/expenses", bad, http.StatusBadRequest, "tutar")

	// Masrafla birlikte sadece alınanlar kalkar, alınmayan peynir kalır.
	good := expense("Market: süt, ekmek", 5000, buse, buse, ayse)
	good["shopping_items"] = []string{sut.ID, ekmek.ID, peynir.ID}
	buse.must("POST", base+"/expenses", good, http.StatusCreated)
	var items []Item
	buse.must("GET", base+"/items", nil, http.StatusOK, &items)
	if len(items) != 1 || items[0].Name != "Peynir" {
		t.Fatalf("sadece peynir kalmalıydı: %+v", items)
	}
	if got := balances(buse, home); got["Ayşe"] != -2500 {
		t.Fatalf("Ayşe 25 TL borçlu olmalıydı: %v", got)
	}

	// Masraf eklemeden kaldırmak.
	ayse.must("PATCH", base+"/items/"+peynir.ID, map[string]bool{"done": true}, http.StatusOK)
	ayse.must("POST", base+"/items/clear-done", nil, http.StatusOK)
	buse.must("GET", base+"/items", nil, http.StatusOK, &items)
	if len(items) != 0 {
		t.Fatalf("liste boşalmalıydı: %+v", items)
	}
}

func TestExpenseMonths(t *testing.T) {
	buse := newUser(t, "Buse")
	home := newHome(buse)
	path := "/homes/" + home + "/expenses"

	add := func(day string, amount int64) {
		e := expense("Market", amount, buse, buse)
		e["spent_on"] = day
		buse.must("POST", path, e, http.StatusCreated)
	}
	add("2026-10-31", 1000)
	add("2026-11-01", 2000)
	add("2026-11-30", 3000)
	add("2026-12-01", 4000)

	var expenses []Expense
	buse.must("GET", path+"?month=2026-11", nil, http.StatusOK, &expenses)
	if len(expenses) != 2 || expenses[0].SpentOn != "2026-11-30" || expenses[1].SpentOn != "2026-11-01" {
		t.Fatalf("sadece kasımın iki masrafı gelmeliydi: %+v", expenses)
	}
	buse.must("GET", path, nil, http.StatusOK, &expenses)
	if len(expenses) != 4 {
		t.Fatalf("ay verilmezse hepsi gelmeli: %d", len(expenses))
	}
	buse.fails("GET", path+"?month=kasim", nil, http.StatusBadRequest, "biçiminde")

	var months []struct {
		Month string `json:"month"`
		Total int64  `json:"total_kurus"`
	}
	buse.must("GET", path+"/months", nil, http.StatusOK, &months)
	if len(months) != 3 || months[0].Month != "2026-12" || months[1].Total != 5000 || months[2].Total != 1000 {
		t.Fatalf("ay toplamları yanlış: %+v", months)
	}
}

func TestActivityFeed(t *testing.T) {
	buse, ayse := newUser(t, "Buse"), newUser(t, "Ayşe")
	home := newHome(buse, ayse)
	base := "/homes/" + home

	var item Item
	buse.must("POST", base+"/items", map[string]string{"name": "Süt"}, http.StatusCreated, &item)
	ayse.must("PATCH", base+"/items/"+item.ID, map[string]bool{"done": true}, http.StatusOK)
	ayse.must("POST", base+"/expenses", expense("Market", 25000, ayse, buse, ayse), http.StatusCreated)
	ayse.must("POST", base+"/receipts", map[string]any{"product": "Gizli ütü", "purchase_date": "2026-12-01",
		"warranty_months": 24, "is_private": true}, http.StatusCreated)
	buse.must("PATCH", "/me", map[string]string{"name": "Busecik"}, http.StatusOK)

	var feed []Activity
	ayse.must("GET", base+"/activity", nil, http.StatusOK, &feed)
	got := []string{}
	for _, a := range feed {
		got = append(got, a.UserName+" "+a.Text)
	}
	want := []string{
		"Ayşe 250,00 TL «Market» masrafı ekledi",
		"Ayşe aldı: Süt",
		"Busecik listeye ekledi: Süt", // Ad değişince eski kayıtta da yeni ad.
		"Ayşe eve katıldı",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("akış yanlış (gizli fiş görünmemeli):\n%s", strings.Join(got, "\n"))
	}

	yabanci := newUser(t, "Yabancı")
	yabanci.fails("GET", base+"/activity", nil, http.StatusNotFound, "ev bulunamadı")
}

func TestNotes(t *testing.T) {
	buse, ayse, yabanci := newUser(t, "Buse"), newUser(t, "Ayşe"), newUser(t, "Yabancı")
	home := newHome(buse, ayse)
	base := "/homes/" + home + "/notes"

	var created map[string]string
	buse.must("POST", base, map[string]string{"title": " Wi-Fi ", "body": "Ev_Agi / gizli-sifre-123"},
		http.StatusCreated, &created)
	note := base + "/" + idOf(t, created)
	buse.fails("POST", base, map[string]string{"title": "Boş", "body": "  "}, http.StatusBadRequest, "not 1 ile")

	// Evdeki herkes düzenler, yabancı göremez.
	ayse.must("PUT", note, map[string]string{"title": "Wi-Fi", "body": "Ev_Agi / yeni-sifre-456"}, http.StatusOK)
	yabanci.fails("GET", base, nil, http.StatusNotFound, "ev bulunamadı")
	yabanci.fails("PUT", note, map[string]string{"title": "x", "body": "x"}, http.StatusNotFound, "ev bulunamadı")

	var notes []Note
	buse.must("GET", base, nil, http.StatusOK, &notes)
	if len(notes) != 1 || notes[0].Title != "Wi-Fi" || notes[0].UpdatedBy != "Ayşe" {
		t.Fatalf("not yanlış: %+v", notes)
	}

	// Şifre akışta görünmemeli.
	var feed []Activity
	buse.must("GET", "/homes/"+home+"/activity", nil, http.StatusOK, &feed)
	for _, a := range feed {
		if strings.Contains(a.Text, "sifre") {
			t.Fatalf("not içeriği akışa düşmemeli: %q", a.Text)
		}
	}

	ayse.must("DELETE", note, nil, http.StatusOK)
	ayse.fails("DELETE", note, nil, http.StatusNotFound, "bulunamadı")
}

func TestPrivateNotes(t *testing.T) {
	buse, ayse, can := newUser(t, "Buse"), newUser(t, "Ayşe"), newUser(t, "Can")
	home := newHome(buse, ayse, can)
	base := "/homes/" + home + "/notes"

	titles := func(u *user) []string {
		u.t.Helper()
		var notes []Note
		u.must("GET", base, nil, http.StatusOK, &notes)
		out := []string{}
		for _, n := range notes {
			out = append(out, n.Title)
		}
		return out
	}

	// Buse sadece Ayşe'yi seçse de kendisi de görür.
	var created map[string]string
	buse.must("POST", base, map[string]any{"title": "Banka", "body": "gizli", "visible_to": []string{ayse.id}},
		http.StatusCreated, &created)
	gizli := base + "/" + idOf(t, created)
	buse.must("POST", base, map[string]any{"title": "Wi-Fi", "body": "herkese"}, http.StatusCreated)
	yabanci := newUser(t, "Yabancı")
	buse.fails("POST", base, map[string]any{"title": "x", "body": "x", "visible_to": []string{yabanci.id}},
		http.StatusBadRequest, "bu evde değil")

	if got := strings.Join(titles(can), ","); got != "Wi-Fi" {
		t.Fatalf("Can gizli notu görmemeli: %s", got)
	}
	if got := strings.Join(titles(ayse), ","); got != "Banka,Wi-Fi" {
		t.Fatalf("Ayşe ikisini de görmeli: %s", got)
	}

	// Göremeyen düzenleyemez ve silemez. Gizli notun başlığı akışa düşmez.
	can.fails("PUT", gizli, map[string]string{"title": "x", "body": "x"}, http.StatusNotFound, "bulunamadı")
	can.fails("DELETE", gizli, nil, http.StatusNotFound, "bulunamadı")
	var feed []Activity
	can.must("GET", "/homes/"+home+"/activity", nil, http.StatusOK, &feed)
	for _, a := range feed {
		if strings.Contains(a.Text, "Banka") {
			t.Fatalf("gizli notun başlığı akışta: %q", a.Text)
		}
	}

	// Görenlerden biri ayrılınca listeden çıkar. Kimse kalmazsa not herkese
	// açılmaz, silinir.
	buse.must("POST", "/homes/"+home+"/leave", nil, http.StatusOK)
	if got := strings.Join(titles(can), ","); got != "Wi-Fi" {
		t.Fatalf("Buse ayrılınca not Can'e açılmamalı: %s", got)
	}
	ayse.must("POST", "/homes/"+home+"/leave", nil, http.StatusOK)
	if got := strings.Join(titles(can), ","); got != "Wi-Fi" {
		t.Fatalf("son gören de ayrılınca not silinmeli, açılmamalı: %s", got)
	}
}

func TestBudgets(t *testing.T) {
	buse, ayse, yabanci := newUser(t, "Buse"), newUser(t, "Ayşe"), newUser(t, "Yabancı")
	home := newHome(buse, ayse)
	path := "/homes/" + home + "/budgets"

	var budgets map[string]int64
	buse.must("GET", path, nil, http.StatusOK, &budgets)
	if len(budgets) != 0 {
		t.Fatalf("başta bütçe olmamalı: %v", budgets)
	}
	buse.must("PUT", path, map[string]int64{"market": 300000, "fatura": 150000}, http.StatusOK)
	buse.fails("PUT", path, map[string]int64{"uzay": 100}, http.StatusBadRequest, "kategori")
	buse.fails("PUT", path, map[string]int64{"market": -5}, http.StatusBadRequest, "tutar")

	// Ortak bütçe: Ayşe de değiştirir. Listede olmayan kalkar.
	ayse.must("PUT", path, map[string]int64{"market": 250000}, http.StatusOK)
	buse.must("GET", path, nil, http.StatusOK, &budgets)
	if len(budgets) != 1 || budgets["market"] != 250000 {
		t.Fatalf("sadece market kalmalıydı: %v", budgets)
	}
	yabanci.fails("GET", path, nil, http.StatusNotFound, "ev bulunamadı")
}
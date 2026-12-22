# evim — backend

Ev arkadaşlarının ortak hayatını tek uygulamada toplayan **evim** uygulamasının sunucusu.
Mobil uygulama: [evim-mobil](https://github.com/buse213/evim-mobil)

## Neler yapıyor?

| Modül | Özellikler |
|---|---|
| 🏠 Evler | Davet koduyla katılma, kodu yenileme, üye çıkarma, evden ayrılma |
| 🛒 Alışveriş listesi | Canlı ortak liste, alınanları tek seferde masrafa ekleme |
| 💸 Masraflar | Eşit bölüşüm, kim kime ne kadar borçlu, ödeşme, aylık bütçe |
| 🔁 Düzenli ödemeler | Kira, fatura gibi aylık/yıllık ödemeler, ödeyince masrafa dönüşür |
| 🧹 Ev işleri | Sıra kendiliğinden döner: en uzun süredir yapmamış kişiye geçer |
| 🧊 Dolap | Barkodla ekleme, son kullanma tarihi takibi |
| 🧾 Fişler | Fotoğraf, garanti bitiş tarihi, "sadece ben" gizli fişler |
| 📌 Ev panosu | Wi-Fi şifresi gibi ortak notlar, not başına kimlerin göreceği seçilir |
| 📡 Evdeki ağ | Evdeki bilgisayar Wi-Fi'ı tarar, yeni cihaz bağlanınca haber verir |
| 📰 Son olanlar | Evde kim ne yaptı, tek akışta |

Bütün değişiklikler WebSocket üzerinden evdeki herkesin ekranına anında yansır.

## Teknolojiler

- **Go** (standart `net/http`, yeni yönlendirme kalıplarıyla)
- **PostgreSQL** + [pgx](https://github.com/jackc/pgx)
- **WebSocket**: [coder/websocket](https://github.com/coder/websocket)
- **Docker Compose** (geliştirme veritabanı)

## Güvenlik ve tutarlılık

- Şifreler **bcrypt** ile saklanır. Oturum anahtarlarının veritabanında sadece SHA-256 özeti durur.
- Giriş, kayıt ve şifre denemelerinde hız sınırı var.
- Evin üyesi olmayan biri o evin varlığını bile öğrenemez (her yerde 404).
- Paralar kuruş olarak tam sayıyla tutulur, kayan nokta yok.
- Borç hesabını bozabilecek her işlem (masraf, ödeşme, üye çıkarma) veritabanı kilidiyle sıraya girer.
  Örneğin borcu olan kişi evden çıkarılamaz, evden ayrılanın olduğu eski masraflar kilitlenir.

## Çalıştırma

Gerekenler: Go 1.27+, Docker Desktop

```powershell
docker compose up -d   # veritabanı
go run .               # sunucu: http://127.0.0.1:8080
```

Tablolar sunucu açılırken `schema.sql`'den kendiliğinden oluşur.
Başka bir veritabanı için `DATABASE_URL` ortam değişkeni verilebilir.

## Testler

```powershell
go test ./...
```

Testler sunucuyu gerçek bir PostgreSQL ile uçtan uca dener: borç hesabı, evden ayrılma kuralları,
ev işi sırası, izinler, gizli notlar, bütçe ve daha fazlası.
Geliştirme verisine dokunmamak için ayrı bir `evim_test` veritabanı açılır ve her seferinde sıfırlanır.
Veritabanı kapalıysa bu testler atlanır.

## Ağ tarayıcısı (`agent/`)

Evdeki bir bilgisayarda çalışan küçük bir program. Wi-Fi'a bağlı cihazları bulur ve sunucuya bildirir.

```powershell
go run ./agent              # ağı bir kez tara (ilk seferde ağı onaylatır)
go run ./agent bagla KOD    # uygulamadaki kodla eve bağla
go run ./agent izle         # 5 dakikada bir tara ve gönder
```

> Sadece **kendi** ağını tara. Yurt, okul, iş yeri gibi ortak ağları taramak kurallara aykırı olabilir.
> Tarayıcı bu yüzden tanımadığı her ağ için önce onay ister ve 256 adresten büyük ağları taramaz.
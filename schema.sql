CREATE TABLE IF NOT EXISTS users (
    id            UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    name          TEXT NOT NULL,
    email         TEXT NOT NULL UNIQUE,
    password_hash TEXT NOT NULL,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS homes (
    id          UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    name        TEXT NOT NULL,
    invite_code TEXT NOT NULL UNIQUE,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS home_members (
    home_id   UUID NOT NULL REFERENCES homes(id) ON DELETE CASCADE,
    user_id   UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    role      TEXT NOT NULL CHECK (role IN ('owner', 'member')),
    joined_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (home_id, user_id)
);

CREATE TABLE IF NOT EXISTS sessions (
    token_hash BYTEA PRIMARY KEY,
    user_id    UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    expires_at TIMESTAMPTZ NOT NULL
);

CREATE TABLE IF NOT EXISTS shopping_items (
    id         UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    home_id    UUID NOT NULL REFERENCES homes(id) ON DELETE CASCADE,
    name       TEXT NOT NULL,
    done       BOOLEAN NOT NULL DEFAULT false,
    added_by   UUID REFERENCES users(id) ON DELETE SET NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS shopping_items_home_idx ON shopping_items (home_id);

CREATE TABLE IF NOT EXISTS receipts (
    id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    home_id         UUID NOT NULL REFERENCES homes(id) ON DELETE CASCADE,
    created_by      UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    product         TEXT NOT NULL,
    store           TEXT NOT NULL DEFAULT '',
    amount_kurus    BIGINT CHECK (amount_kurus >= 0),
    purchase_date   DATE NOT NULL,
    warranty_months INT NOT NULL CHECK (warranty_months BETWEEN 0 AND 120),
    is_private      BOOLEAN NOT NULL DEFAULT false,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS receipts_home_idx ON receipts (home_id);

CREATE TABLE IF NOT EXISTS receipt_photos (
    receipt_id   UUID PRIMARY KEY REFERENCES receipts(id) ON DELETE CASCADE,
    content_type TEXT NOT NULL,
    data         BYTEA NOT NULL
);

CREATE TABLE IF NOT EXISTS products (
    home_id UUID NOT NULL REFERENCES homes(id) ON DELETE CASCADE,
    barcode TEXT NOT NULL,
    name    TEXT NOT NULL,
    PRIMARY KEY (home_id, barcode)
);

CREATE TABLE IF NOT EXISTS pantry_items (
    id         UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    home_id    UUID NOT NULL REFERENCES homes(id) ON DELETE CASCADE,
    name       TEXT NOT NULL,
    expires_on DATE,
    added_by   UUID REFERENCES users(id) ON DELETE SET NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS pantry_items_home_idx ON pantry_items (home_id);

CREATE TABLE IF NOT EXISTS expenses (
    id           UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    home_id      UUID NOT NULL REFERENCES homes(id) ON DELETE CASCADE,
    title        TEXT NOT NULL,
    category     TEXT NOT NULL,
    amount_kurus BIGINT NOT NULL CHECK (amount_kurus > 0),
    paid_by      UUID NOT NULL REFERENCES users(id),
    created_by   UUID NOT NULL REFERENCES users(id),
    spent_on     DATE NOT NULL,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS expenses_home_idx ON expenses (home_id);

CREATE TABLE IF NOT EXISTS expense_shares (
    expense_id  UUID NOT NULL REFERENCES expenses(id) ON DELETE CASCADE,
    user_id     UUID NOT NULL REFERENCES users(id),
    share_kurus BIGINT NOT NULL CHECK (share_kurus >= 0),
    PRIMARY KEY (expense_id, user_id)
);

CREATE TABLE IF NOT EXISTS settlements (
    id           UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    home_id      UUID NOT NULL REFERENCES homes(id) ON DELETE CASCADE,
    from_user    UUID NOT NULL REFERENCES users(id),
    to_user      UUID NOT NULL REFERENCES users(id),
    amount_kurus BIGINT NOT NULL CHECK (amount_kurus > 0),
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS settlements_home_idx ON settlements (home_id);

CREATE TABLE IF NOT EXISTS bills (
    id            UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    home_id       UUID NOT NULL REFERENCES homes(id) ON DELETE CASCADE,
    title         TEXT NOT NULL,
    category      TEXT NOT NULL,
    amount_kurus  BIGINT CHECK (amount_kurus > 0),
    period_months INT NOT NULL CHECK (period_months IN (1, 12)),
    due_day       INT NOT NULL CHECK (due_day BETWEEN 1 AND 31),
    next_due      DATE NOT NULL,
    created_by    UUID NOT NULL REFERENCES users(id),
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS bills_home_idx ON bills (home_id);

-- Ödemeyi kimler bölüşüyor? Boşsa evdeki herkes.
ALTER TABLE bills ADD COLUMN IF NOT EXISTS participants UUID[] NOT NULL DEFAULT '{}';

-- Ev ağını tarayan program. Her evin en fazla bir tarayıcısı olur.
CREATE TABLE IF NOT EXISTS scanners (
    home_id     UUID PRIMARY KEY REFERENCES homes(id) ON DELETE CASCADE,
    token_hash  BYTEA NOT NULL UNIQUE,
    last_report TIMESTAMPTZ
);

CREATE TABLE IF NOT EXISTS devices (
    home_id    UUID NOT NULL REFERENCES homes(id) ON DELETE CASCADE,
    mac        TEXT NOT NULL,
    ip         TEXT NOT NULL,
    hostname   TEXT NOT NULL,
    vendor     TEXT NOT NULL,
    kind       TEXT NOT NULL,
    random_mac BOOLEAN NOT NULL,
    label      TEXT NOT NULL DEFAULT '',
    known      BOOLEAN NOT NULL DEFAULT false,
    last_seen  TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (home_id, mac)
);
-- Ev işleri. Sıra, işi en uzun süredir yapmamış kişiye geçer.
CREATE TABLE IF NOT EXISTS chores (
    id         UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    home_id    UUID NOT NULL REFERENCES homes(id) ON DELETE CASCADE,
    title      TEXT NOT NULL,
    every_days INT NOT NULL CHECK (every_days BETWEEN 1 AND 365),
    rotation   UUID[] NOT NULL,
    next_due   DATE NOT NULL,
    created_by UUID NOT NULL REFERENCES users(id),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS chores_home_idx ON chores (home_id);

CREATE TABLE IF NOT EXISTS chore_log (
    id       UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    chore_id UUID NOT NULL REFERENCES chores(id) ON DELETE CASCADE,
    done_by  UUID NOT NULL REFERENCES users(id),
    done_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS chore_log_chore_idx ON chore_log (chore_id, done_at);

-- Son olanlar akışı: evde kim ne yaptı. Yapanın adı okunurken eklenir,
-- böylece adını değiştiren biri eski kayıtlarda da yeni adıyla görünür.
CREATE TABLE IF NOT EXISTS activity (
    id         BIGSERIAL PRIMARY KEY,
    home_id    UUID NOT NULL REFERENCES homes(id) ON DELETE CASCADE,
    user_id    UUID NOT NULL REFERENCES users(id),
    kind       TEXT NOT NULL,
    text       TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS activity_home_idx ON activity (home_id, created_at DESC);

-- Ev panosu: Wi-Fi şifresi, kombi kodu, ev kuralları gibi ortak notlar.
CREATE TABLE IF NOT EXISTS notes (
    id         UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    home_id    UUID NOT NULL REFERENCES homes(id) ON DELETE CASCADE,
    title      TEXT NOT NULL,
    body       TEXT NOT NULL,
    updated_by UUID NOT NULL REFERENCES users(id),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS notes_home_idx ON notes (home_id);

-- Notu kimler görebilir? Boşsa evdeki herkes. Doluysa sadece bu kişiler.
ALTER TABLE notes ADD COLUMN IF NOT EXISTS visible_to UUID[] NOT NULL DEFAULT '{}';

-- Aylık bütçe: kategori başına evin ortak sınırı.
CREATE TABLE IF NOT EXISTS budgets (
    home_id     UUID NOT NULL REFERENCES homes(id) ON DELETE CASCADE,
    category    TEXT NOT NULL,
    limit_kurus BIGINT NOT NULL CHECK (limit_kurus > 0),
    PRIMARY KEY (home_id, category)
);
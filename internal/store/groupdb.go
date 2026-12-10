package store

import (
	"context"
	"database/sql"
	"fmt"
	"sync"

	"wabot-go/internal/logfmt"

	_ "modernc.org/sqlite"
)

// GroupDB membungkus koneksi SQLite khusus untuk data pengaturan grup.
// Terpisah dari data/session.db (punya whatsmeow) supaya tidak saling
// mengganggu — file ini sepenuhnya milik bot sendiri.
type GroupDB struct {
	db           *sql.DB
	cacheMu      sync.RWMutex
	cacheLoaded  bool
	botMode      string
	bannedUsers  map[string]string // jid -> user_part
	trustedUsers map[string]string // jid -> user_part
	bannedGroups map[string]struct{}
}

// groupDB adalah instance global, diisi sekali lewat InitGroupDB di main.go,
// lalu dipakai oleh plugin manapun lewat store.Groups().
var groupDB *GroupDB

// groupSchema + groupAlters adalah skema grup yang dipakai BERSAMA oleh
// database utama (data/florian.db, versi florianSchemaVersion) dan database
// per clone (data/group-<token>.db, versi groupSchemaVersion).
var groupSchema = `
	CREATE TABLE IF NOT EXISTS group_config (
		chat_jid             TEXT PRIMARY KEY,
		is_closed            INTEGER NOT NULL DEFAULT 0,
		name                 TEXT NOT NULL DEFAULT '',
		description          TEXT NOT NULL DEFAULT '',
		antilink             INTEGER NOT NULL DEFAULT 0,
		antistatus           INTEGER NOT NULL DEFAULT 0,
		invite_code          TEXT NOT NULL DEFAULT '',
		welcome              INTEGER NOT NULL DEFAULT 1,
		bye                  INTEGER NOT NULL DEFAULT 1,
		welcome_msg          TEXT NOT NULL DEFAULT '',
		bye_msg              TEXT NOT NULL DEFAULT '',
		autodownload_enabled INTEGER NOT NULL DEFAULT 0,
		updated_at           INTEGER NOT NULL DEFAULT (strftime('%s','now'))
	) WITHOUT ROWID;
	CREATE TABLE IF NOT EXISTS lists (
		kind       TEXT NOT NULL,
		target     TEXT NOT NULL,
		extra      TEXT NOT NULL DEFAULT '',
		created_at INTEGER NOT NULL DEFAULT (strftime('%s','now')),
		PRIMARY KEY (kind, target)
	) WITHOUT ROWID;
	CREATE TABLE IF NOT EXISTS bot_settings (
		key   TEXT PRIMARY KEY,
		value TEXT NOT NULL DEFAULT ''
	) WITHOUT ROWID;
	CREATE TABLE IF NOT EXISTS user_warnings (
		chat_jid   TEXT NOT NULL,
		user_jid   TEXT NOT NULL,
		warn_count INTEGER NOT NULL DEFAULT 0,
		updated_at INTEGER NOT NULL DEFAULT (strftime('%s','now')),
		PRIMARY KEY (chat_jid, user_jid)
	) WITHOUT ROWID;
	CREATE TABLE IF NOT EXISTS scheduled_calls (
		id           INTEGER PRIMARY KEY AUTOINCREMENT,
		target_phone TEXT NOT NULL,
		chat_jid     TEXT NOT NULL,
		scheduled_at INTEGER NOT NULL,
		status       TEXT NOT NULL DEFAULT 'pending',
		created_at   INTEGER NOT NULL DEFAULT (strftime('%s','now'))
	);
	CREATE TABLE IF NOT EXISTS reminders (
		id           INTEGER PRIMARY KEY AUTOINCREMENT,
		chat_jid     TEXT NOT NULL,
		creator_jid  TEXT NOT NULL,
		creator_phone TEXT NOT NULL DEFAULT '',
		message      TEXT NOT NULL,
		trigger_at   INTEGER NOT NULL,
		call_after   INTEGER NOT NULL DEFAULT 0,
		status       TEXT NOT NULL DEFAULT 'pending',
		created_at   INTEGER NOT NULL DEFAULT (strftime('%s','now'))
	);
	CREATE TABLE IF NOT EXISTS clones (
		phone      TEXT PRIMARY KEY,
		status     TEXT NOT NULL DEFAULT 'active',
		created_at INTEGER NOT NULL DEFAULT (strftime('%s','now'))
	) WITHOUT ROWID;
	CREATE TABLE IF NOT EXISTS group_members (
		chat_jid      TEXT NOT NULL,
		user_id       INTEGER NOT NULL,
		jid           TEXT NOT NULL DEFAULT '',
		lid           TEXT NOT NULL DEFAULT '',
		pn            TEXT NOT NULL DEFAULT '',
		pushname      TEXT NOT NULL DEFAULT '',
		is_admin      INTEGER NOT NULL DEFAULT 0,
		is_superadmin INTEGER NOT NULL DEFAULT 0,
		present       INTEGER NOT NULL DEFAULT 1,
		joined_at     INTEGER NOT NULL DEFAULT 0,
		left_at       INTEGER NOT NULL DEFAULT 0,
		first_seen    INTEGER NOT NULL DEFAULT 0,
		last_seen     INTEGER NOT NULL DEFAULT 0,
		updated_at    INTEGER NOT NULL DEFAULT 0,
		PRIMARY KEY (chat_jid, user_id)
	);
	CREATE INDEX IF NOT EXISTS idx_gm_pn  ON group_members(chat_jid, pn);
	CREATE INDEX IF NOT EXISTS idx_gm_lid ON group_members(chat_jid, lid);
	-- v4: due-scan pengingat & panggilan terjadwal (WHERE status='pending' ORDER BY trigger_at/scheduled_at).
	CREATE INDEX IF NOT EXISTS idx_reminders_pending ON reminders(status, trigger_at);
	CREATE INDEX IF NOT EXISTS idx_schedcalls_pending ON scheduled_calls(status, scheduled_at);
	CREATE TABLE IF NOT EXISTS group_ids (
		seq         INTEGER PRIMARY KEY AUTOINCREMENT,
		chat_jid    TEXT NOT NULL UNIQUE,
		name        TEXT NOT NULL DEFAULT '',
		present     INTEGER NOT NULL DEFAULT 1,
		created_at  INTEGER NOT NULL DEFAULT (strftime('%s','now')),
		updated_at  INTEGER NOT NULL DEFAULT (strftime('%s','now'))
	);
	`

// groupAlters adalah ALTER untuk tabel grup yang TETAP ada setelah
// penggabungan (saat ini hanya clones). ALTER untuk tabel lama
// (group_greetings/group_moderation) pindah ke legacyGroupAlters dan hanya
// dipakai migrasi penggabungan untuk menyembuhkan file lama sebelum datanya
// disalin.
var groupAlters = []string{
	`ALTER TABLE clones ADD COLUMN status TEXT NOT NULL DEFAULT 'active'`,
}

// legacyGroupAlters adalah ALTER kolom untuk tabel grup LAMA (pra-v4).
// Dipakai migrateGroupListsAndConfig untuk menyembuhkan file lama sebelum
// datanya disalin ke lists/group_config; semua error diabaikan (kolom sudah
// ada / tabel sudah tidak ada).
var legacyGroupAlters = []string{
	`ALTER TABLE group_greetings ADD COLUMN bye INTEGER NOT NULL DEFAULT 1`,
	`ALTER TABLE group_greetings ADD COLUMN welcome_msg TEXT NOT NULL DEFAULT ''`,
	`ALTER TABLE group_greetings ADD COLUMN bye_msg TEXT NOT NULL DEFAULT ''`,
	`ALTER TABLE group_moderation ADD COLUMN antistatus INTEGER NOT NULL DEFAULT 0`,
	`ALTER TABLE group_moderation ADD COLUMN invite_code TEXT NOT NULL DEFAULT ''`,
}

// listKind* adalah nilai kind di tabel lists (pengganti tiga tabel lama:
// banned_users, trusted_users, banned_groups).
const (
	listKindBannedUser  = "banned_user"
	listKindTrustedUser = "trusted_user"
	listKindBannedGroup = "banned_group"
)

// tableExists mengecek apakah tabel bernama name ada di koneksi db.
func tableExists(db *sql.DB, name string) bool {
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name = ?`, name).Scan(&n); err != nil {
		return false
	}
	return n > 0
}

// migrateGroupListsAndConfig menggabungkan tabel-tabel grup lama ke lists +
// group_config (skema v2 file gabungan / v5 file clone). Sekali jalan dan
// idempoten: kalau tabel lama sudah tidak ada, tidak melakukan apa-apa.
// Dijalankan di applyGroupSchema setelah ensureSchema (tabel baru sudah ada)
// dan sebelum syncSchemaVersion, di dalam satu transaksi supaya gagal di
// tengah jalan = kembali ke keadaan lama dan dicoba lagi saat boot berikut.
func migrateGroupListsAndConfig(db *sql.DB) error {
	// Sembuhkan kolom file lama (abaikan semua error).
	for _, alter := range legacyGroupAlters {
		_, _ = db.Exec(alter)
	}
	// Cek keberadaan tabel lama SEBELUM transaksi: query di dalam transaksi
	// pada koneksi yang sama bisa deadlock karena openSQLite MaxOpenConns(1).
	oldLists := []string{"banned_users", "trusted_users", "banned_groups"}
	oldCfg := []string{"group_settings", "group_moderation", "group_greetings", "autodownload"}
	present := map[string]bool{}
	for _, t := range append(append([]string{}, oldLists...), oldCfg...) {
		present[t] = tableExists(db, t)
	}
	allOldCfg := present["group_settings"] && present["group_moderation"] && present["group_greetings"] && present["autodownload"]
	if !present["banned_users"] && !present["trusted_users"] && !present["banned_groups"] && !allOldCfg {
		return nil
	}
	tx, err := db.Begin()
	if err != nil {
		return fmt.Errorf("migrasi lists/group_config: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	// 1. lists: salin dari tiga tabel lama.
	type listCopy struct {
		kind, table, targetCol, extraCol string
	}
	for _, cp := range []listCopy{
		{listKindBannedUser, "banned_users", "user_jid", "user_part"},
		{listKindTrustedUser, "trusted_users", "user_jid", "user_part"},
		{listKindBannedGroup, "banned_groups", "chat_jid", ""},
	} {
		if !present[cp.table] {
			continue
		}
		var q string
		if cp.extraCol != "" {
			q = fmt.Sprintf("INSERT OR IGNORE INTO lists (kind, target, extra, created_at) SELECT ?, %s, %s, created_at FROM %s", cp.targetCol, cp.extraCol, cp.table)
		} else {
			q = fmt.Sprintf("INSERT OR IGNORE INTO lists (kind, target, extra, created_at) SELECT ?, %s, '', created_at FROM %s", cp.targetCol, cp.table)
		}
		if _, err := tx.Exec(q, cp.kind); err != nil {
			return fmt.Errorf("migrasi lists dari %s: %w", cp.table, err)
		}
		if _, err := tx.Exec(fmt.Sprintf("DROP TABLE %s", cp.table)); err != nil {
			return fmt.Errorf("migrasi lists hapus %s: %w", cp.table, err)
		}
	}
	// 2. group_config: gabung empat tabel lama per chat_jid (hanya bila
	// keempatnya masih ada — file v1/v4 utuh).
	if allOldCfg {
		if _, err := tx.Exec(`INSERT OR IGNORE INTO group_config
			(chat_jid, is_closed, name, description, antilink, antistatus, invite_code,
			 welcome, bye, welcome_msg, bye_msg, autodownload_enabled, updated_at)
			SELECT u.chat_jid,
				COALESCE(gs.is_closed, 0), COALESCE(gs.name, ''), COALESCE(gs.description, ''),
				COALESCE(gm.antilink, 0), COALESCE(gm.antistatus, 0), COALESCE(gm.invite_code, ''),
				COALESCE(gg.welcome, 1), COALESCE(gg.bye, 1), COALESCE(gg.welcome_msg, ''), COALESCE(gg.bye_msg, ''),
				COALESCE(ad.enabled, 0),
				COALESCE(gs.updated_at, gm.updated_at, gg.updated_at, ad.updated_at, CAST(strftime('%s','now') AS INTEGER))
			FROM (
				SELECT chat_jid FROM group_settings
				UNION SELECT chat_jid FROM group_moderation
				UNION SELECT chat_jid FROM group_greetings
				UNION SELECT chat_jid FROM autodownload
			) u
			LEFT JOIN group_settings gs ON gs.chat_jid = u.chat_jid
			LEFT JOIN group_moderation gm ON gm.chat_jid = u.chat_jid
			LEFT JOIN group_greetings gg ON gg.chat_jid = u.chat_jid
			LEFT JOIN autodownload ad ON ad.chat_jid = u.chat_jid`); err != nil {
			return fmt.Errorf("migrasi group_config: %w", err)
		}
		for _, t := range oldCfg {
			if _, err := tx.Exec(fmt.Sprintf("DROP TABLE %s", t)); err != nil {
				return fmt.Errorf("migrasi group_config hapus %s: %w", t, err)
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("migrasi lists/group_config commit: %w", err)
	}
	logfmt.Info("migrasi lists/group_config selesai.\n")
	return nil
}

// applyGroupSchema menjalankan skema grup + ALTER ke koneksi yang sudah
// dibuka, lalu migrasi penggabungan (v1->v2 / v4->v5), lalu menyetel
// user_version ke target.
func applyGroupSchema(db *sql.DB, dbName string, target int) error {
	if err := ensureSchema(db, dbName, groupSchema, groupAlters); err != nil {
		return err
	}
	if err := migrateGroupListsAndConfig(db); err != nil {
		return err
	}
	return syncSchemaVersion(db, dbName, target)
}

// InitGroupDB membuka (atau membuat) data/florian.db beserta tabel grup.
// Dipanggil sekali di main.go sebelum client.Connect().
func InitGroupDB(path string) error {
	db, err := openSQLite(path)
	if err != nil {
		return fmt.Errorf("gagal membuka florian.db: %w", err)
	}
	if err := applyGroupSchema(db, "florian.db", florianSchemaVersion); err != nil {
		_ = db.Close()
		return err
	}

	groupDB = newGroupDB(db)
	return nil
}

func newGroupDB(db *sql.DB) *GroupDB {
	return &GroupDB{
		db:           db,
		bannedUsers:  make(map[string]string),
		trustedUsers: make(map[string]string),
		bannedGroups: make(map[string]struct{}),
	}
}

// openGroupDBFile membuka file SQLite + memastikan schema grup. Dipakai
// GroupsFor (database per clone, schema identik — termasuk tabel clones
// yang hanya dipakai database utama).
func openGroupDBFile(path string) (*sql.DB, error) {
	db, err := openSQLite(path)
	if err != nil {
		return nil, fmt.Errorf("gagal membuka group.db: %w", err)
	}
	if err := applyGroupSchema(db, "group.db", groupSchemaVersion); err != nil {
		_ = db.Close()
		return nil, err
	}

	return db, nil
}

// Groups mengembalikan instance GroupDB global. Panic kalau InitGroupDB
// belum dipanggil, supaya kesalahan urutan init ketahuan langsung saat
// development, bukan diam-diam nil di production.
func Groups() *GroupDB {
	if groupDB == nil {
		panic("store.Groups() dipanggil sebelum store.InitGroupDB() — cek urutan di main.go")
	}
	return groupDB
}

// GroupsSafe mengembalikan instance GroupDB global, atau nil bila belum diinisialisasi
// (tanpa panic, fail-soft untuk jalur opsional/fallback seperti resolver identitas).
func GroupsSafe() *GroupDB {
	return groupDB
}

// upsert memastikan baris untuk chatJID ada, lalu mengembalikan settingnya.
// Dipakai internal supaya semua fungsi publik di bawah selalu punya baris
// untuk dibaca/ditulis walau grup belum pernah tersentuh sebelumnya.
func (g *GroupDB) ensureRow(ctx context.Context, chatJID string) error {
	_, err := g.db.ExecContext(ctx, `
		INSERT INTO group_config (chat_jid) VALUES (?)
		ON CONFLICT(chat_jid) DO NOTHING
	`, chatJID)
	return err
}

// IsClosed mengembalikan true kalau grup sedang dikunci (.close),
// artinya hanya admin yang boleh kirim pesan lewat pengaturan grup WhatsApp.
func (g *GroupDB) IsClosed(ctx context.Context, chatJID string) (bool, error) {
	if err := g.ensureRow(ctx, chatJID); err != nil {
		return false, err
	}
	var closed int
	err := g.db.QueryRowContext(ctx, `SELECT is_closed FROM group_config WHERE chat_jid = ?`, chatJID).Scan(&closed)
	if err != nil {
		return false, err
	}
	return closed == 1, nil
}

// SetClosed menyimpan status open/close grup di sisi bot (dipakai untuk
// catatan/log internal; penguncian sungguhan tetap lewat API whatsmeow
// SetGroupAnnounce, lihat plugins/groupsetting.go).
func (g *GroupDB) SetClosed(ctx context.Context, chatJID string, closed bool) error {
	if err := g.ensureRow(ctx, chatJID); err != nil {
		return err
	}
	val := 0
	if closed {
		val = 1
	}
	_, err := g.db.ExecContext(ctx, `
		UPDATE group_config SET is_closed = ?, updated_at = strftime('%s','now') WHERE chat_jid = ?
	`, val, chatJID)
	return err
}

// Close menutup koneksi database, dipanggil saat bot shutdown (opsional).
func (g *GroupDB) Close() error {
	return g.db.Close()
}

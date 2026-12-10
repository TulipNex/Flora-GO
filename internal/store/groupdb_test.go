package store

import (
	"path/filepath"
	"testing"
)

// TestOpenGroupDBFileIndexMigration meniru group.db lama (user_version=3,
// tabel reminders & scheduled_calls tanpa index) yang sudah berisi data:
// setelah openGroupDBFile, versi naik ke groupSchemaVersion, kedua index
// due-scan ada, dan baris lama TETAP utuh. Dijalankan dua kali untuk
// membuktikan migrasi idempoten.
func TestOpenGroupDBFileIndexMigration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "group.db")

	// Bangun "DB lama": dua tabel bentuk lama + satu baris tiap tabel,
	// user_version disetel 3 seperti DB produksi sebelum migrasi.
	raw, err := openSQLite(path)
	if err != nil {
		t.Fatalf("openSQLite: %v", err)
	}
	stmts := []string{
		`CREATE TABLE reminders (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			chat_jid TEXT NOT NULL,
			creator_jid TEXT NOT NULL,
			creator_phone TEXT NOT NULL DEFAULT '',
			message TEXT NOT NULL,
			trigger_at INTEGER NOT NULL,
			call_after INTEGER NOT NULL DEFAULT 0,
			status TEXT NOT NULL DEFAULT 'pending',
			created_at INTEGER NOT NULL DEFAULT (strftime('%s','now'))
		)`,
		`CREATE TABLE scheduled_calls (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			target_phone TEXT NOT NULL,
			chat_jid TEXT NOT NULL,
			scheduled_at INTEGER NOT NULL,
			status TEXT NOT NULL DEFAULT 'pending',
			created_at INTEGER NOT NULL DEFAULT (strftime('%s','now'))
		)`,
		`INSERT INTO reminders (chat_jid, creator_jid, message, trigger_at) VALUES ('123@g.us', 'owner@s.whatsapp.net', 'lama', 100)`,
		`INSERT INTO scheduled_calls (target_phone, chat_jid, scheduled_at) VALUES ('6281', '123@g.us', 200)`,
		`PRAGMA user_version = 3`,
	}
	for i, s := range stmts {
		if _, err := raw.Exec(s); err != nil {
			raw.Close()
			t.Fatalf("bangun DB lama langkah %d: %v", i, err)
		}
	}
	raw.Close()

	for run := 1; run <= 2; run++ {
		db, err := openGroupDBFile(path)
		if err != nil {
			t.Fatalf("openGroupDBFile run %d: %v", run, err)
		}
		v, _ := schemaVersion(db)
		if v != groupSchemaVersion {
			db.Close()
			t.Fatalf("run %d: user_version = %d, mau %d", run, v, groupSchemaVersion)
		}
		for _, idx := range []string{"idx_reminders_pending", "idx_schedcalls_pending"} {
			var n int
			if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND name=?`, idx).Scan(&n); err != nil || n != 1 {
				db.Close()
				t.Fatalf("run %d: index %s tidak ada (n=%d, err=%v)", run, idx, n, err)
			}
		}
		var msg string
		if err := db.QueryRow(`SELECT message FROM reminders WHERE id = 1`).Scan(&msg); err != nil || msg != "lama" {
			db.Close()
			t.Fatalf("run %d: baris lama hilang/berubah: %q, %v", run, msg, err)
		}
		db.Close()
	}
}

// TestGroupSchemaMergeMigration meniru group.db lama (user_version=4, tujuh
// tabel lama berisi data) yang dibuka lewat openGroupDBFile: setelah buka,
// versi naik ke groupSchemaVersion, data pindah ke lists + group_config,
// dan ketujuh tabel lama hilang. Dijalankan dua kali untuk membuktikan
// migrasi idempoten.
func TestGroupSchemaMergeMigration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "group.db")

	// Bangun "DB lama": tujuh tabel bentuk lama + baris tiap tabel.
	raw, err := openSQLite(path)
	if err != nil {
		t.Fatalf("openSQLite: %v", err)
	}
	stmts := []string{
		`CREATE TABLE group_settings (chat_jid TEXT PRIMARY KEY, is_closed INTEGER NOT NULL DEFAULT 0, name TEXT NOT NULL DEFAULT '', description TEXT NOT NULL DEFAULT '', updated_at INTEGER NOT NULL DEFAULT (strftime('%s','now'))) WITHOUT ROWID`,
		`CREATE TABLE group_moderation (chat_jid TEXT PRIMARY KEY, antilink INTEGER NOT NULL DEFAULT 0, antistatus INTEGER NOT NULL DEFAULT 0, invite_code TEXT NOT NULL DEFAULT '', updated_at INTEGER NOT NULL DEFAULT (strftime('%s','now'))) WITHOUT ROWID`,
		`CREATE TABLE group_greetings (chat_jid TEXT PRIMARY KEY, welcome INTEGER NOT NULL DEFAULT 1, bye INTEGER NOT NULL DEFAULT 1, welcome_msg TEXT NOT NULL DEFAULT '', bye_msg TEXT NOT NULL DEFAULT '', updated_at INTEGER NOT NULL DEFAULT (strftime('%s','now'))) WITHOUT ROWID`,
		`CREATE TABLE autodownload (chat_jid TEXT PRIMARY KEY, enabled INTEGER NOT NULL DEFAULT 0, updated_at INTEGER NOT NULL DEFAULT (strftime('%s','now'))) WITHOUT ROWID`,
		`CREATE TABLE banned_users (user_jid TEXT PRIMARY KEY, user_part TEXT NOT NULL DEFAULT '', created_at INTEGER NOT NULL DEFAULT (strftime('%s','now'))) WITHOUT ROWID`,
		`CREATE TABLE trusted_users (user_jid TEXT PRIMARY KEY, user_part TEXT NOT NULL DEFAULT '', created_at INTEGER NOT NULL DEFAULT (strftime('%s','now'))) WITHOUT ROWID`,
		`CREATE TABLE banned_groups (chat_jid TEXT PRIMARY KEY, created_at INTEGER NOT NULL DEFAULT (strftime('%s','now'))) WITHOUT ROWID`,
		`INSERT INTO group_settings (chat_jid, is_closed, name) VALUES ('123@g.us', 1, 'Grup Tes')`,
		`INSERT INTO group_moderation (chat_jid, antilink, invite_code) VALUES ('123@g.us', 1, 'ABC123')`,
		`INSERT INTO group_greetings (chat_jid, welcome, bye, welcome_msg) VALUES ('123@g.us', 0, 1, 'halo @user')`,
		`INSERT INTO autodownload (chat_jid, enabled) VALUES ('123@g.us', 1)`,
		`INSERT INTO autodownload (chat_jid, enabled) VALUES ('456@g.us', 0)`,
		`INSERT INTO banned_users (user_jid, user_part) VALUES ('111@s.whatsapp.net', '111')`,
		`INSERT INTO trusted_users (user_jid, user_part) VALUES ('222@s.whatsapp.net', '222')`,
		`INSERT INTO banned_groups (chat_jid) VALUES ('999@g.us')`,
		`PRAGMA user_version = 4`,
	}
	for i, s := range stmts {
		if _, err := raw.Exec(s); err != nil {
			raw.Close()
			t.Fatalf("bangun DB lama langkah %d: %v", i, err)
		}
	}
	raw.Close()

	for run := 1; run <= 2; run++ {
		db, err := openGroupDBFile(path)
		if err != nil {
			t.Fatalf("openGroupDBFile run %d: %v", run, err)
		}
		v, _ := schemaVersion(db)
		if v != groupSchemaVersion {
			db.Close()
			t.Fatalf("run %d: user_version = %d, mau %d", run, v, groupSchemaVersion)
		}
		// lists: 3 baris, kind benar.
		var nLists int
		if err := db.QueryRow(`SELECT COUNT(*) FROM lists`).Scan(&nLists); err != nil || nLists != 3 {
			db.Close()
			t.Fatalf("run %d: lists = %d, mau 3 (err=%v)", run, nLists, err)
		}
		var extra string
		if err := db.QueryRow(`SELECT extra FROM lists WHERE kind='banned_user' AND target='111@s.whatsapp.net'`).Scan(&extra); err != nil || extra != "111" {
			db.Close()
			t.Fatalf("run %d: lists banned_user tidak sesuai: %q, %v", run, extra, err)
		}
		// group_config: 2 baris (123 gabungan 4 tabel, 456 cuma autodownload).
		var nCfg int
		if err := db.QueryRow(`SELECT COUNT(*) FROM group_config`).Scan(&nCfg); err != nil || nCfg != 2 {
			db.Close()
			t.Fatalf("run %d: group_config = %d, mau 2 (err=%v)", run, nCfg, err)
		}
		var closed, antilink, welcome, bye, adEnabled int
		var name, invite, wmsg string
		if err := db.QueryRow(`SELECT is_closed, name, antilink, invite_code, welcome, bye, welcome_msg, autodownload_enabled FROM group_config WHERE chat_jid='123@g.us'`).Scan(&closed, &name, &antilink, &invite, &welcome, &bye, &wmsg, &adEnabled); err != nil {
			db.Close()
			t.Fatalf("run %d: baca group_config 123: %v", run, err)
		}
		if closed != 1 || name != "Grup Tes" || antilink != 1 || invite != "ABC123" || welcome != 0 || bye != 1 || wmsg != "halo @user" || adEnabled != 1 {
			db.Close()
			t.Fatalf("run %d: group_config 123 tidak sesuai: closed=%d name=%q antilink=%d invite=%q welcome=%d bye=%d wmsg=%q ad=%d", run, closed, name, antilink, invite, welcome, bye, wmsg, adEnabled)
		}
		// Ketujuh tabel lama hilang.
		for _, old := range []string{"group_settings", "group_moderation", "group_greetings", "autodownload", "banned_users", "trusted_users", "banned_groups"} {
			var n int
			if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name=?`, old).Scan(&n); err != nil || n != 0 {
				db.Close()
				t.Fatalf("run %d: tabel lama %s masih ada (n=%d, err=%v)", run, old, n, err)
			}
		}
		db.Close()
	}
}

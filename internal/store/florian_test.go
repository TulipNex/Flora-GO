package store

import (
	"context"
	"path/filepath"
	"testing"
)

// TestConsolidatedFlorianDB memverifikasi konsolidasi: semua Init subsistem
// dibuka di SATU file yang sama (seperti main.go), ke-28 tabel ada,
// user_version == florianSchemaVersion, dan tulis-baca tiap subsistem jalan
// tanpa saling mengganggu.
func TestConsolidatedFlorianDB(t *testing.T) {
	path := filepath.Join(t.TempDir(), "florian.db")

	if err := InitGroupDB(path); err != nil {
		t.Fatalf("InitGroupDB: %v", err)
	}
	defer groupDB.db.Close()
	if err := InitUsersDB(path); err != nil {
		t.Fatalf("InitUsersDB: %v", err)
	}
	defer usersDB.db.Close()
	if err := InitFinanceDB(path); err != nil {
		t.Fatalf("InitFinanceDB: %v", err)
	}
	defer financeDB.db.Close()
	if err := InitAIDB(path); err != nil {
		t.Fatalf("InitAIDB: %v", err)
	}
	defer aiDB.db.Close()
	if err := InitFactsDB(); err != nil {
		t.Fatalf("InitFactsDB: %v", err)
	}
	if err := InitAISettingsDB(); err != nil {
		t.Fatalf("InitAISettingsDB: %v", err)
	}
	if err := InitSummariesDB(); err != nil {
		t.Fatalf("InitSummariesDB: %v", err)
	}
	if err := InitCRMDB(path); err != nil {
		t.Fatalf("InitCRMDB: %v", err)
	}
	if err := InitAbsensiDB(path); err != nil {
		t.Fatalf("InitAbsensiDB: %v", err)
	}
	defer absensiDB.db.Close()
	if err := InitMemLog(path); err != nil {
		t.Fatalf("InitMemLog: %v", err)
	}
	defer memLogDB.db.Close()
	if err := InitCommandStatsDB(path); err != nil {
		t.Fatalf("InitCommandStatsDB: %v", err)
	}
	defer cmdstatsDB.Close()
	if err := InitOwnerLidsDB(); err != nil {
		t.Fatalf("InitOwnerLidsDB: %v", err)
	}
	if err := InitBridgeDB(path); err != nil {
		t.Fatalf("InitBridgeDB: %v", err)
	}
	defer bridgeDB.db.Close()

	// Versi gabungan.
	if v, _ := schemaVersion(groupDB.db); v != florianSchemaVersion {
		t.Fatalf("user_version = %d, mau %d", v, florianSchemaVersion)
	}

	// Ke-28 tabel dari semua subsistem ada (lists + group_config menggantikan
	// 7 tabel lama; owner_lids + command_stats + bridge_jobs tambahan).
	wantTables := []string{
		"group_config", "lists", "bot_settings",
		"user_warnings", "scheduled_calls",
		"reminders", "clones", "group_members",
		"group_ids",
		"users",
		"keuangan", "finance_periode",
		"ai_history", "user_facts", "ai_settings", "ai_providers", "ai_models",
		"ai_session_summaries",
		"crm_messages",
		"absensi_config", "absensi_sessions", "absensi_records", "absensi_schedules",
		"mem_samples", "mem_events",
		"owner_lids",
		"command_stats",
		"bridge_jobs",
	}
	for _, tbl := range wantTables {
		var n int
		if err := groupDB.db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name=?`, tbl).Scan(&n); err != nil || n != 1 {
			t.Fatalf("tabel %s tidak ada (n=%d, err=%v)", tbl, n, err)
		}
	}

	// Seed AI settings ikut terbentuk di file gabungan.
	var nProv, nModel int
	if err := aiDB.db.QueryRow(`SELECT COUNT(*) FROM ai_providers`).Scan(&nProv); err != nil || nProv != 2 {
		t.Fatalf("ai_providers = %d, mau 2 (err=%v)", nProv, err)
	}
	if err := aiDB.db.QueryRow(`SELECT COUNT(*) FROM ai_models`).Scan(&nModel); err != nil || nModel != 9 {
		t.Fatalf("ai_models = %d, mau 9 (err=%v)", nModel, err)
	}

	// Tulis-baca satu baris per subsistem lewat handle masing-masing.
	if _, err := groupDB.db.Exec(`INSERT INTO bot_settings (key, value) VALUES ('t', '1')`); err != nil {
		t.Fatalf("tulis group: %v", err)
	}
	if _, err := usersDB.db.Exec(`INSERT INTO users (lid, pn, jid, first_seen, last_seen, created_at, updated_at) VALUES ('L1', '6281', '6281@s.whatsapp.net', 1, 1, 1, 1)`); err != nil {
		t.Fatalf("tulis users: %v", err)
	}
	if _, err := financeDB.db.Exec(`INSERT INTO finance_periode (owner, periode) VALUES ('628', '2026-01')`); err != nil {
		t.Fatalf("tulis finance: %v", err)
	}
	if _, err := aiDB.db.Exec(`INSERT INTO ai_history (session_key, role, content) VALUES ('k', 'user', 'halo')`); err != nil {
		t.Fatalf("tulis ai: %v", err)
	}
	if _, err := crmDB.db.Exec(`INSERT INTO crm_messages (id, chat, ts, data) VALUES ('m1', '123@g.us', 1, x'00')`); err != nil {
		t.Fatalf("tulis crm: %v", err)
	}
	if _, err := absensiDB.db.Exec(`INSERT INTO absensi_config (chat, lat, long) VALUES ('123@g.us', 0, 0)`); err != nil {
		t.Fatalf("tulis absensi: %v", err)
	}
	if _, err := memLogDB.db.Exec(`INSERT INTO mem_samples (ts) VALUES (1)`); err != nil {
		t.Fatalf("tulis memlog: %v", err)
	}
	if _, err := groupDB.db.Exec(`INSERT INTO lists (kind, target, extra) VALUES ('banned_user', '1@s.whatsapp.net', '1')`); err != nil {
		t.Fatalf("tulis lists: %v", err)
	}
	if _, err := groupDB.db.Exec(`INSERT INTO group_config (chat_jid, antilink) VALUES ('123@g.us', 1)`); err != nil {
		t.Fatalf("tulis group_config: %v", err)
	}
	if n, err := Groups().SeedOwnerLIDs(context.Background(), map[string]string{"123456": "628100000000"}); err != nil || n != 1 {
		t.Fatalf("seed owner_lids = %d, %v", n, err)
	}
	if err := RecordCommandUse(context.Background(), "menu"); err != nil {
		t.Fatalf("tulis cmdstats: %v", err)
	}

	// Baca balik lewat handle LAIN (bukti benar-benar satu file).
	var v string
	if err := usersDB.db.QueryRow(`SELECT value FROM bot_settings WHERE key='t'`).Scan(&v); err != nil || v != "1" {
		t.Fatalf("baca silang group via users: %q, %v", v, err)
	}
	var c string
	if err := groupDB.db.QueryRow(`SELECT content FROM ai_history WHERE session_key='k'`).Scan(&c); err != nil || c != "halo" {
		t.Fatalf("baca silang ai via group: %q, %v", c, err)
	}
	var kind string
	if err := usersDB.db.QueryRow(`SELECT kind FROM lists WHERE target='1@s.whatsapp.net'`).Scan(&kind); err != nil || kind != "banned_user" {
		t.Fatalf("baca silang lists via users: %q, %v", kind, err)
	}
	var antilink int
	if err := usersDB.db.QueryRow(`SELECT antilink FROM group_config WHERE chat_jid='123@g.us'`).Scan(&antilink); err != nil || antilink != 1 {
		t.Fatalf("baca silang group_config via users: %d, %v", antilink, err)
	}
}

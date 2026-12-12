package store

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// Antrean job kirim jembatan Flora↔Florian (tabel bridge_jobs di
// data/florian.db). Flora menulis job lewat helper cmd/flora-bridge,
// poller di plugins/bridge.go mengeksekusi dan menulis balik status.
// Tabel ini sekaligus log audit: target, tipe, payload, status, waktu.
//
// Fail-soft seperti CRM: Init gagal = bridge mati, bot tetap jalan.

// Status job bridge.
const (
	BridgePending = "pending"
	BridgeSending = "sending"
	BridgeSent    = "sent"
	BridgeFailed  = "failed"
)

// BridgeDB membungkus koneksi SQLite khusus antrean bridge (florian.db).
type BridgeDB struct {
	db *sql.DB
}

var bridgeDB *BridgeDB

// InitBridgeDB membuka florian.db + memastikan tabel bridge_jobs ada.
// Job yang tertinggal di status 'sending' (bot mati di tengah kirim)
// ditandai failed — hasil kirimnya tak pasti, jangan diulang otomatis
// (bisa dobel). Flora bisa enqueue ulang secara sadar bila perlu.
func InitBridgeDB(path string) error {
	if err := OpenBridgeDB(path); err != nil {
		return err
	}
	db := bridgeDB.db
	if _, err := db.Exec(`UPDATE bridge_jobs SET status='failed',
		error='terputus: bot restart di tengah pengiriman, hasil tak pasti',
		updated_at=? WHERE status='sending'`, time.Now().Unix()); err != nil {
		return fmt.Errorf("gagal menyapu job bridge macet: %w", err)
	}
	return nil
}

// OpenBridgeDB membuka florian.db + memastikan tabel bridge_jobs ada,
// TANPA menyapu job 'sending'. Dipakai helper cmd/flora-bridge: menyapu
// dari helper bisa menandai failed job yang sedang dikirim bot.
func OpenBridgeDB(path string) error {
	db, err := openSQLite(path)
	if err != nil {
		return fmt.Errorf("gagal membuka florian.db: %w", err)
	}
	schema := `
	CREATE TABLE IF NOT EXISTS bridge_jobs (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		created_at INTEGER NOT NULL DEFAULT 0,
		chat TEXT NOT NULL,
		type TEXT NOT NULL,
		payload TEXT NOT NULL,
		status TEXT NOT NULL DEFAULT 'pending',
		message_id TEXT NOT NULL DEFAULT '',
		error TEXT NOT NULL DEFAULT '',
		attempts INTEGER NOT NULL DEFAULT 0,
		updated_at INTEGER NOT NULL DEFAULT 0
	);
	CREATE INDEX IF NOT EXISTS idx_bridge_status ON bridge_jobs(status, id);
	`
	if err := applySchema(db, "florian.db", schema, nil, florianSchemaVersion); err != nil {
		return err
	}
	bridgeDB = &BridgeDB{db: db}
	return nil
}

// Bridge mengembalikan instance antrean global, atau nil bila mati.
func Bridge() *BridgeDB {
	return bridgeDB
}

// BridgeJob adalah satu baris antrean.
type BridgeJob struct {
	ID        int64  `json:"id"`
	CreatedAt int64  `json:"created_at"`
	Chat      string `json:"chat"`
	Type      string `json:"type"`
	Payload   string `json:"payload"`
	Status    string `json:"status"`
	MessageID string `json:"message_id,omitempty"`
	Error     string `json:"error,omitempty"`
	Attempts  int    `json:"attempts"`
	UpdatedAt int64  `json:"updated_at"`
}

// EnqueueBridgeJob memasukkan job baru berstatus pending, mengembalikan id.
func (b *BridgeDB) EnqueueBridgeJob(ctx context.Context, chat, typ, payload string) (int64, error) {
	if b == nil || b.db == nil {
		return 0, fmt.Errorf("bridge mati (florian.db tidak terbuka)")
	}
	now := time.Now().Unix()
	res, err := b.db.ExecContext(ctx,
		`INSERT INTO bridge_jobs (created_at, chat, type, payload, status, updated_at)
		 VALUES (?, ?, ?, ?, 'pending', ?)`, now, chat, typ, payload, now)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func scanBridgeJob(row interface{ Scan(...any) error }) (*BridgeJob, error) {
	var j BridgeJob
	err := row.Scan(&j.ID, &j.CreatedAt, &j.Chat, &j.Type, &j.Payload,
		&j.Status, &j.MessageID, &j.Error, &j.Attempts, &j.UpdatedAt)
	if err != nil {
		return nil, err
	}
	return &j, nil
}

const bridgeCols = `id, created_at, chat, type, payload, status, message_id, error, attempts, updated_at`

// ClaimNextBridgeJob mengambil job pending tertua dan menandainya sending
// secara atomik. Nil, nil bila antrean kosong.
func (b *BridgeDB) ClaimNextBridgeJob(ctx context.Context) (*BridgeJob, error) {
	if b == nil || b.db == nil {
		return nil, nil
	}
	for attempt := 0; attempt < 3; attempt++ {
		job, err := scanBridgeJob(b.db.QueryRowContext(ctx,
			`SELECT `+bridgeCols+` FROM bridge_jobs WHERE status='pending' ORDER BY id ASC LIMIT 1`))
		if err == sql.ErrNoRows {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		res, err := b.db.ExecContext(ctx,
			`UPDATE bridge_jobs SET status='sending', attempts=attempts+1, updated_at=?
			 WHERE id=? AND status='pending'`, time.Now().Unix(), job.ID)
		if err != nil {
			return nil, err
		}
		if n, _ := res.RowsAffected(); n == 1 {
			job.Status = BridgeSending
			job.Attempts++
			return job, nil
		}
		// Kalah race (harusnya tak terjadi: satu poller) — coba lagi.
	}
	return nil, nil
}

// FinishBridgeJob menulis hasil akhir job (sent/failed + message id/error).
func (b *BridgeDB) FinishBridgeJob(ctx context.Context, id int64, status, messageID, errText string) error {
	if b == nil || b.db == nil {
		return fmt.Errorf("bridge mati")
	}
	_, err := b.db.ExecContext(ctx,
		`UPDATE bridge_jobs SET status=?, message_id=?, error=?, updated_at=? WHERE id=?`,
		status, messageID, errText, time.Now().Unix(), id)
	return err
}

// BridgeJobByID mengambil satu job untuk laporan status ke Flora.
func (b *BridgeDB) BridgeJobByID(ctx context.Context, id int64) (*BridgeJob, error) {
	if b == nil || b.db == nil {
		return nil, fmt.Errorf("bridge mati (florian.db tidak terbuka)")
	}
	job, err := scanBridgeJob(b.db.QueryRowContext(ctx,
		`SELECT `+bridgeCols+` FROM bridge_jobs WHERE id=?`, id))
	if err == sql.ErrNoRows {
		return nil, fmt.Errorf("job %d tidak ditemukan", id)
	}
	return job, err
}

// ListBridgeJobs mengambil job terbaru (terbaru dulu) untuk audit.
func (b *BridgeDB) ListBridgeJobs(ctx context.Context, limit int) ([]BridgeJob, error) {
	if b == nil || b.db == nil {
		return nil, fmt.Errorf("bridge mati (florian.db tidak terbuka)")
	}
	if limit < 1 {
		limit = 20
	}
	if limit > 200 {
		limit = 200
	}
	rows, err := b.db.QueryContext(ctx,
		`SELECT `+bridgeCols+` FROM bridge_jobs ORDER BY id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []BridgeJob
	for rows.Next() {
		job, err := scanBridgeJob(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *job)
	}
	return out, rows.Err()
}

// RecentBridgeSends menghitung job terkirim sejak epoch `since`
// (dasar rate limit poller).
func (b *BridgeDB) RecentBridgeSends(ctx context.Context, since int64) int {
	if b == nil || b.db == nil {
		return 0
	}
	var n int
	if err := b.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM bridge_jobs WHERE status='sent' AND updated_at>=?`,
		since).Scan(&n); err != nil {
		return 0
	}
	return n
}

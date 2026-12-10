package store

import (
	"context"
	"database/sql"
	"fmt"
)

// cmdstats.go — statistik pemakaian command bot (tabel command_stats di
// data/florian.db). Satu baris per nama command kanonik (alias dihitung ke
// nama yang sama), dipakai .cmdstats. Ditulis dari dispatch command
// (internal/handler/handler_command.go), fail-soft: kalau tabel belum
// init, pencatatan diam-diam dilewati supaya statistik tidak pernah
// membunuh command.

const cmdstatsSchema = `
	CREATE TABLE IF NOT EXISTS command_stats (
		command   TEXT PRIMARY KEY,
		count     INTEGER NOT NULL DEFAULT 0,
		last_used INTEGER NOT NULL DEFAULT (strftime('%s','now'))
	) WITHOUT ROWID;
`

var cmdstatsDB *sql.DB

// InitCommandStatsDB membuka (atau membuat) data/florian.db beserta tabel
// command_stats. Dipanggil sekali di main.go (fail-soft).
func InitCommandStatsDB(path string) error {
	db, err := openSQLite(path)
	if err != nil {
		return fmt.Errorf("gagal membuka florian.db: %w", err)
	}
	if err := applySchema(db, "florian.db", cmdstatsSchema, nil, florianSchemaVersion); err != nil {
		_ = db.Close()
		return err
	}
	cmdstatsDB = db
	return nil
}

// CommandStat adalah satu baris statistik pemakaian command.
type CommandStat struct {
	Command  string
	Count    int64
	LastUsed int64
}

// RecordCommandUse menambah hitungan pemakaian satu command. Fail-soft:
// tabel belum init atau nama kosong = diam.
func RecordCommandUse(ctx context.Context, cmd string) error {
	if cmdstatsDB == nil || cmd == "" {
		return nil
	}
	_, err := cmdstatsDB.ExecContext(ctx, `
		INSERT INTO command_stats (command, count, last_used) VALUES (?, 1, strftime('%s','now'))
		ON CONFLICT(command) DO UPDATE SET count = count + 1, last_used = strftime('%s','now')
	`, cmd)
	return err
}

// TopCommands mengembalikan command terlaris, batas limit baris.
func TopCommands(ctx context.Context, limit int) ([]CommandStat, error) {
	if cmdstatsDB == nil {
		return nil, fmt.Errorf("command_stats belum init")
	}
	if limit <= 0 {
		limit = 15
	}
	rows, err := cmdstatsDB.QueryContext(ctx, `SELECT command, count, last_used FROM command_stats ORDER BY count DESC, command ASC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []CommandStat
	for rows.Next() {
		var e CommandStat
		if err := rows.Scan(&e.Command, &e.Count, &e.LastUsed); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

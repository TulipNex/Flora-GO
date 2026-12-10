package store

import (
	"context"
	"path/filepath"
	"testing"
)

func TestCommandStats(t *testing.T) {
	path := filepath.Join(t.TempDir(), "florian.db")
	if err := InitCommandStatsDB(path); err != nil {
		t.Fatalf("InitCommandStatsDB: %v", err)
	}
	defer cmdstatsDB.Close()
	ctx := context.Background()
	if err := RecordCommandUse(ctx, "menu"); err != nil {
		t.Fatalf("RecordCommandUse: %v", err)
	}
	if err := RecordCommandUse(ctx, "menu"); err != nil {
		t.Fatalf("RecordCommandUse: %v", err)
	}
	if err := RecordCommandUse(ctx, "ping"); err != nil {
		t.Fatalf("RecordCommandUse: %v", err)
	}
	top, err := TopCommands(ctx, 10)
	if err != nil {
		t.Fatalf("TopCommands: %v", err)
	}
	if len(top) != 2 || top[0].Command != "menu" || top[0].Count != 2 || top[1].Command != "ping" || top[1].Count != 1 {
		t.Fatalf("top tidak sesuai: %+v", top)
	}
}

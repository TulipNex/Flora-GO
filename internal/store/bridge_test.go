package store

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/polymorfa/hypermeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
)

// TestCRMRetentionPerChat: cap 1000/grup dan 500/DM ditegakkan per chat;
// chat lain tidak ikut tergeser (beda dari cap global lama).
func TestCRMRetentionPerChat(t *testing.T) {
	dir := t.TempDir()
	if err := InitCRMDB(filepath.Join(dir, "crm.db")); err != nil {
		t.Fatalf("InitCRMDB: %v", err)
	}
	defer CRM().db.Close()
	c := CRM()

	// Isi langsung lewat insertRaw + PruneChat supaya cepat & deterministik
	// (tanpa worker async). Grup dilebihkan 5, DM dilebihkan 5.
	raw, _ := proto.Marshal(&waE2E.Message{Conversation: proto.String("x")})
	for i := 0; i < crmGroupMaxRows+5; i++ {
		if err := c.insertRaw("111@g.us", fmt.Sprintf("G%d", i), "u@s.whatsapp.net", int64(i), raw); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < crmDMMaxRows+5; i++ {
		if err := c.insertRaw("6281@s.whatsapp.net", fmt.Sprintf("D%d", i), "6281@s.whatsapp.net", int64(i), raw); err != nil {
			t.Fatal(err)
		}
	}
	if err := c.Prune(); err != nil {
		t.Fatal(err)
	}
	count := func(chat string) int {
		var n int
		if err := c.db.QueryRow(`SELECT COUNT(*) FROM crm_messages WHERE chat=?`, chat).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := count("111@g.us"); n != crmGroupMaxRows {
		t.Fatalf("grup = %d, mau %d", n, crmGroupMaxRows)
	}
	if n := count("6281@s.whatsapp.net"); n != crmDMMaxRows {
		t.Fatalf("dm = %d, mau %d", n, crmDMMaxRows)
	}
	// Yang tersisa harus yang TERBARU: G0..G4 dan D0..D4 terbuang.
	if _, err := c.LoadByID("G0", "111@g.us"); err == nil {
		t.Fatal("G0 harusnya sudah ter-prune")
	}
	if _, err := c.LoadByID(fmt.Sprintf("G%d", crmGroupMaxRows+4), "111@g.us"); err != nil {
		t.Fatalf("pesan grup terbaru hilang: %v", err)
	}
	if _, err := c.LoadByID("D0", "6281@s.whatsapp.net"); err == nil {
		t.Fatal("D0 harusnya sudah ter-prune")
	}
}

// TestBridgeJobLifecycle: enqueue → claim (pending→sending) → finish sent;
// claim kedua kosong; rate-limit counter menghitung yang terkirim.
func TestBridgeJobLifecycle(t *testing.T) {
	dir := t.TempDir()
	if err := InitBridgeDB(filepath.Join(dir, "florian.db")); err != nil {
		t.Fatalf("InitBridgeDB: %v", err)
	}
	defer Bridge().db.Close()
	b := Bridge()
	ctx := context.Background()

	id, err := b.EnqueueBridgeJob(ctx, "111@g.us", "text", `{"chat":"111@g.us","type":"text","text":"halo"}`)
	if err != nil {
		t.Fatal(err)
	}
	job, err := b.ClaimNextBridgeJob(ctx)
	if err != nil || job == nil {
		t.Fatalf("claim: job=%v err=%v", job, err)
	}
	if job.ID != id || job.Status != BridgeSending || job.Attempts != 1 {
		t.Fatalf("job tak terduga: %+v", job)
	}
	// Antrean kosong sekarang.
	job2, err := b.ClaimNextBridgeJob(ctx)
	if err != nil || job2 != nil {
		t.Fatalf("claim kedua harusnya nil: %v %v", job2, err)
	}
	if err := b.FinishBridgeJob(ctx, id, BridgeSent, "MSGID1", ""); err != nil {
		t.Fatal(err)
	}
	got, err := b.BridgeJobByID(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != BridgeSent || got.MessageID != "MSGID1" {
		t.Fatalf("status akhir salah: %+v", got)
	}
	if n := b.RecentBridgeSends(ctx, 0); n != 1 {
		t.Fatalf("RecentBridgeSends = %d, mau 1", n)
	}
	if _, err := b.BridgeJobByID(ctx, 99999); err == nil {
		t.Fatal("job tak dikenal harusnya error")
	}
}

// TestBridgeStuckSweep: job 'sending' saat Init ditandai failed.
func TestBridgeStuckSweep(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "florian.db")
	if err := OpenBridgeDB(path); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	id, err := Bridge().EnqueueBridgeJob(ctx, "111@g.us", "text", `{}`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Bridge().ClaimNextBridgeJob(ctx); err != nil {
		t.Fatal(err)
	}
	Bridge().db.Close()
	// Init ulang = simulasi restart bot.
	if err := InitBridgeDB(path); err != nil {
		t.Fatal(err)
	}
	defer Bridge().db.Close()
	got, err := Bridge().BridgeJobByID(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != BridgeFailed {
		t.Fatalf("job macet status = %s, mau failed", got.Status)
	}
}

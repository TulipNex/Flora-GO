package userdir

import (
	"context"
	"testing"
	"time"

	"wabot-go/internal/store"

	whatsmeow "github.com/polymorfa/hypermeow"
	"github.com/polymorfa/hypermeow/types"
)

func TestParticipantIdentity(t *testing.T) {
	pt := types.GroupParticipant{
		JID:         types.NewJID("123", types.HiddenUserServer),
		LID:         types.NewJID("123", types.HiddenUserServer),
		PhoneNumber: types.NewJID("6281", types.DefaultUserServer),
		Username:    "alice",
	}
	id := participantIdentity(pt)
	if id.LID != "123" || id.PN != "6281" {
		t.Fatalf("bad identity: %+v", id)
	}
	if id.JID == "" || id.Username != "alice" {
		t.Fatalf("bad jid/username: %+v", id)
	}
	_ = whatsmeow.ErrClientIsNil
}

func TestDBPushName(t *testing.T) {
	m := map[string]string{"111": "Alice", "6281": "AlicePN"}
	if got := dbPushName(m, store.UserIdentity{LID: "111", PN: "6281"}); got != "Alice" {
		t.Fatalf("LID menang: %q", got)
	}
	if got := dbPushName(m, store.UserIdentity{PN: "6281"}); got != "AlicePN" {
		t.Fatalf("PN: %q", got)
	}
	if got := dbPushName(m, store.UserIdentity{LID: "999"}); got != "" {
		t.Fatalf("tidak ada: %q", got)
	}
}

func TestBuildPhotoJobs(t *testing.T) {
	now := int64(1000000)
	opt := SyncOptions{MaxPhotos: 2, PhotoTTL: 7 * 24 * time.Hour}
	members := []store.GroupMember{
		{UserID: 1, PN: "6281", LID: "111"},
		{UserID: 2, PN: "6282", LID: "222"},
		{UserID: 3, PN: "6283", LID: "333"},
		{UserID: 4, PN: "6284"}, // tanpa user di map
	}
	byID := map[int64]*store.UserRecord{
		1: {ID: 1, PPStatus: "ok", PPAt: now - 100},       // TTL masih berlaku -> skip
		2: {ID: 2, PPStatus: "ok", PPAt: now - 8*24*3600}, // TTL habis -> job
		3: {ID: 3, PPStatus: "none"},                      // job
	}
	jobs, skipped := buildPhotoJobs(members, byID, opt, now)
	if skipped != 1 {
		t.Fatalf("skipped harus 1 (TTL user 1), dapat %d", skipped)
	}
	if len(jobs) != 2 {
		t.Fatalf("jobs harus 2 (MaxPhotos), dapat %d", len(jobs))
	}
	if jobs[0].u.ID != 2 || jobs[1].u.ID != 3 {
		t.Fatalf("jobs salah: %+v", jobs)
	}
	if jobs[0].jid.User != "222" || jobs[1].jid.User != "333" {
		t.Fatalf("jid job harus LID: %+v", jobs)
	}
	// ForcePhoto mengabaikan TTL.
	opt.ForcePhoto = true
	opt.MaxPhotos = 10
	jobs, skipped = buildPhotoJobs(members, byID, opt, now)
	if skipped != 0 || len(jobs) != 3 { // user 4 tidak ada di map -> dilewati
		t.Fatalf("force: skipped=%d jobs=%d, mau 0 dan 3", skipped, len(jobs))
	}
}

func TestPhotoPacer(t *testing.T) {
	p := &photoPacer{gap: 100 * time.Millisecond}
	ctx := context.Background()
	start := time.Now()
	p.wait(ctx) // pertama langsung
	p.wait(ctx) // +100ms
	p.wait(ctx) // +100ms
	el := time.Since(start)
	if el < 190*time.Millisecond {
		t.Fatalf("pacer terlalu cepat: %v", el)
	}
	if el > 5*time.Second {
		t.Fatalf("pacer terlalu lambat: %v", el)
	}
}

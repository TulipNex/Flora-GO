package store

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestFindGroupMembersByTokens(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "group.db")
	if err := InitGroupDB(path); err != nil {
		t.Fatal(err)
	}
	defer Groups().db.Close()
	defer func() { _ = os.Remove(path) }()
	g := Groups()
	ctx := context.Background()
	chat := "120@g.us"
	if err := g.UpsertGroupMember(ctx, GroupMember{ChatJID: chat, UserID: 1, PN: "6281", LID: "111", PushName: "A", Present: true}); err != nil {
		t.Fatal(err)
	}
	if err := g.UpsertGroupMember(ctx, GroupMember{ChatJID: chat, UserID: 2, PN: "6282", PushName: "B", Present: true}); err != nil {
		t.Fatal(err)
	}
	if err := g.UpsertGroupMember(ctx, GroupMember{ChatJID: chat, UserID: 3, LID: "333", PushName: "C", Present: true}); err != nil {
		t.Fatal(err)
	}
	m, err := g.FindGroupMembersByTokens(ctx, chat, []string{"6281", "333", "6282", "tidak-ada", "1", "6281"})
	if err != nil {
		t.Fatal(err)
	}
	if m["6281"] == nil || m["6281"].UserID != 1 {
		t.Fatalf("token 6281 salah: %+v", m["6281"])
	}
	if m["111"] == nil || m["111"].UserID != 1 {
		t.Fatalf("token LID 111 salah")
	}
	if m["1"] == nil || m["1"].UserID != 1 {
		t.Fatalf("token user_id 1 salah")
	}
	if m["333"] == nil || m["333"].UserID != 3 {
		t.Fatalf("token 333 salah")
	}
	if m["6282"] == nil || m["6282"].UserID != 2 {
		t.Fatalf("token 6282 salah")
	}
	if _, ok := m["tidak-ada"]; ok {
		t.Fatalf("token tidak-ada seharusnya tidak ada di map")
	}
	// Grup lain tidak bocor.
	m2, err := g.FindGroupMembersByTokens(ctx, "999@g.us", []string{"6281"})
	if err != nil || len(m2) != 0 {
		t.Fatalf("grup lain harus kosong: %v %v", m2, err)
	}
	// Token kosong = map kosong, tanpa error.
	m3, err := g.FindGroupMembersByTokens(ctx, chat, nil)
	if err != nil || len(m3) != 0 {
		t.Fatalf("token kosong harus kosong: %v %v", m3, err)
	}
}

func TestFindUsersBatch(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "users.db")
	if err := InitUsersDB(path); err != nil {
		t.Fatal(err)
	}
	defer Users().db.Close()
	defer func() { _ = os.Remove(path) }()
	u := Users()
	ctx := context.Background()
	id1, err := u.UpsertUserIdentity(ctx, UserIdentity{LID: "1001", PN: "6281", PushName: "Alice"})
	if err != nil {
		t.Fatal(err)
	}
	id2, err := u.UpsertUserIdentity(ctx, UserIdentity{LID: "1002", PN: "6282", PushName: "Bob"})
	if err != nil {
		t.Fatal(err)
	}
	// FindUsersByPNs (duplikat + tidak ada ikut).
	byPN, err := u.FindUsersByPNs(ctx, []string{"6281", "6282", "6289", "6281"})
	if err != nil {
		t.Fatal(err)
	}
	if len(byPN) != 2 || byPN["6281"] == nil || byPN["6281"].LID != "1001" || byPN["6282"] == nil || byPN["6282"].LID != "1002" {
		t.Fatalf("FindUsersByPNs salah: %+v", byPN)
	}
	if _, ok := byPN["6289"]; ok {
		t.Fatalf("6289 seharusnya tidak ada")
	}
	// GetUsersByIDs (duplikat + id asing ikut).
	byID, err := u.GetUsersByIDs(ctx, []int64{id1, id2, id1, 99999})
	if err != nil {
		t.Fatal(err)
	}
	if len(byID) != 2 || byID[id1] == nil || byID[id1].PN != "6281" || byID[id2] == nil || byID[id2].PN != "6282" {
		t.Fatalf("GetUsersByIDs salah: %+v", byID)
	}
	// FindUsersByKeys (LID + PN).
	byKey, err := u.FindUsersByKeys(ctx, []string{"1001", "6282", "tidak-ada"})
	if err != nil {
		t.Fatal(err)
	}
	if byKey["1001"] == nil || byKey["1001"].PN != "6281" {
		t.Fatalf("key LID 1001 salah: %+v", byKey["1001"])
	}
	if byKey["6282"] == nil || byKey["6282"].LID != "1002" {
		t.Fatalf("key PN 6282 salah")
	}
	if _, ok := byKey["tidak-ada"]; ok {
		t.Fatalf("tidak-ada seharusnya tidak ada")
	}
	// FindUsersByKeys (JID tersimpan).
	rec1, err := u.GetUser(ctx, id1)
	if err != nil {
		t.Fatal(err)
	}
	if rec1.JID != "" {
		byJID, err := u.FindUsersByKeys(ctx, []string{rec1.JID})
		if err != nil {
			t.Fatal(err)
		}
		if byJID[rec1.JID] == nil || byJID[rec1.JID].ID != id1 {
			t.Fatalf("key JID %q salah: %+v", rec1.JID, byJID)
		}
	}
}

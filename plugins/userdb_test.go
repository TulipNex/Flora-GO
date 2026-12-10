package plugins

import (
	"strings"
	"testing"
)

func TestUserDBUsageFormat(t *testing.T) {
	help := userdbUsage()
	if !strings.Contains(help, "*Direktori user*") {
		t.Fatalf("userdbUsage title mismatch: %q", help)
	}
	if !strings.Contains(help, "`Sync`\nFormat :\n- .userdb sync <id|user>\n- .userdb syncpp <id|user>") {
		t.Fatalf("userdbUsage sync format mismatch: %q", help)
	}
	if !strings.Contains(help, "sync   : simpan identitas") || !strings.Contains(help, "syncpp : simpan foto") {
		t.Fatalf("userdbUsage sync params mismatch: %q", help)
	}
	if !strings.Contains(help, "`Lainnya`\nFormat :") {
		t.Fatalf("userdbUsage lainnya format mismatch: %q", help)
	}
	if !strings.Contains(help, "status : progres sinkronisasi") || !strings.Contains(help, "info   : profil detail") {
		t.Fatalf("userdbUsage lainnya params mismatch: %q", help)
	}
}

func TestUserDBSyncSummaryHierarchy(t *testing.T) {
	got := userdbSubBlock("Member", [][2]string{
		{"Total", "150"},
		{"Baru", "12"},
		{"Update", "138"},
		{"Keluar", "0"},
	})
	want := "- *Member*\n```  - Total  : 150\n  - Baru   : 12\n  - Update : 138\n  - Keluar : 0```"
	if got != want {
		t.Fatalf("userdbSubBlock mismatch.\nGot:\n%s\nWant:\n%s", got, want)
	}
}

func TestTryStartSyncAllGuard(t *testing.T) {
	defer func() {
		syncAllMu.Lock()
		syncAllCurrent = nil
		syncAllMu.Unlock()
	}()
	st, ok := tryStartSyncAll("tes", 2)
	if !ok || st == nil {
		t.Fatalf("start pertama harus ok")
	}
	if _, ok := tryStartSyncAll("tes2", 1); ok {
		t.Fatalf("start kedua saat berjalan harus ditolak")
	}
	st.mu.Lock()
	st.Done = true
	st.mu.Unlock()
	if _, ok := tryStartSyncAll("tes3", 1); !ok {
		t.Fatalf("start setelah selesai harus ok")
	}
}

func TestUserDBUsageHasSyncAll(t *testing.T) {
	help := userdbUsage()
	if !strings.Contains(help, ".userdb syncall") || !strings.Contains(help, "syncall: semua grup") {
		t.Fatalf("usage harus mendokumentasikan syncall: %q", help)
	}
	if !strings.Contains(help, ".userdb sync <id1> <id2> ...") {
		t.Fatalf("usage harus mendokumentasikan multi-grup: %q", help)
	}
}

package userdir

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"sort"
	"sync"
	"time"

	"wabot-go/internal/external"
	"wabot-go/internal/identity"
	"wabot-go/internal/logfmt"
	"wabot-go/internal/messaging"
	"wabot-go/internal/store"

	whatsmeow "github.com/polymorfa/hypermeow"
	"github.com/polymorfa/hypermeow/types"
)

// SyncOptions mengatur satu proses sync per grup.
type SyncOptions struct {
	Chat       types.JID
	WithPhotos bool
	MaxPhotos  int
	ForcePhoto bool
	PhotoTTL   time.Duration
	Delay      time.Duration
	// PhotoWorkers = jumlah worker paralel untuk ambil foto (0 = 4).
	// Delay dipakai sebagai jeda minimum antar panggilan info foto
	// (dibagi semua worker), bukan jeda per worker.
	PhotoWorkers int
}

// SyncResult adalah ringkasan hasil sync.
type SyncResult struct {
	Members       int
	NewUsers      int
	UpdatedUsers  int
	Absent        int
	PhotosFetched int
	PhotosSkipped int
	PhotosFailed  int
	Duration      time.Duration
}

// Sync menarik metadata grup + identitas user + (opsional) foto profil.
// Tidak menyentuh pesan; hanya baca GroupInfo + contacts + (opt) PP.
func Sync(ctx context.Context, client *whatsmeow.Client, users *store.UsersDB, gdb *store.GroupDB, opt SyncOptions) (SyncResult, error) {
	start := time.Now()
	res := SyncResult{}
	if users == nil {
		return res, fmt.Errorf("florian.db mati")
	}
	if gdb == nil {
		return res, fmt.Errorf("florian.db mati")
	}
	if client == nil {
		return res, fmt.Errorf("client nil")
	}
	if opt.Chat.IsEmpty() {
		return res, fmt.Errorf("chat kosong")
	}
	if opt.MaxPhotos <= 0 {
		opt.MaxPhotos = 300
	}
	if opt.PhotoTTL <= 0 {
		opt.PhotoTTL = 7 * 24 * time.Hour
	}
	if opt.Delay <= 0 {
		opt.Delay = 350 * time.Millisecond
	}

	info, err := client.GetGroupInfo(ctx, opt.Chat)
	if err != nil {
		return res, fmt.Errorf("gagal ambil info grup: %w", err)
	}

	now := time.Now().Unix()
	type item struct {
		pt    types.GroupParticipant
		ident store.UserIdentity
	}
	items := make([]item, 0, len(info.Participants))
	identities := make([]store.UserIdentity, 0, len(info.Participants))

	// Muat pushname yang sudah tersimpan (satu query batch) supaya peserta
	// yang sudah dikenal tidak perlu dibaca dari contacts lagi. Catatan:
	// pushname di DB menang atas contacts — perubahan pushname di WhatsApp
	// baru terambil untuk user yang belum ada di DB (atau via sync per user,
	// yang selalu baca contacts).
	idents := make([]store.UserIdentity, 0, len(info.Participants))
	keys := make([]string, 0, len(info.Participants)*3)
	for _, pt := range info.Participants {
		ident := participantIdentity(pt)
		idents = append(idents, ident)
		for _, k := range []string{ident.LID, ident.PN, ident.JID} {
			if k != "" {
				keys = append(keys, k)
			}
		}
	}
	dbPush := map[string]string{}
	if len(keys) > 0 {
		if recs, err := users.FindUsersByKeys(ctx, keys); err == nil {
			for k, r := range recs {
				if r != nil && r.PushName != "" {
					dbPush[k] = r.PushName
				}
			}
		}
	}

	for i, pt := range info.Participants {
		ident := idents[i]
		// Pushname: DB dulu, baru contacts (best-effort), terakhir DisplayName.
		if pn := dbPushName(dbPush, ident); pn != "" {
			ident.PushName = pn
		} else if push := contactPushName(client, ctx, ident); push != "" {
			ident.PushName = push
		}
		if ident.PushName == "" && pt.DisplayName != "" {
			ident.PushName = pt.DisplayName
		}
		items = append(items, item{pt: pt, ident: ident})
		identities = append(identities, ident)
	}

	results, err := users.UpsertUserIdentitiesBatch(ctx, identities)
	if err != nil {
		logfmt.Warn("userdir: gagal batch upsert identities (%d user): %v\n", len(identities), err)
		return res, fmt.Errorf("gagal simpan identitas anggota: %w", err)
	}

	presentIDs := make([]int64, 0, len(results))
	membersBatch := make([]store.GroupMember, 0, len(results))

	for i, r := range results {
		it := items[i]
		if r.IsNew {
			res.NewUsers++
		} else {
			res.UpdatedUsers++
		}

		// Snapshot roster.
		membersBatch = append(membersBatch, store.GroupMember{
			ChatJID:      opt.Chat.String(),
			UserID:       r.ID,
			JID:          it.pt.JID.String(),
			LID:          it.ident.LID,
			PN:           it.ident.PN,
			PushName:     it.ident.PushName,
			IsAdmin:      it.pt.IsAdmin,
			IsSuperAdmin: it.pt.IsSuperAdmin,
			Present:      true,
			LastSeen:     now,
		})
		presentIDs = append(presentIDs, r.ID)
		res.Members++
	}

	if err := gdb.UpsertGroupMembersBatch(ctx, membersBatch); err != nil {
		logfmt.Warn("userdir: gagal batch upsert %d members: %v\n", len(membersBatch), err)
	}

	// Tandai yang keluar.
	before, _ := gdb.CountGroupMembers(ctx, opt.Chat.String(), true)
	if err := gdb.MarkGroupMembersAbsent(ctx, opt.Chat.String(), presentIDs, now); err != nil {
		logfmt.Warn("userdir: gagal tandai absent: %v\n", err)
	}
	after, _ := gdb.CountGroupMembers(ctx, opt.Chat.String(), true)
	if before > after {
		res.Absent = before - after
	}

	// Pass foto (opsional).
	if opt.WithPhotos {
		fetched, skipped, failed := syncPhotos(ctx, client, users, gdb, opt, now)
		res.PhotosFetched = fetched
		res.PhotosSkipped = skipped
		res.PhotosFailed = failed
	}

	res.Duration = time.Since(start)
	return res, nil
}

func participantIdentity(pt types.GroupParticipant) store.UserIdentity {
	ident := store.UserIdentity{Username: pt.Username}
	lid := ""
	pn := ""
	if !pt.LID.IsEmpty() {
		lid = pt.LID.User
	}
	if !pt.PhoneNumber.IsEmpty() {
		pn = pt.PhoneNumber.User
	}
	if lid == "" && pn == "" {
		n := identity.Normalize(pt.JID)
		switch n.Server {
		case types.HiddenUserServer:
			lid = n.User
		case types.DefaultUserServer:
			pn = n.User
		}
	}
	ident.LID = lid
	ident.PN = pn
	ident.JID = pt.JID.String()
	return ident
}

func contactPushName(client *whatsmeow.Client, ctx context.Context, ident store.UserIdentity) string {
	candidates := []types.JID{}
	if ident.PN != "" {
		candidates = append(candidates, types.NewJID(ident.PN, types.DefaultUserServer))
	}
	if ident.LID != "" {
		candidates = append(candidates, types.NewJID(ident.LID, types.HiddenUserServer))
	}
	for _, j := range candidates {
		if client.Store == nil || client.Store.Contacts == nil {
			break
		}
		c, err := client.Store.Contacts.GetContact(ctx, j)
		if err != nil || !c.Found {
			continue
		}
		switch {
		case c.PushName != "":
			return c.PushName
		case c.FullName != "":
			return c.FullName
		case c.FirstName != "":
			return c.FirstName
		}
	}
	return ""
}

// dbPushName mengambil pushname tersimpan untuk satu identitas (cocokkan
// LID, lalu PN, lalu JID). "" bila belum ada di DB.
func dbPushName(m map[string]string, ident store.UserIdentity) string {
	for _, k := range []string{ident.LID, ident.PN, ident.JID} {
		if k != "" {
			if v, ok := m[k]; ok {
				return v
			}
		}
	}
	return ""
}

// photoJob adalah satu percobaan ambil foto.
type photoJob struct {
	m   store.GroupMember
	u   *store.UserRecord
	jid types.JID
}

// photoPacer menjaga jeda minimum antar panggilan GetProfilePictureInfo,
// dipakai bersama semua worker supaya N worker tidak jadi N kali laju.
// Download CDN-nya sendiri tidak dijeda (paralel penuh).
type photoPacer struct {
	mu   sync.Mutex
	last time.Time
	gap  time.Duration
}

func (p *photoPacer) wait(ctx context.Context) {
	p.mu.Lock()
	d := time.Until(p.last.Add(p.gap))
	if d > 0 {
		p.last = p.last.Add(p.gap)
		p.mu.Unlock()
		select {
		case <-time.After(d):
		case <-ctx.Done():
		}
		return
	}
	p.last = time.Now()
	p.mu.Unlock()
}

// buildPhotoJobs menyiapkan daftar percobaan foto (murni, tanpa I/O):
// urutkan member, terapkan TTL skip + batas MaxPhotos. Member yang user-nya
// tidak ketemu atau tanpa JID dilewati tanpa memakai slot.
func buildPhotoJobs(members []store.GroupMember, byID map[int64]*store.UserRecord, opt SyncOptions, now int64) (jobs []photoJob, skipped int) {
	count := 0
	for _, m := range members {
		if count >= opt.MaxPhotos {
			break
		}
		u, ok := byID[m.UserID]
		if !ok || u == nil {
			continue
		}
		// TTL skip.
		if !opt.ForcePhoto && u.PPStatus == "ok" && u.PPAt > 0 && now-u.PPAt < int64(opt.PhotoTTL.Seconds()) {
			skipped++
			continue
		}
		jid := types.JID{}
		if m.LID != "" {
			jid = types.NewJID(m.LID, types.HiddenUserServer)
		} else if m.PN != "" {
			jid = types.NewJID(m.PN, types.DefaultUserServer)
		} else if m.JID != "" {
			if parsed, err := types.ParseJID(m.JID); err == nil {
				jid = parsed
			}
		}
		if jid.IsEmpty() {
			continue
		}
		count++
		jobs = append(jobs, photoJob{m: m, u: u, jid: jid})
	}
	return jobs, skipped
}

func syncPhotos(ctx context.Context, client *whatsmeow.Client, users *store.UsersDB, gdb *store.GroupDB, opt SyncOptions, now int64) (int, int, int) {
	fetched, skipped, failed := 0, 0, 0
	members, err := gdb.ListGroupMembers(ctx, opt.Chat.String(), true, 0, 0)
	if err != nil {
		logfmt.Warn("userdir: gagal list member untuk foto: %v\n", err)
		return fetched, skipped, failed
	}
	// Urutkan agar deterministik (PN lalu LID).
	sort.Slice(members, func(i, j int) bool {
		if members[i].PN != members[j].PN {
			return members[i].PN < members[j].PN
		}
		return members[i].LID < members[j].LID
	})
	// Muat semua user sekaligus (satu query), bukan GetUser per member.
	ids := make([]int64, 0, len(members))
	for _, m := range members {
		ids = append(ids, m.UserID)
	}
	byID := map[int64]*store.UserRecord{}
	if len(ids) > 0 {
		if loaded, err := users.GetUsersByIDs(ctx, ids); err == nil {
			byID = loaded
		} else {
			logfmt.Warn("userdir: gagal batch muat user untuk foto: %v\n", err)
		}
	}
	jobs, skipped := buildPhotoJobs(members, byID, opt, now)
	if len(jobs) == 0 {
		return fetched, skipped, failed
	}
	workers := opt.PhotoWorkers
	if workers <= 0 {
		workers = 4
	}
	if workers > len(jobs) {
		workers = len(jobs)
	}
	pacer := &photoPacer{gap: opt.Delay}
	jobCh := make(chan photoJob)
	var mu sync.Mutex
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for job := range jobCh {
				f, sk, fa := fetchOnePhoto(ctx, client, users, job, pacer, now)
				mu.Lock()
				fetched += f
				skipped += sk
				failed += fa
				mu.Unlock()
			}
		}()
	}
	for _, job := range jobs {
		select {
		case jobCh <- job:
		case <-ctx.Done():
			close(jobCh)
			wg.Wait()
			return fetched, skipped, failed
		}
	}
	close(jobCh)
	wg.Wait()
	return fetched, skipped, failed
}

// fetchOnePhoto menjalankan satu percobaan ambil foto: info PP (dijeda
// pacer), unduh, normalisasi, tulis atomik, simpan metadata. Balikan
// (fetched, skipped, failed) masing-masing 0/1.
func fetchOnePhoto(ctx context.Context, client *whatsmeow.Client, users *store.UsersDB, job photoJob, pacer *photoPacer, now int64) (int, int, int) {
	u := job.u
	jid := job.jid
	pacer.wait(ctx)
	info, err := client.GetProfilePictureInfo(ctx, jid, &whatsmeow.GetProfilePictureParams{ExistingID: u.PPID})
	if err != nil {
		if err == whatsmeow.ErrProfilePictureNotSet {
			_ = users.SetUserPhoto(ctx, u.ID, "none", "", "", "", 0, now)
			if u.PPPath != "" {
				_ = removeFile(u.PPPath)
			}
		} else if err == whatsmeow.ErrProfilePictureUnauthorized {
			_ = users.SetUserPhoto(ctx, u.ID, "hidden", "", "", "", 0, now)
		} else {
			_ = users.SetUserPhoto(ctx, u.ID, "error", u.PPID, u.PPSha, u.PPPath, u.PPBytes, now)
			logfmt.Warn("userdir: pp %s gagal: %v\n", jid.String(), err)
		}
		return 0, 0, 1
	}
	if info == nil {
		// Tidak berubah.
		_ = users.SetUserPhoto(ctx, u.ID, u.PPStatus, u.PPID, u.PPSha, u.PPPath, u.PPBytes, now)
		return 0, 1, 0
	}
	if info.URL == "" {
		_ = users.SetUserPhoto(ctx, u.ID, "none", info.ID, "", "", 0, now)
		if u.PPPath != "" {
			_ = removeFile(u.PPPath)
		}
		return 0, 1, 0
	}
	data, err := external.DownloadBytes(ctx, info.URL)
	if err != nil {
		data, err = external.DownloadBytesIPv4(ctx, info.URL)
	}
	if err != nil || len(data) == 0 || len(data) > 8<<20 {
		_ = users.SetUserPhoto(ctx, u.ID, "error", info.ID, u.PPSha, u.PPPath, u.PPBytes, now)
		logfmt.Warn("userdir: unduh pp %s gagal: %v\n", jid.String(), err)
		return 0, 0, 1
	}
	normalized := messaging.HeaderJPEG(data, 640, 85)
	if len(normalized) == 0 {
		_ = users.SetUserPhoto(ctx, u.ID, "error", info.ID, u.PPSha, u.PPPath, u.PPBytes, now)
		return 0, 0, 1
	}
	sha := sha256Hex(normalized)
	path := "data/pp/" + sha + ".jpg"
	if err := writeFileAtomic(path, normalized); err != nil {
		logfmt.Warn("userdir: tulis pp %s gagal: %v\n", jid.String(), err)
		return 0, 0, 1
	}
	if u.PPSha != "" && u.PPSha != sha && u.PPPath != "" {
		_ = removeFile(u.PPPath)
	}
	if err := users.SetUserPhoto(ctx, u.ID, "ok", info.ID, sha, path, len(normalized), now); err != nil {
		logfmt.Warn("userdir: simpan metadata pp %s gagal: %v\n", jid.String(), err)
		return 0, 0, 1
	}
	return 1, 0, 0
}

// --- helpers kecil ---

func sha256Hex(b []byte) string {
	// gunakan crypto/sha256
	h := sha256.Sum256(b)
	return fmt.Sprintf("%x", h[:])
}

func writeFileAtomic(path string, data []byte) error {
	if err := ensureDir("data/pp"); err != nil {
		return err
	}
	// Tmp unik per panggilan: worker paralel bisa menulis sha yang sama.
	f, err := os.CreateTemp("data/pp", ".pp-*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func removeFile(path string) error {
	return os.Remove(path)
}

func ensureDir(dir string) error {
	return os.MkdirAll(dir, 0755)
}

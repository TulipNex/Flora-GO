package plugins

import (
	"context"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"wabot-go/internal/logfmt"
	"wabot-go/internal/messaging"
	"wabot-go/internal/store"
	"wabot-go/internal/userdir"

	whatsmeow "github.com/polymorfa/hypermeow"
	"github.com/polymorfa/hypermeow/proto/waE2E"
	"github.com/polymorfa/hypermeow/types"
	"google.golang.org/protobuf/proto"
)

func init() {
	registerPlugin(RegisterUserDB)
}

// RegisterUserDB mendaftarkan command ".userdb" (alias: .udb) — owner-only.
func RegisterUserDB(r *Registry) {
	r.Register(Command{
		Name:        "userdb",
		Aliases:     []string{"udb"},
		Description: "Direktori user per grup (owner). .userdb sync|syncpp|status|info|stats|prune",
		Category:    CategoryOwner,
		Handler:     handleUserDB,
	})
}

func userdbUsage() string {
	var sb strings.Builder
	sb.WriteString(Title("Direktori user") + "\n\n")
	sb.WriteString("`Sync`\nFormat :\n- .userdb sync <id|user>\n- .userdb syncpp <id|user>\n- .userdb sync <id1> <id2> ...\n- .userdb syncall\nContoh : .userdb sync 001\n\n")
	sb.WriteString(Code(
		"sync   : simpan identitas",
		"syncpp : simpan foto",
		"syncall: semua grup (identitas + foto)",
	) + "\n\n")
	sb.WriteString("`Lainnya`\nFormat :\n- .userdb status\n- .userdb info <user>\n- .userdb stats\n- .userdb prune\n\n")
	sb.WriteString(Code(
		"status : progres sinkronisasi",
		"info   : profil detail",
		"stats  : statistik data",
		"prune  : pangkas cache",
	) + "\n\n")
	sb.WriteString(Hint("ID grup lihat di .listgrup. Target: @mention, reply, nomor HP, atau JID."))
	return sb.String()
}

type userdirSyncState struct {
	Label   string
	Started time.Time
	End     time.Time
	Done    bool
	Err     error
	Result  userdir.SyncResult
	mu      sync.Mutex
}

var (
	userdirSyncMu sync.Mutex
	userdirSyncs  = map[string]*userdirSyncState{}
)

func handleUserDB(ctx context.Context, mctx *store.MessageContext) error {
	if msg := requireOwner(mctx); msg != "" {
		return store.ReplyText(ctx, mctx, msg)
	}
	raw := strings.TrimSpace(mctx.RawArgs)
	if raw == "" {
		return store.ReplyText(ctx, mctx, userdbUsage())
	}
	fields := strings.Fields(raw)
	sub := strings.ToLower(fields[0])
	rest := strings.TrimSpace(raw[len(fields[0]):])

	switch sub {
	case "sync":
		return userdbSync(ctx, mctx, rest, false)
	case "syncpp":
		return userdbSync(ctx, mctx, rest, true)
	case "syncall", "syncsemua":
		return userdbSyncAll(ctx, mctx)
	case "status":
		return userdbStatus(ctx, mctx)
	case "info":
		return userdbInfo(ctx, mctx, rest)
	case "stats":
		return userdbStats(ctx, mctx)
	case "prune":
		return userdbPrune(ctx, mctx, rest)
	default:
		return store.ReplyText(ctx, mctx, userdbUsage())
	}
}

// --- sync ---

func userdbSync(ctx context.Context, mctx *store.MessageContext, rest string, withPhotos bool) error {
	users := store.Users()
	if users == nil {
		return store.ReplyText(ctx, mctx, "florian.db mati.")
	}
	gdb := store.GroupsFor(mctx.Client)

	// Tanpa argumen: di grup = grup itu sendiri.
	if strings.TrimSpace(rest) == "" {
		if !mctx.IsGroup() {
			return store.ReplyText(ctx, mctx, "Sebutkan ID grup atau target user.\n\n"+userdbUsage())
		}
		rest = mctx.Chat.String()
	}

	// Beberapa ID grup sekaligus (identitas saja, jalan di background):
	// ".userdb sync 001 002". Hanya bila SEMUA token berupa ID grup valid;
	// kalau tidak, jatuh ke jalur lama (satu grup / satu user).
	if !withPhotos {
		if groups, ok := userdbResolveGroupIDs(ctx, mctx, rest); ok && len(groups) > 1 {
			st, started := tryStartSyncAll(fmt.Sprintf("sync %d grup", len(groups)), len(groups))
			if !started {
				return store.ReplyText(ctx, mctx, "Sync semua grup sedang berjalan. Cek .userdb status.")
			}
			_ = store.ReplyText(ctx, mctx, fmt.Sprintf("Sync %d grup dimulai (identitas saja). Progres: .userdb status", len(groups)))
			go userdbRunSyncAll(mctx.Client, mctx.Chat, st, groups, false)
			return nil
		}
	}

	// Coba resolve sebagai grup (1-4 digit / ID).
	if gid, chatJID, isGroup, err := userdbResolveGroupID(ctx, mctx, rest); err == nil && isGroup {
		// Verifikasi joined.
		entry, _ := gdb.GroupIDBySeq(ctx, gid)
		if entry == nil || !entry.Present {
			return store.ReplyText(ctx, mctx, fmt.Sprintf("ID grup %03d tidak dikenal / bot sudah keluar. Jalankan .listgrup.", gid))
		}
		chat, err := types.ParseJID(chatJID)
		if err != nil {
			return store.ReplyText(ctx, mctx, "JID grup tidak valid.")
		}
		label := fmt.Sprintf("[%03d] %s", gid, entry.Name)

		if !withPhotos {
			res, err := userdir.Sync(ctx, mctx.Client, users, gdb, userdir.SyncOptions{
				Chat:       chat,
				WithPhotos: false,
				MaxPhotos:  300,
				PhotoTTL:   7 * 24 * time.Hour,
				Delay:      350 * time.Millisecond,
			})
			if err != nil {
				return store.ReplyText(ctx, mctx, Fail(fmt.Sprintf("Gagal sync %s", label), err))
			}
			return store.ReplyText(ctx, mctx, fmt.Sprintf("*Sync %s Selesai*\n\n%s", label, userdbSyncSummary(res)))
		}

		// Async dengan foto.
		origin := mctx.Chat
		state := &userdirSyncState{Label: label, Started: time.Now()}
		userdirSyncMu.Lock()
		userdirSyncs[chat.String()] = state
		userdirSyncMu.Unlock()

		_ = store.ReplyText(ctx, mctx, fmt.Sprintf("Sync foto %s dimulai (max 300). Progres: .userdb status", label))

		go userdbSyncAsyncGroup(mctx.Client, origin, chat, label, state)
		return nil
	}

	// Bukan grup → user target.
	jid, err := userdbResolveUserTarget(mctx, rest)
	if err != nil {
		return store.ReplyText(ctx, mctx, err.Error())
	}
	if withPhotos {
		res, err := userdir.SyncUser(ctx, mctx.Client, users, gdb, userdir.UserSyncOptions{
			Chat:       types.JID{},
			Target:     jid,
			WithPhoto:  true,
			ForcePhoto: true,
		})
		if err != nil {
			return store.ReplyText(ctx, mctx, Fail(fmt.Sprintf("Gagal syncpp %s", jid.String()), err))
		}
		return store.ReplyText(ctx, mctx, userdbUserSummary(res))
	}
	res, err := userdir.SyncUser(ctx, mctx.Client, users, gdb, userdir.UserSyncOptions{
		Chat:      types.JID{},
		Target:    jid,
		WithPhoto: false,
	})
	if err != nil {
		return store.ReplyText(ctx, mctx, Fail(fmt.Sprintf("Gagal sync %s", jid.String()), err))
	}
	return store.ReplyText(ctx, mctx, userdbUserSummary(res))
}

func userdbSubBlock(title string, items [][2]string) string {
	maxKey := 0
	for _, it := range items {
		if l := len(it[0]); l > maxKey {
			maxKey = l
		}
	}
	var sb strings.Builder
	sb.WriteString("- *" + title + "*\n```")
	for i, it := range items {
		pad := strings.Repeat(" ", maxKey-len(it[0]))
		if i > 0 {
			sb.WriteString("\n")
		}
		sb.WriteString("  - " + it[0] + pad + " : " + it[1])
	}
	sb.WriteString("```")
	return sb.String()
}

func userdbSyncSummary(res userdir.SyncResult) string {
	dur := res.Duration.Round(time.Second).String()
	var sb strings.Builder
	sb.WriteString("`Hasil`\n")
	sb.WriteString(userdbSubBlock("Member", [][2]string{
		{"Total", strconv.Itoa(res.Members)},
		{"Baru", strconv.Itoa(res.NewUsers)},
		{"Update", strconv.Itoa(res.UpdatedUsers)},
		{"Keluar", strconv.Itoa(res.Absent)},
	}) + "\n")
	sb.WriteString(userdbSubBlock("Foto", [][2]string{
		{"Diambil", strconv.Itoa(res.PhotosFetched)},
		{"Dilewati", strconv.Itoa(res.PhotosSkipped)},
		{"Gagal", strconv.Itoa(res.PhotosFailed)},
	}) + "\n")
	sb.WriteString(userdbSubBlock("Waktu", [][2]string{
		{"Durasi", dur},
	}))
	return sb.String()
}

func userdbUserSummary(res userdir.UserSyncResult) string {
	pp := res.PPStatus
	if pp == "" {
		pp = "-"
	}
	member := "bukan member"
	if res.IsMember {
		member = "member"
		if res.IsSuper {
			member = "superadmin"
		} else if res.IsAdmin {
			member = "admin"
		}
	}
	rows := []string{
		"- JID      : " + res.JID,
		"- LID      : " + valueOrDash(res.LID),
		"- PN       : " + valueOrDash(res.PN),
		"- Pushname : " + valueOrDash(res.PushName),
		"- Nama     : " + valueOrDash(res.FullName),
		"- Username : " + valueOrDash(res.Username),
		"- Foto     : " + pp,
		"- Anggota  : " + member,
	}
	return Title("Profil User") + "\n\n" + Code(rows...)
}

// --- resolve group id ---

func userdbResolveGroupID(ctx context.Context, mctx *store.MessageContext, rest string) (int, string, bool, error) {
	gdb := store.GroupsFor(mctx.Client)

	tok := strings.TrimSpace(rest)
	if flds := strings.Fields(tok); len(flds) > 0 {
		tok = flds[0]
	}
	tok = strings.Trim(tok, "[]")
	n, err := strconv.Atoi(tok)
	if err != nil || n < 1 || n > 9999 {
		return 0, "", false, fmt.Errorf("bukan id grup")
	}

	// pastikan indeks ada
	groups, err := mctx.Client.GetJoinedGroups(ctx)
	if err == nil && len(groups) > 0 {
		present := make([]string, 0, len(groups))
		for _, g := range groups {
			name := g.Name
			if name == "" {
				name = "(tanpa nama)"
			}
			if _, err := gdb.UpsertGroupID(ctx, g.JID.String(), name); err != nil {
				logfmt.Warn("userdb: gagal indeks %s: %v\n", g.JID.String(), err)
			}
			present = append(present, g.JID.String())
		}
		_ = gdb.MarkGroupIDsAbsent(ctx, present)
	}

	entry, err := gdb.GroupIDBySeq(ctx, n)
	if err != nil || entry == nil {
		return 0, "", false, fmt.Errorf("id tidak ditemukan")
	}
	return n, entry.ChatJID, true, nil
}

// --- resolve user target ---

func userdbResolveUserTarget(mctx *store.MessageContext, rest string) (types.JID, error) {
	mentions := sprParseMentions(mctx)
	// reply only
	if strings.TrimSpace(rest) == "" {
		if q := mctx.QuotedParticipant(); q != "" {
			jid, err := types.ParseJID(q)
			if err == nil {
				return jid.ToNonAD(), nil
			}
		}
		return types.JID{}, fmt.Errorf("Butuh target user.")
	}
	// mention
	if strings.HasPrefix(strings.TrimSpace(rest), "@") {
		tok := strings.Fields(rest)[0]
		jid, err := sprResolveToken(mctx, mentions, tok)
		if err != nil {
			return types.JID{}, err
		}
		return jid.ToNonAD(), nil
	}
	// JID eksplisit
	if strings.Contains(rest, "@") {
		// ambil token pertama yang mengandung @
		for _, t := range strings.Fields(rest) {
			if strings.Contains(t, "@") {
				jid, err := types.ParseJID(strings.Trim(t, ",;"))
				if err == nil {
					return jid.ToNonAD(), nil
				}
			}
		}
	}
	// nomor HP (gabung semua token)
	phone := userdbNormalizePhone(rest)
	if phone != "" {
		return types.NewJID(phone, types.DefaultUserServer), nil
	}
	return types.JID{}, fmt.Errorf("Target user tidak dikenal. Pakai @mention, reply, nomor HP, atau JID.")
}

func userdbNormalizePhone(raw string) string {
	var b strings.Builder
	for _, r := range raw {
		if r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	s := b.String()
	if len(s) < 8 {
		return ""
	}
	if strings.HasPrefix(s, "0") {
		s = "62" + s[1:]
	}
	if len(s) < 8 || len(s) > 15 {
		return ""
	}
	return s
}

// --- info ---

func userdbInfo(ctx context.Context, mctx *store.MessageContext, rest string) error {
	jid, err := userdbResolveUserTarget(mctx, rest)
	if err != nil {
		// coba reply
		if strings.TrimSpace(rest) == "" {
			if q := mctx.QuotedParticipant(); q != "" {
				if pj, perr := types.ParseJID(q); perr == nil {
					jid = pj.ToNonAD()
					err = nil
				}
			}
		}
	}
	if err != nil {
		return store.ReplyText(ctx, mctx, err.Error())
	}

	users := store.Users()
	if users == nil {
		return store.ReplyText(ctx, mctx, "florian.db mati.")
	}

	var rec *store.UserRecord
	if jid.Server == types.HiddenUserServer {
		rec, _ = users.FindUserByLID(ctx, jid.User)
	}
	if rec == nil && jid.Server == types.DefaultUserServer {
		rec, _ = users.FindUserByPN(ctx, jid.User)
	}
	if rec == nil {
		rec, _ = users.FindUserByJID(ctx, jid.String())
	}
	if rec == nil {
		return store.ReplyText(ctx, mctx, "User belum ada di database. Jalankan .userdb sync <user> dulu.")
	}

	// caption
	lid := rec.LID
	if lid == "" {
		lid = "-"
	}
	pn := rec.PN
	if pn == "" {
		pn = "-"
	}
	pp := rec.PPStatus
	if pp == "" {
		pp = "-"
	}
	memberLine := ""
	if mctx.IsGroup() {
		if gm, err := store.GroupsFor(mctx.Client).FindGroupMember(ctx, mctx.Chat.String(), jid.User); err == nil && gm != nil {
			status := "member"
			if !gm.Present {
				status = "keluar"
			}
			memberLine = fmt.Sprintf("\nKeanggotaan grup ini: %s (admin=%v super=%v)", status, gm.IsAdmin, gm.IsSuperAdmin)
		} else {
			memberLine = "\nKeanggotaan grup ini: tidak tercatat"
		}
	}
	caption := fmt.Sprintf(
		"User %s\nLID: %s\nPN: %s\nJID: %s\nPushname: %s\nNama: %s %s\nUsername: %s\nFoto: %s\nDilihat: %d kali (terakhir %s)%s",
		jid.String(), lid, pn, rec.JID, valueOrDash(rec.PushName),
		valueOrDash(rec.FullName), valueOrDash(rec.FirstName), valueOrDash(rec.Username),
		pp, rec.SeenCount, formatUnix(rec.LastSeen), memberLine)

	// foto
	data := []byte{}
	if rec.PPPath != "" {
		if b, err := os.ReadFile(rec.PPPath); err == nil && len(b) > 0 {
			data = b
		}
	}
	if len(data) == 0 {
		// coba refresh (best-effort, tidak force jika baru dicek)
		status, err := userdir.RefreshPhoto(ctx, mctx.Client, users, rec, jid, false)
		if err == nil && status == "ok" {
			if b, err := os.ReadFile(rec.PPPath); err == nil {
				// path mungkin berubah; baca dari record terbaru
				if r2, err := users.GetUser(ctx, rec.ID); err == nil && r2.PPPath != "" {
					if b2, err := os.ReadFile(r2.PPPath); err == nil {
						data = b2
					}
				}
				if len(data) == 0 {
					data = b
				}
			}
		}
	}

	if len(data) == 0 {
		return store.ReplyText(ctx, mctx, caption)
	}
	im, err := messaging.UploadImageMessage(ctx, mctx.Client, data)
	if err != nil {
		return store.ReplyText(ctx, mctx, caption)
	}
	im.Caption = proto.String(caption)
	_, err = store.SendMessage(ctx, mctx, &waE2E.Message{ImageMessage: im})
	if err != nil {
		return store.ReplyText(ctx, mctx, caption)
	}
	store.LogOutgoing(mctx, "userdb-info", caption)
	return nil
}

// --- status ---

func userdbStatus(ctx context.Context, mctx *store.MessageContext) error {
	var sb strings.Builder
	userdirSyncMu.Lock()
	if len(userdirSyncs) > 0 {
		keys := make([]string, 0, len(userdirSyncs))
		for k := range userdirSyncs {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		sb.WriteString("Sync foto:")
		for _, k := range keys {
			st := userdirSyncs[k]
			st.mu.Lock()
			state := "berjalan"
			if st.Done {
				state = "selesai"
			}
			line := fmt.Sprintf("\n- %s: %s", st.Label, state)
			if st.Done {
				line += fmt.Sprintf(" | %s", userdbSyncSummary(st.Result))
			} else {
				line += fmt.Sprintf(" | mulai %s", st.Started.Format("15:04:05"))
			}
			if st.Err != nil {
				line += fmt.Sprintf(" | err: %v", st.Err)
			}
			st.mu.Unlock()
			sb.WriteString(line)
		}
	}
	userdirSyncMu.Unlock()
	syncAllMu.Lock()
	cur := syncAllCurrent
	syncAllMu.Unlock()
	if cur != nil {
		cur.mu.Lock()
		if sb.Len() > 0 {
			sb.WriteString("\n\n")
		}
		state := "berjalan"
		if cur.Done {
			state = "selesai"
		}
		fmt.Fprintf(&sb, "Sync grup banyak (%s): %s | mulai %s", cur.Label, state, cur.Started.Format("15:04:05"))
		if cur.Done {
			done, failed := 0, 0
			for _, g := range cur.Groups {
				if g.Err != nil {
					failed++
				} else {
					done++
				}
			}
			fmt.Fprintf(&sb, " | %d grup ok, %d gagal", done, failed)
		}
		cur.mu.Unlock()
	}
	if sb.Len() == 0 {
		return store.ReplyText(ctx, mctx, "Belum ada sync foto berjalan/selesai.")
	}
	return store.ReplyText(ctx, mctx, sb.String())
}

// --- stats ---

func userdbStats(ctx context.Context, mctx *store.MessageContext) error {
	users := store.Users()
	if users == nil {
		return store.ReplyText(ctx, mctx, "florian.db mati.")
	}
	totalUsers, _ := users.CountUsers(ctx)
	gdb := store.GroupsFor(mctx.Client)
	memberTotal, memberPresent := 0, 0
	if mctx.IsGroup() {
		memberTotal, _ = gdb.CountGroupMembers(ctx, mctx.Chat.String(), false)
		memberPresent, _ = gdb.CountGroupMembers(ctx, mctx.Chat.String(), true)
	}
	groupCount, _ := gdb.CountGroupIDs(ctx)

	cacheFiles := 0
	cacheBytes := int64(0)
	if entries, err := os.ReadDir("data/pp"); err == nil {
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			cacheFiles++
			if info, err := e.Info(); err == nil {
				cacheBytes += info.Size()
			}
		}
	}
	return store.ReplyText(ctx, mctx, fmt.Sprintf(
		"UserDB stats\nTotal user: %d\nGrup terindeks: %d\nGrup ini: %d anggota (%d hadir)\nCache foto: %d file (%d B)",
		totalUsers, groupCount, memberTotal, memberPresent, cacheFiles, cacheBytes))
}

// --- prune ---

func userdbPrune(ctx context.Context, mctx *store.MessageContext, rest string) error {
	deleted, freed, err := userdir.PrunePhotos(ctx, store.Users(), 5000, 300<<20)
	if err != nil {
		return store.ReplyText(ctx, mctx, fmt.Sprintf("Prune gagal: %v", err))
	}
	return store.ReplyText(ctx, mctx, fmt.Sprintf("Prune selesai: %d file dihapus, %d B dibebaskan.", deleted, freed))
}

// --- async syncpp grup (dipanggil dari userdbSync) ---

// userdbSyncAsyncGroup menjalankan sync foto grup di background dan mengirim
// ringkasan ke origin (bukan target). Dipisah supaya userdbSync tetap ringkas.
func userdbSyncAsyncGroup(client *whatsmeow.Client, origin, target types.JID, label string, state *userdirSyncState) {
	bg := context.Background()
	gdb := store.GroupsFor(client)
	res, err := userdir.Sync(bg, client, store.Users(), gdb, userdir.SyncOptions{
		Chat:       target,
		WithPhotos: true,
		MaxPhotos:  300,
		PhotoTTL:   7 * 24 * time.Hour,
		Delay:      350 * time.Millisecond,
	})
	state.mu.Lock()
	state.Result = res
	state.Err = err
	state.Done = true
	state.End = time.Now()
	state.mu.Unlock()

	msg := ""
	if err != nil {
		msg = Fail(fmt.Sprintf("Sync foto %s gagal", label), err)
	} else {
		msg = fmt.Sprintf("*Sync Foto %s Selesai*\n\n%s", label, userdbSyncSummary(res))
	}
	out := &store.MessageContext{Client: client, Chat: origin}
	_ = store.SendText(bg, out, msg)
}

// --- sync semua grup (syncall) + multi-grup ---

type syncAllGroup struct {
	Chat  types.JID
	Label string
}

type syncAllGroupResult struct {
	Label  string
	Result userdir.SyncResult
	Err    error
}

type userdirSyncAllState struct {
	Label   string
	Started time.Time
	End     time.Time
	Done    bool
	Total   int
	Groups  []syncAllGroupResult
	mu      sync.Mutex
}

var (
	syncAllMu      sync.Mutex
	syncAllCurrent *userdirSyncAllState
)

// tryStartSyncAll mengunci satu proses sync-grup-banyak. False bila masih
// ada yang berjalan. Dipisah supaya bisa diuji tanpa client.
func tryStartSyncAll(label string, total int) (*userdirSyncAllState, bool) {
	syncAllMu.Lock()
	defer syncAllMu.Unlock()
	if syncAllCurrent != nil {
		syncAllCurrent.mu.Lock()
		done := syncAllCurrent.Done
		syncAllCurrent.mu.Unlock()
		if !done {
			return nil, false
		}
	}
	st := &userdirSyncAllState{Label: label, Started: time.Now(), Total: total}
	syncAllCurrent = st
	return st, true
}

// userdbRefreshGroupIndex memperbarui indeks grup permanen dari grup yang
// sedang diikuti bot. Best-effort; dipakai syncall sebelum membaca daftar.
func userdbRefreshGroupIndex(ctx context.Context, mctx *store.MessageContext) {
	gdb := store.GroupsFor(mctx.Client)
	groups, err := mctx.Client.GetJoinedGroups(ctx)
	if err != nil || len(groups) == 0 {
		return
	}
	present := make([]string, 0, len(groups))
	for _, g := range groups {
		name := g.Name
		if name == "" {
			name = "(tanpa nama)"
		}
		if _, err := gdb.UpsertGroupID(ctx, g.JID.String(), name); err != nil {
			logfmt.Warn("userdb: gagal indeks %s: %v\n", g.JID.String(), err)
		}
		present = append(present, g.JID.String())
	}
	_ = gdb.MarkGroupIDsAbsent(ctx, present)
}

// userdbResolveGroupIDs mencoba memecah rest jadi daftar ID grup. Ok hanya
// bila semua token berupa ID grup yang dikenal + masih diikuti bot.
func userdbResolveGroupIDs(ctx context.Context, mctx *store.MessageContext, rest string) ([]syncAllGroup, bool) {
	fields := strings.Fields(rest)
	if len(fields) < 2 {
		return nil, false
	}
	userdbRefreshGroupIndex(ctx, mctx)
	gdb := store.GroupsFor(mctx.Client)
	var out []syncAllGroup
	for _, tok := range fields {
		tok = strings.Trim(tok, "[]")
		n, err := strconv.Atoi(tok)
		if err != nil || n < 1 || n > 9999 {
			return nil, false
		}
		entry, err := gdb.GroupIDBySeq(ctx, n)
		if err != nil || entry == nil || !entry.Present {
			return nil, false
		}
		chat, err := types.ParseJID(entry.ChatJID)
		if err != nil {
			return nil, false
		}
		out = append(out, syncAllGroup{Chat: chat, Label: fmt.Sprintf("[%03d] %s", n, entry.Name)})
	}
	return out, true
}

// userdbSyncAll menjalankan sync identitas + foto untuk SEMUA grup yang
// dikenal bot, di background (maks 2 grup paralel). Guard: hanya satu
// proses sync-grup-banyak dalam satu waktu.
func userdbSyncAll(ctx context.Context, mctx *store.MessageContext) error {
	users := store.Users()
	if users == nil {
		return store.ReplyText(ctx, mctx, "florian.db mati.")
	}
	userdbRefreshGroupIndex(ctx, mctx)
	gdb := store.GroupsFor(mctx.Client)
	entries, err := gdb.ListGroupIDs(ctx, true)
	if err != nil || len(entries) == 0 {
		return store.ReplyText(ctx, mctx, "Tidak ada grup yang dikenal. Jalankan .listgrup dulu.")
	}
	groups := make([]syncAllGroup, 0, len(entries))
	for _, e := range entries {
		chat, err := types.ParseJID(e.ChatJID)
		if err != nil {
			continue
		}
		groups = append(groups, syncAllGroup{Chat: chat, Label: fmt.Sprintf("[%03d] %s", e.Seq, e.Name)})
	}
	if len(groups) == 0 {
		return store.ReplyText(ctx, mctx, "Tidak ada grup yang dikenal. Jalankan .listgrup dulu.")
	}
	st, ok := tryStartSyncAll(fmt.Sprintf("syncall (%d grup)", len(groups)), len(groups))
	if !ok {
		return store.ReplyText(ctx, mctx, "Sync semua grup sedang berjalan. Cek .userdb status.")
	}
	_ = store.ReplyText(ctx, mctx, fmt.Sprintf("Sync semua grup dimulai (%d grup, identitas + foto). Progres: .userdb status", len(groups)))
	go userdbRunSyncAll(mctx.Client, mctx.Chat, st, groups, true)
	return nil
}

// userdbRunSyncAll menjalankan sync per grup (maks 2 paralel), mengumpulkan
// hasil per grup, lalu mengirim ringkasan ke origin.
func userdbRunSyncAll(client *whatsmeow.Client, origin types.JID, st *userdirSyncAllState, groups []syncAllGroup, withPhotos bool) {
	sem := make(chan struct{}, 2)
	var wg sync.WaitGroup
	for _, g := range groups {
		wg.Add(1)
		go func(g syncAllGroup) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			res, err := userdir.Sync(context.Background(), client, store.Users(), store.GroupsFor(client), userdir.SyncOptions{
				Chat:       g.Chat,
				WithPhotos: withPhotos,
				MaxPhotos:  300,
				PhotoTTL:   7 * 24 * time.Hour,
				Delay:      350 * time.Millisecond,
			})
			st.mu.Lock()
			st.Groups = append(st.Groups, syncAllGroupResult{Label: g.Label, Result: res, Err: err})
			st.mu.Unlock()
		}(g)
	}
	wg.Wait()
	st.mu.Lock()
	st.Done = true
	st.End = time.Now()
	st.mu.Unlock()
	msg := userdbSyncAllSummary(st)
	out := &store.MessageContext{Client: client, Chat: origin}
	_ = store.SendText(context.Background(), out, msg)
}

// userdbSyncAllSummary merangkum hasil sync-grup-banyak per grup.
func userdbSyncAllSummary(st *userdirSyncAllState) string {
	st.mu.Lock()
	defer st.mu.Unlock()
	groups := append([]syncAllGroupResult{}, st.Groups...)
	sort.Slice(groups, func(i, j int) bool { return groups[i].Label < groups[j].Label })
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("*%s Selesai*\n", st.Label))
	totalMembers, totalPhotos := 0, 0
	for _, g := range groups {
		if g.Err != nil {
			fmt.Fprintf(&sb, "\n- %s: gagal (%v)", g.Label, g.Err)
			continue
		}
		fmt.Fprintf(&sb, "\n- %s: %d member (%d baru), foto %d/%d/%d, %s",
			g.Label, g.Result.Members, g.Result.NewUsers,
			g.Result.PhotosFetched, g.Result.PhotosSkipped, g.Result.PhotosFailed,
			g.Result.Duration.Round(time.Second).String())
		totalMembers += g.Result.Members
		totalPhotos += g.Result.PhotosFetched
	}
	fmt.Fprintf(&sb, "\n\nTotal: %d grup, %d member, %d foto, %s",
		len(groups), totalMembers, totalPhotos, st.End.Sub(st.Started).Round(time.Second).String())
	return sb.String()
}

func valueOrDash(s string) string {
	if strings.TrimSpace(s) == "" {
		return "-"
	}
	return s
}

func formatUnix(ts int64) string {
	if ts <= 0 {
		return "-"
	}
	return time.Unix(ts, 0).Format("2006-01-02 15:04")
}

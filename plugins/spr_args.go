package plugins

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	whatsmeow "github.com/polymorfa/hypermeow"
	"github.com/polymorfa/hypermeow/types"

	"wabot-go/internal/store"
)

// ---------------------------------------------------------------------------
// Helper bersama SPR/SBPR: resolve target, kanonikalisasi, ownID
// ---------------------------------------------------------------------------

// sprParseMentions memetakan @user → JID beneran dari metadata mention.
func sprParseMentions(mctx *store.MessageContext) []types.JID {
	var mentions []types.JID
	for _, m := range mctx.MentionedJIDs() {
		if jid, err := types.ParseJID(m); err == nil {
			mentions = append(mentions, jid)
		}
	}
	return mentions
}

// sprResolveTokenList mengubah token-token target mentah jadi JID.
// Token yang tak dikenal dikembalikan di fails (bukan error fatal).
func sprResolveTokenList(mctx *store.MessageContext, mentions []types.JID, toks []string) ([]types.JID, []string) {
	var jids []types.JID
	var fails []string
	for _, t := range toks {
		jid, err := sprResolveToken(mctx, mentions, t)
		if err != nil {
			fails = append(fails, t)
			continue
		}
		jids = append(jids, jid)
	}
	return jids, fails
}

// sprIsBotJID true bila JID adalah akun bot sendiri — delegasi ke
// store.IsBotJID (toleran dual-format LID/PN).
func sprIsBotJID(client *whatsmeow.Client, jid types.JID) bool {
	return store.IsBotJID(client, jid)
}

// sprResolver memetakan JID target ke JID participant grup dengan SATU kali
// bangun peta (dari info.Participants) + paling banyak 2 query batch ke
// florian.db untuk semua token yang belum ter-resolve. Dipakai sprBuildTargets
// supaya .spr/.sbpr dengan banyak target tidak jadi N query per token.
type sprResolver struct {
	info     *types.GroupInfo
	byUser   map[string]types.JID // kunci: JID.User / PhoneNumber.User / LID.User -> participant JID
	byLID    map[string]types.JID // kunci: JID.User / LID.User -> participant JID (untuk fallback LID)
	pending  map[string]bool      // user-string yang belum ketemu di peta
	resolved map[string]types.JID // user-string -> participant JID (hasil fallback DB)
	missed   map[string]bool
	// lookup injeksi untuk test; nil = pakai store beneran.
	lookupMembers func(ctx context.Context, chatJID string, tokens []string) (map[string]*store.GroupMember, error)
	lookupUsers   func(ctx context.Context, pns []string) (map[string]*store.UserRecord, error)
}

func newSPRResolver(info *types.GroupInfo) *sprResolver {
	r := &sprResolver{
		info:     info,
		byUser:   map[string]types.JID{},
		byLID:    map[string]types.JID{},
		pending:  map[string]bool{},
		resolved: map[string]types.JID{},
		missed:   map[string]bool{},
	}
	if info != nil {
		for _, pt := range info.Participants {
			// First-match menang (sama seperti scan linear lama).
			for _, key := range []string{pt.JID.User, pt.PhoneNumber.User, pt.LID.User} {
				if key != "" {
					if _, ok := r.byUser[key]; !ok {
						r.byUser[key] = pt.JID
					}
				}
			}
			for _, key := range []string{pt.JID.User, pt.LID.User} {
				if key != "" {
					if _, ok := r.byLID[key]; !ok {
						r.byLID[key] = pt.JID
					}
				}
			}
		}
	}
	return r
}

// canonical memetakan JID ke participant; bila belum ada di peta, catat
// sebagai pending (diselesaikan belakangan oleh resolvePending, sekali jalan).
func (r *sprResolver) canonical(jid types.JID) (types.JID, bool) {
	if jid.IsEmpty() || jid.User == "" {
		return types.JID{}, false
	}
	if c, ok := r.byUser[jid.User]; ok {
		return c, true
	}
	if c, ok := r.resolved[jid.User]; ok {
		return c, true
	}
	if r.missed[jid.User] {
		return types.JID{}, false
	}
	r.pending[jid.User] = true
	return types.JID{}, false
}

// resolvePending menyelesaikan semua pending sekaligus: 1 query batch
// group_members (token -> LID member), lalu 1 query batch users (PN -> LID)
// untuk yang masih belum ketemu. Hasilnya dipetakan balik ke participant.
// Fallback ini yang dipakai saat WhatsApp menyembunyikan PhoneNumber dari
// info.Participants di grup mode LID.
func (r *sprResolver) resolvePending() {
	if len(r.pending) == 0 || r.info == nil || r.info.JID.Server != types.GroupServer {
		return
	}
	tokens := make([]string, 0, len(r.pending))
	for tk := range r.pending {
		tokens = append(tokens, tk)
	}
	ctx := context.Background()
	chatJID := r.info.JID.String()
	lookupMembers := r.lookupMembers
	if lookupMembers == nil {
		lookupMembers = func(ctx context.Context, chat string, toks []string) (map[string]*store.GroupMember, error) {
			if gdb := store.GroupsSafe(); gdb != nil {
				return gdb.FindGroupMembersByTokens(ctx, chat, toks)
			}
			return map[string]*store.GroupMember{}, nil
		}
	}
	if members, err := lookupMembers(ctx, chatJID, tokens); err == nil {
		for tk, m := range members {
			if m != nil && m.LID != "" {
				if c, ok := r.byLID[m.LID]; ok {
					r.resolved[tk] = c
				}
			}
		}
	}
	var rest []string
	for tk := range r.pending {
		if _, ok := r.resolved[tk]; !ok {
			rest = append(rest, tk)
		}
	}
	if len(rest) > 0 {
		lookupUsers := r.lookupUsers
		if lookupUsers == nil {
			lookupUsers = func(ctx context.Context, pns []string) (map[string]*store.UserRecord, error) {
				if udb := store.Users(); udb != nil {
					return udb.FindUsersByPNs(ctx, pns)
				}
				return map[string]*store.UserRecord{}, nil
			}
		}
		if users, err := lookupUsers(ctx, rest); err == nil {
			for pn, u := range users {
				if u != nil && u.LID != "" {
					if c, ok := r.byLID[u.LID]; ok {
						r.resolved[pn] = c
					}
				}
			}
		}
	}
	for tk := range r.pending {
		if _, ok := r.resolved[tk]; !ok {
			r.missed[tk] = true
		}
	}
	r.pending = map[string]bool{}
}

// sprCanonicalJID memetakan JID ke bentuk participant grup (@lid/@pn sesuai
// mode grup). False bila bukan member.
func sprCanonicalJID(info *types.GroupInfo, jid types.JID) (types.JID, bool) {
	r := newSPRResolver(info)
	if c, ok := r.canonical(jid); ok {
		return c, true
	}
	r.resolvePending()
	return r.canonical(jid)
}

// sprOwnID memilih identitas pengirim mengikuti addressing mode grup
// (cermin logika SendMessage publik). False bila identitas belum siap.
func sprOwnID(client *whatsmeow.Client, info *types.GroupInfo) (types.JID, bool) {
	var ownID types.JID
	if client.Store.ID != nil {
		ownID = *client.Store.ID
	}
	if info.AddressingMode == types.AddressingModeLID && !client.Store.LID.IsEmpty() {
		ownID = client.Store.LID
	}
	if info.GroupAnnounce.IsAnnounce && info.GroupIsDefaultSub.IsDefaultSubGroup && !client.Store.LID.IsEmpty() {
		ownID = client.Store.LID
	}
	return ownID, !ownID.IsEmpty()
}

// sprBuildTargets membangun daftar target final dari hasil parse + resolve:
//   - hasExclude/hasAll: basis = includes (bila hasInclude) atau semua
//     member, minus excludes. -all = semua member; includes yang ikut
//     disebut bersama -all diabaikan (sudah tercakup semua member).
//   - selain itu: includes apa adanya.
//
// Tiap target dikanonikalisasi ke JID participant, dideduplikasi, dan bot
// sendiri dibuang. Balikan kedua = jumlah token yang dilewati
// (bukan member/duplikat/bot); token tak dikenal (fails) dihitung pemanggil.
//
// Resolve dilakukan batch: peta participant dibangun sekali, lalu semua
// token yang belum ketemu diselesaikan dalam paling banyak 2 query DB.
func sprBuildTargets(client *whatsmeow.Client, info *types.GroupInfo, p sprParsed, includes, excludes []types.JID) ([]types.JID, int) {
	return sprBuildTargetsWithResolver(client, info, p, includes, excludes, newSPRResolver(info))
}

func sprBuildTargetsWithResolver(client *whatsmeow.Client, info *types.GroupInfo, p sprParsed, includes, excludes []types.JID, r *sprResolver) ([]types.JID, int) {
	skipped := 0
	canonKey := func(jid types.JID) string {
		n := jid.ToNonAD()
		return n.User + "/" + string(n.Server)
	}
	// Fase 1: kumpulkan kandidat. Bot/hosted disaring di sini.
	var cands []types.JID
	addCand := func(jid types.JID) {
		if jid.IsEmpty() || sprIsBotJID(client, jid) {
			skipped++
			return
		}
		// Lewati akun hosted (gist sPR: isHostedLidUser/isHostedPnUser).
		if jid.Server == types.HostedServer || jid.Server == types.HostedLIDServer {
			skipped++
			return
		}
		// Daftarkan sebagai pending supaya resolvePending bisa
		// menyelesaikannya secara batch (hasil dipakai di fase 2).
		r.canonical(jid)
		cands = append(cands, jid)
	}
	exclKeys := map[string]bool{}
	if (p.hasExclude || p.hasAll) && !p.hasInclude {
		// Basis semua member: daftarkan excludes sebagai pending dulu supaya
		// exclude bentuk PN tetap cocok di grup mode LID, lalu saring.
		for _, ex := range excludes {
			r.canonical(ex)
		}
		r.resolvePending()
		for _, ex := range excludes {
			if c, ok := r.canonical(ex); ok {
				exclKeys[canonKey(c)] = true
			}
		}
		for _, pt := range info.Participants {
			if sprIsBotJID(client, pt.JID) {
				continue
			}
			if pt.JID.Server == types.HostedServer || pt.JID.Server == types.HostedLIDServer {
				continue
			}
			if exclKeys[canonKey(pt.JID)] {
				continue
			}
			cands = append(cands, pt.JID)
		}
	} else {
		for _, jid := range includes {
			addCand(jid)
		}
	}
	// Selesaikan semua pending sekaligus (maks 2 query batch).
	r.resolvePending()
	// Fase 2: kanonikalisasi + dedupe + saring non-member.
	seen := map[string]bool{}
	var targets []types.JID
	for _, jid := range cands {
		c, ok := r.canonical(jid)
		if !ok {
			skipped++
			continue
		}
		k := canonKey(c)
		if seen[k] {
			skipped++
			continue
		}
		seen[k] = true
		targets = append(targets, c)
	}
	return targets, skipped
}

// ---------------------------------------------------------------------------
// Parsing argumen (murni, diuji unit di spr_test.go)
// ---------------------------------------------------------------------------

// sprParsed hasil parse RawArgs .spr.
type sprParsed struct {
	isDebug         bool
	hasInclude      bool
	hasExclude      bool
	hasAll          bool     // -all: basis = semua member grup
	includes        []string // token target mentah (sesudah -i / posisi default)
	excludes        []string // token target mentah (sesudah -e)
	message         string   // pesan asli (sudah tanpa segmen decoy)
	decoy           string
	hasDecoy        bool
	quotedOnly      bool   // tak ada token target sama sekali → pakai reply
	hideDecryptFail bool   // sembunyikan indikator gagal dekripsi di non-target
	deviceMode      string // "all"/"primary"/"secondary"
}

// sprIsTargetToken true bila token terlihat seperti target: @mention,
// @me, nomor/LID digit, atau JID eksplisit.
func sprIsTargetToken(tok string) bool {
	t := strings.Trim(tok, ",;")
	if t == "" {
		return false
	}
	if strings.HasPrefix(t, "@") {
		return len(t) > 1
	}
	if strings.Contains(t, "@") {
		return true // mis. 123@lid / 123@s.whatsapp.net
	}
	digits := strings.TrimPrefix(t, "+")
	if len(digits) >= 8 {
		allDigit := true
		for _, r := range digits {
			if r < '0' || r > '9' {
				allDigit = false
				break
			}
		}
		if allDigit {
			return true
		}
	}
	return false
}

// parseSPRArgs memecah RawArgs menjadi flag, target, dan pesan.
// Aturan: -i menampung token-target sampai flag berikutnya / token biasa;
// -e sama; tanpa flag, token-target di awal jadi target default; sisanya
// pesan (diambil dari raw untuk menjaga whitespace/baris baru asli).
// Decoy dipisah di karakter '|' PERTAMA pada pesan.
func parseSPRArgs(raw string) sprParsed {
	tokens := strings.Fields(raw)
	if len(tokens) == 1 && strings.EqualFold(tokens[0], "debug") {
		return sprParsed{isDebug: true}
	}
	var p sprParsed
	p.hideDecryptFail = true // default hide ON (sesuai gist sPR)
	p.deviceMode = "all"
	consumed := 0 // jumlah token terpakai (flag + target)
	i := 0
	inInclude, inExclude := false, false // posisi flag terakhir terlihat
	sawFlag := false
	for i < len(tokens) {
		t := tokens[i]
		if t == "-i" {
			p.hasInclude, inInclude, inExclude, sawFlag = true, true, false, true
			consumed++
			i++
			continue
		}
		if t == "-e" {
			p.hasExclude, inInclude, inExclude, sawFlag = true, false, true, true
			consumed++
			i++
			continue
		}
		if t == "-all" {
			p.hasAll = true
			consumed++
			i++
			continue
		}
		if t == "-hide" {
			p.hideDecryptFail = true
			consumed++
			i++
			continue
		}
		if t == "-showfail" {
			p.hideDecryptFail = false
			consumed++
			i++
			continue
		}
		if t == "-primary" {
			p.deviceMode = "primary"
			consumed++
			i++
			continue
		}
		if t == "-secondary" {
			p.deviceMode = "secondary"
			consumed++
			i++
			continue
		}
		if t == "-alldevices" {
			p.deviceMode = "all"
			consumed++
			i++
			continue
		}
		if !sprIsTargetToken(t) {
			break // mulai pesan
		}
		// Token target tanpa flag -i/-e yang sedang aktif HANYA sah di
		// posisi awal (target default). Kalau sudah ada flag tapi...
		// (inInclude/inExclude menampungnya di bawah).
		if !sawFlag && (inInclude || inExclude) {
			break
		}
		switch {
		case inExclude:
			p.excludes = append(p.excludes, t)
		case inInclude:
			p.includes = append(p.includes, t)
		default:
			// Tanpa flag: hanya deretan awal yang jadi target default.
			p.includes = append(p.includes, t)
		}
		consumed++
		i++
	}
	if len(p.includes) == 0 && len(p.excludes) == 0 && !p.hasInclude && !p.hasExclude && !p.hasAll {
		p.quotedOnly = true
	}
	// Iris pesan dari raw mentah mulai sesudah token terpakai, supaya
	// baris baru/spasi ganda di dalam pesan tidak hancur.
	msgRaw := raw
	off := 0
	for k := 0; k < consumed; k++ {
		pos := strings.Index(msgRaw[off:], tokens[k])
		if pos < 0 {
			break
		}
		off += pos + len(tokens[k])
	}
	msgRaw = strings.TrimSpace(msgRaw[off:])

	// Deteksi flag -hide / -showfail yang diletakkan di akhir pesan/decoy.
	for {
		fields2 := strings.Fields(msgRaw)
		if len(fields2) == 0 {
			break
		}
		last := strings.ToLower(fields2[len(fields2)-1])
		if last == "-all" {
			p.hasAll = true
			msgRaw = strings.TrimSpace(strings.TrimSuffix(msgRaw, fields2[len(fields2)-1]))
			continue
		}
		if last == "-hide" {
			p.hideDecryptFail = true
			msgRaw = strings.TrimSpace(strings.TrimSuffix(msgRaw, fields2[len(fields2)-1]))
			continue
		}
		if last == "-showfail" {
			p.hideDecryptFail = false
			msgRaw = strings.TrimSpace(strings.TrimSuffix(msgRaw, fields2[len(fields2)-1]))
			continue
		}
		if last == "-primary" {
			p.deviceMode = "primary"
			msgRaw = strings.TrimSpace(strings.TrimSuffix(msgRaw, fields2[len(fields2)-1]))
			continue
		}
		if last == "-secondary" {
			p.deviceMode = "secondary"
			msgRaw = strings.TrimSpace(strings.TrimSuffix(msgRaw, fields2[len(fields2)-1]))
			continue
		}
		if last == "-alldevices" {
			p.deviceMode = "all"
			msgRaw = strings.TrimSpace(strings.TrimSuffix(msgRaw, fields2[len(fields2)-1]))
			continue
		}
		break
	}

	if idx := strings.Index(msgRaw, "|"); idx >= 0 {
		p.message = strings.TrimSpace(msgRaw[:idx])
		p.decoy = strings.TrimSpace(msgRaw[idx+1:])
		p.hasDecoy = true
	} else {
		p.message = msgRaw
	}
	return p
}

// sprResolveToken mengubah satu token target jadi JID.
func sprResolveToken(mctx *store.MessageContext, mentions []types.JID, tok string) (types.JID, error) {
	t := strings.Trim(tok, ",;")
	if strings.EqualFold(t, "@me") {
		return mctx.Sender, nil
	}
	if strings.HasPrefix(t, "@") {
		body := t[1:]
		if strings.Contains(body, "@") {
			return types.ParseJID(body) // JID eksplisit, mis. 123@lid
		}
		for _, mj := range mentions {
			if mj.User == body {
				return mj, nil
			}
		}
		if sprIsDigits(body) {
			// Mention mentah tanpa metadata (ketik manual): anggap PN.
			// Grup @lid wajib pakai @mention asli (lihat bantuan).
			return types.NewJID(body, types.DefaultUserServer), nil
		}
		return types.JID{}, fmt.Errorf("target %q tak dikenal (pakai @mention dari daftar member)", tok)
	}
	if strings.Contains(t, "@") {
		return types.ParseJID(t)
	}
	phone := sprNormalizePhone(t)
	if phone != "" {
		jid := types.NewJID(phone, types.DefaultUserServer)
		// Prefer LID bila peta LID↔PN tersedia, agar cocok dengan participant.
		if mctx.Client != nil && mctx.Client.Store != nil && mctx.Client.Store.LIDs != nil {
			if alt, err := mctx.Client.Store.GetAltJID(context.Background(), jid); err == nil && !alt.IsEmpty() && alt.Server == types.HiddenUserServer {
				return alt.ToNonAD(), nil
			}
		}
		return jid.ToNonAD(), nil
	}
	return types.JID{}, fmt.Errorf("target %q tak dikenal", tok)
}

// isCommunityAnnouncementGroup mendeteksi grup komunitas (pengumuman + subgrup default).
func isCommunityAnnouncementGroup(info *types.GroupInfo) bool {
	return info != nil && info.GroupAnnounce.IsAnnounce && info.GroupIsDefaultSub.IsDefaultSubGroup
}

func sprIsDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// sprIsPhoneFragment true bila token hanya berisi karakter nomor telepon.
func sprIsPhoneFragment(tok string) bool {
	tok = strings.TrimSpace(tok)
	if tok == "" {
		return false
	}
	hasDigit := false
	for _, r := range tok {
		if r >= '0' && r <= '9' {
			hasDigit = true
			continue
		}
		if r == '+' || r == '-' || r == '(' || r == ')' || r == '.' || r == ' ' {
			continue
		}
		return false
	}
	return hasDigit
}

func sprIsCompletePhone(tok string) bool {
	return len(sprCompactPhone(tok)) >= 8
}

func sprCompactPhone(tok string) string {
	var b strings.Builder
	for _, r := range tok {
		if r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// sprNormalizePhone mengubah input nomor menjadi digit kanonik (62...).
func sprNormalizePhone(raw string) string {
	s := sprCompactPhone(raw)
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

// sprNormalizePhoneArgs menggabungkan fragmen nomor telepon ber-spasi menjadi
// satu token nomor rapat, agar parser target/pesan tetap bekerja.
func sprNormalizePhoneArgs(raw string) string {
	toks := strings.Fields(raw)
	var out []string
	var buf []string
	flush := func() {
		if len(buf) == 0 {
			return
		}
		joined := strings.Join(buf, "")
		if len(sprCompactPhone(joined)) >= 8 {
			out = append(out, sprCompactPhone(joined))
		} else {
			out = append(out, buf...)
		}
		buf = nil
	}
	for _, t := range toks {
		if sprIsPhoneFragment(t) {
			if sprIsCompletePhone(t) && len(buf) > 0 {
				flush()
			}
			if sprIsPhoneFragment(t) && sprIsCompletePhone(t) && len(buf) == 0 {
				out = append(out, sprCompactPhone(t))
				continue
			}
			buf = append(buf, t)
			continue
		}
		flush()
		out = append(out, t)
	}
	flush()
	return strings.Join(out, " ")
}

// sprResolveGroupID resolve ID grup permanen ke JID grup.
func sprResolveGroupID(ctx context.Context, mctx *store.MessageContext, token string) (types.JID, int, error) {
	gdb := store.GroupsFor(mctx.Client)
	n, err := strconv.Atoi(strings.TrimSpace(strings.Trim(token, "[]")))
	if err != nil || n < 1 || n > 9999 {
		return types.JID{}, 0, fmt.Errorf("ID grup tidak valid. Lihat .listgrup.")
	}
	groups, gerr := mctx.Client.GetJoinedGroups(ctx)
	if gerr == nil && len(groups) > 0 {
		present := make([]string, 0, len(groups))
		for _, g := range groups {
			name := g.Name
			if name == "" {
				name = "(tanpa nama)"
			}
			if _, err := gdb.UpsertGroupID(ctx, g.JID.String(), name); err != nil {
				_ = err
			}
			present = append(present, g.JID.String())
		}
		_ = gdb.MarkGroupIDsAbsent(ctx, present)
	}
	entry, err := gdb.GroupIDBySeq(ctx, n)
	if err != nil || entry == nil || !entry.Present {
		return types.JID{}, 0, fmt.Errorf("ID grup %03d tidak dikenal atau bot sudah keluar. Jalankan .listgrup.", n)
	}
	jid, err := types.ParseJID(entry.ChatJID)
	if err != nil {
		return types.JID{}, 0, fmt.Errorf("JID grup tidak valid.")
	}
	return jid, n, nil
}

// sprExtractGroupFlag memindai pasangan "-g <JID grup>" di argumen mentah,
// melepasnya, dan mengembalikan sisa argumen + JID grup (kosong = tanpa
// flag, jalan di chat asal). "-g" tanpa pasangan JID grup valid → error
// (lebih baik menolak daripada salah sasaran diam-diam). Posisi bebas;
// pemotongan dari raw mentah supaya whitespace pesan tetap utuh.
func sprExtractGroupFlag(raw string) (string, types.JID, error) {
	tokens := strings.Fields(raw)
	idx := -1
	for i, t := range tokens {
		if t == "-g" {
			idx = i
			break
		}
	}
	if idx < 0 {
		return raw, types.JID{}, nil
	}
	if idx+1 >= len(tokens) {
		return "", types.JID{}, fmt.Errorf("flag -g butuh JID grup, contoh: -g 1203...@g.us (lihat .listgrup)")
	}
	jid, perr := types.ParseJID(tokens[idx+1])
	if perr != nil || jid.Server != types.GroupServer || jid.User == "" {
		return "", types.JID{}, fmt.Errorf("nilai -g harus JID grup (@g.us), contoh: -g 1203...@g.us (lihat .listgrup)")
	}
	// Potong pasangan dari raw mentah (pindai sekuensial agar token
	// yang teksnya kembar tetap sejajar).
	off, start := 0, -1
	for k := 0; k <= idx+1; k++ {
		pos := strings.Index(raw[off:], tokens[k])
		if pos < 0 {
			kept := append(append([]string{}, tokens[:idx]...), tokens[idx+2:]...)
			return strings.Join(kept, " "), jid, nil
		}
		if k == idx {
			start = off + pos
		}
		off += pos + len(tokens[k])
	}
	return strings.TrimSpace(strings.TrimRight(raw[:start], " \t\r\n") + " " + strings.TrimLeft(raw[off:], " \t\r\n")), jid, nil
}

// sprGroupInfo mengambil metadata grup tujuan: cache 10 detik bila chat
// asal (hemat fetch), langsung bila -g (cache milik chat lain tak berlaku).
func sprGroupInfo(ctx context.Context, mctx *store.MessageContext, chat types.JID) (*types.GroupInfo, error) {
	if chat == mctx.Chat {
		return mctx.GroupInfo(ctx)
	}
	return mctx.Client.GetGroupInfo(ctx, chat)
}

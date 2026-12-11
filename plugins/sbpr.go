package plugins

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"io"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	whatsmeow "github.com/polymorfa/hypermeow"
	"github.com/polymorfa/hypermeow/proto/waE2E"
	"github.com/polymorfa/hypermeow/types"
	"google.golang.org/protobuf/proto"

	"wabot-go/internal/logfmt"
	"wabot-go/internal/messaging"
	"wabot-go/internal/store"
)

func init() {
	registerPlugin(RegisterSBPR)
}

// RegisterSBPR mendaftarkan command ".sbpr" (Send Batch Private Relay) dan
// ".sbprprofile" (shortcut getpp ke semua member). Owner-only seperti SPR:
// CategoryOwner = hidden dari non-owner + diblokir di clone.
func RegisterSBPR(r *Registry) {
	r.Register(Command{
		Name:        "sbpr",
		Description: "Batch private relay 1 ID (owner). .sbpr @a Halo {nama}! | sapa | getpp | status",
		Category:    CategoryOwner,
		Handler:     handleSBPR,
	})
	r.Register(Command{
		Name:        "sbprprofile",
		Description: "SBPR foto profil per penonton (owner). Sama dengan .sbpr getpp semua member",
		Category:    CategoryOwner,
		Handler:     handleSBPRProfile,
	})
}

const (
	// sbprMaxTargets ukuran SATU chunk relay per batch (bukan batas total
	// target). Batch di atas ini otomatis dipecah jadi beberapa chunk,
	// masing-masing message ID + entri retry sendiri (perSender di-subset
	// per chunk).
	sbprMaxTargets = 300
	// sbprMaxAttempts relay per target — tiap relay diawali reset kunci
	// (= rotasi sender key tiap relay, sesuai spec).
	sbprMaxAttempts = 3
	// sbprSendDelay jeda antar relay (300 target × ini ≈ 90 dtk; getpp
	// jauh lebih lama karena fetch+upload per target).
	sbprSendDelay = 300 * time.Millisecond
	// sbprDefaultSapa template default .sbpr sapa.
	sbprDefaultSapa = "Halo {nama}!"
	// sbprPPTimeout batas unduh foto profil per target.
	sbprPPTimeout = 20 * time.Second
	// sbprMaxPPBytes pagu ukuran foto profil (PP asli kecil; ini jaring pengaman).
	sbprMaxPPBytes = 8 << 20
)

const sbprUsage = "*SBPR - Send Batch Private Relay*\n" +
	"Tiap target baca isinya sendiri.\n" +
	"\n" +
	"Command hanya via chat private ke bot.\n" +
	"Grup pakai ID dari .listgrup, target pakai nomor telepon.\n" +
	"\n" +
	"`Format dasar`\n" +
	".sbpr <id> [argumen]\n" +
	"\n" +
	"---------------\n" +
	"\n" +
	"*ARGUMEN*\n" +
	"\n" +
	"`Teks`\n" +
	"Kirim teks personal ke target.\n" +
	"\n" +
	"<nomor...> <teks>\n" +
	"\n" +
	"```ID    : dari .listgrup\n" +
	"Nomor : 628xxx tanpa +\n" +
	"Teks  : {nama}, {nomor}```\n" +
	"\n" +
	"---------------\n" +
	"\n" +
	"`Sapa`\n" +
	"Sapaan personal ke semua member.\n" +
	"\n" +
	"sapa <id> [teks]\n" +
	"\n" +
	"> Tanpa [teks], pakai \"Halo {nama}!\"\n" +
	"\n" +
	"---------------\n" +
	"\n" +
	"`Foto`\n" +
	"Tiap target terima foto profilnya sendiri.\n" +
	"\n" +
	"getpp <id> [nomor...]\n" +
	"\n" +
	"> Tanpa [nomor], ke semua member.\n" +
	"\n" +
	"---------------\n" +
	"\n" +
	"`Status`\n" +
	"Progres batch terakhir.\n" +
	"\n" +
	"status [id]\n" +
	"\n" +
	"> Tanpa [id], ringkasan semua grup.\n" +
	"\n" +
	"---------------\n" +
	"\n" +
	"`Profile`\n" +
	"Foto profil semua member.\n" +
	"\n" +
	".sbprprofile <id> [caption]\n" +
	"\n" +
	"> Semua teks setelah <id> jadi caption.\n" +
	"\n" +
	"---------------\n" +
	"\n" +
	"`Catatan`\n" +
	"- Non-target tidak melihat apa-apa\n" +
	"- Target di atas 300 otomatis di-chunk per 300\n" +
	"- Grup mode LID: sync dulu (.userdb sync) supaya nomor ketemu\n" +
	"- ID grup lihat .listgrup\n" +
	"- Command hanya via chat private ke bot\n" +
	"\n" +
	"---------------"

// sbprBatch melacak progres satu batch (dibaca .sbpr status).
type sbprBatch struct {
	id      int
	mode    string // "teks" | "sapa" | "getpp"
	total   int
	sent    int
	failed  int
	done    bool
	started time.Time
	end     time.Time
}

var (
	sbprMu      sync.Mutex
	sbprBatches = map[string]*sbprBatch{} // key: chat.String() → batch terakhir
	sbprSeq     int
)

func sbprMarkSent(batch *sbprBatch) {
	sbprMu.Lock()
	batch.sent++
	sbprMu.Unlock()
}

func sbprMarkFailed(batch *sbprBatch) {
	sbprMu.Lock()
	batch.failed++
	sbprMu.Unlock()
}

func handleSBPR(ctx context.Context, mctx *store.MessageContext) error {
	if msg := requireOwner(mctx); msg != "" {
		return store.ReplyText(ctx, mctx, msg)
	}
	if mctx.IsGroup() {
		return store.ReplyText(ctx, mctx, "Command ini hanya bisa dipakai via chat private ke bot.")
	}
	raw := strings.TrimSpace(mctx.RawArgs)
	if raw == "" {
		return store.ReplyText(ctx, mctx, sbprUsage)
	}
	fields := strings.Fields(raw)
	if len(fields) == 0 {
		return store.ReplyText(ctx, mctx, sbprUsage)
	}

	// Status bisa tanpa ID grup: ringkasan semua grup.
	if strings.ToLower(fields[0]) == "status" {
		if len(fields) >= 2 {
			chat, _, err := sprResolveGroupID(ctx, mctx, fields[1])
			if err != nil {
				return store.ReplyText(ctx, mctx, err.Error())
			}
			return sbprReplyStatus(ctx, mctx, chat)
		}
		return sbprReplyStatus(ctx, mctx, mctx.Chat)
	}

	sub := ""
	groupToken := ""
	restFields := []string{}
	if isSBPRSubcommand(fields[0]) {
		if len(fields) < 2 {
			return store.ReplyText(ctx, mctx, sbprUsage)
		}
		sub = strings.ToLower(fields[0])
		groupToken = fields[1]
		restFields = fields[2:]
	} else {
		groupToken = fields[0]
		restFields = fields[1:]
		sub = ""
	}

	chat, _, err := sprResolveGroupID(ctx, mctx, groupToken)
	if err != nil {
		return store.ReplyText(ctx, mctx, err.Error())
	}
	info, err := sprGroupInfo(ctx, mctx, chat)
	if err != nil {
		return store.ReplyText(ctx, mctx, fmt.Sprintf("Gagal ambil data grup: %v", err))
	}
	if isCommunityAnnouncementGroup(info) {
		return store.ReplyText(ctx, mctx, "Fitur ini hanya untuk grup biasa.")
	}
	mentions := sprParseMentions(mctx)

	switch sub {
	case "sapa":
		template := strings.TrimSpace(strings.Join(restFields, " "))
		if template == "" {
			template = sbprDefaultSapa
		}
		allTargets, allSkipped := sbprAllMembers(mctx.Client, info)
		return sbprStartBatch(ctx, mctx, chat, info, "sapa", template, allTargets, allSkipped)
	case "getpp":
		rest := sprNormalizePhoneArgs(strings.Join(restFields, " "))
		p := parseSPRArgs(rest)
		targets, skipped, failMsg := sbprResolveFromParse(ctx, mctx, info, mentions, p)
		if len(targets) == 0 {
			targets, skipped = sbprAllMembers(mctx.Client, info)
		}
		return sbprStartBatchWithCaption(ctx, mctx, chat, info, "getpp", sbprRejoinTemplate(p), targets, skipped, failMsg)
	default:
		rest := sprNormalizePhoneArgs(strings.Join(restFields, " "))
		p := parseSPRArgs(rest)
		targets, skipped, failMsg := sbprResolveFromParse(ctx, mctx, info, mentions, p)
		if len(targets) == 0 {
			detail := ""
			if failMsg != "" {
				detail = " " + failMsg
			}
			return store.ReplyText(ctx, mctx, "Tak ada target valid. Sebutkan nomor telepon target."+detail+"\n\n"+sbprUsage)
		}
		template := sbprRejoinTemplate(p)
		if template == "" {
			return store.ReplyText(ctx, mctx, "Teks kosong.\n\n"+sbprUsage)
		}
		return sbprStartBatchWithCaption(ctx, mctx, chat, info, "teks", template, targets, skipped, failMsg)
	}
}

func isSBPRSubcommand(s string) bool {
	s = strings.ToLower(strings.TrimSpace(s))
	return s == "sapa" || s == "getpp" || s == "status"
}

// handleSBPRProfile = .sbpr getpp ke semua member (caption = seluruh teks).
func handleSBPRProfile(ctx context.Context, mctx *store.MessageContext) error {
	if msg := requireOwner(mctx); msg != "" {
		return store.ReplyText(ctx, mctx, msg)
	}
	if mctx.IsGroup() {
		return store.ReplyText(ctx, mctx, "Command ini hanya bisa dipakai via chat private ke bot.")
	}
	raw := strings.TrimSpace(mctx.RawArgs)
	if raw == "" {
		return store.ReplyText(ctx, mctx, sbprUsage)
	}
	fields := strings.Fields(raw)
	if len(fields) == 0 {
		return store.ReplyText(ctx, mctx, sbprUsage)
	}
	chat, _, err := sprResolveGroupID(ctx, mctx, fields[0])
	if err != nil {
		return store.ReplyText(ctx, mctx, err.Error())
	}
	info, err := sprGroupInfo(ctx, mctx, chat)
	if err != nil {
		return store.ReplyText(ctx, mctx, fmt.Sprintf("Gagal ambil data grup: %v", err))
	}
	if isCommunityAnnouncementGroup(info) {
		return store.ReplyText(ctx, mctx, "Fitur ini hanya untuk grup biasa.")
	}
	targets, _ := sbprAllMembers(mctx.Client, info)
	caption := strings.TrimSpace(strings.Join(fields[1:], " "))
	// Seluruh teks setelah ID grup = caption biasa (bukan target).
	return sbprStartBatchWithCaption(ctx, mctx, chat, info, "getpp", sbprProfileCaption(caption), targets, 0, "")
}

// sbprAllMembers mengembalikan semua participant minus bot.
func sbprAllMembers(client *whatsmeow.Client, info *types.GroupInfo) ([]types.JID, int) {
	var all []types.JID
	for _, pt := range info.Participants {
		all = append(all, pt.JID)
	}
	return sprBuildTargets(client, info, sprParsed{}, all, nil)
}

// sbprResolveFromParse resolve target dari hasil parse + fallback reply.
// Balikan: targets, token-dilewati, pesan-fail ("" bila tak ada).
func sbprResolveFromParse(ctx context.Context, mctx *store.MessageContext, info *types.GroupInfo, mentions []types.JID, p sprParsed) ([]types.JID, int, string) {
	_ = ctx
	includes, failInc := sprResolveTokenList(mctx, mentions, p.includes)
	excludes, failExc := sprResolveTokenList(mctx, mentions, p.excludes)
	if p.quotedOnly {
		if q := mctx.QuotedParticipant(); q != "" {
			if jid, err := types.ParseJID(q); err == nil {
				includes = append(includes, jid)
			}
		}
	}
	targets, skipped := sprBuildTargets(mctx.Client, info, p, includes, excludes)
	failMsg := ""
	if fails := append(append([]string{}, failInc...), failExc...); len(fails) > 0 {
		failMsg = "Target tak dikenal: " + strings.Join(fails, " ")
	}
	return targets, skipped + len(failInc) + len(failExc), failMsg
}

// sbprRejoinTemplate mengembalikan teks template apa adanya. parseSPRArgs
// memisahkan segmen decoy "|", tapi SBPR tak mengenal decoy — segmennya
// digabung kembali supaya teks user utuh.
func sbprRejoinTemplate(p sprParsed) string {
	if p.hasDecoy {
		return strings.TrimSpace(p.message + " | " + p.decoy)
	}
	return p.message
}

// sbprProfileCaption: seluruh argumen .sbprprofile adalah caption biasa
// (termasuk teks ber-awalan "@": tetap teks, BUKAN target).
func sbprProfileCaption(rawArgs string) string {
	return strings.TrimSpace(rawArgs)
}

// sbprStartBatch jalan pintas untuk mode sapa (tanpa caption/fail terpisah).
func sbprStartBatch(ctx context.Context, mctx *store.MessageContext, chat types.JID, info *types.GroupInfo, mode, template string, targets []types.JID, skipped int) error {
	return sbprStartBatchWithCaption(ctx, mctx, chat, info, mode, template, targets, skipped, "")
}

func sbprStartBatchWithCaption(ctx context.Context, mctx *store.MessageContext, chat types.JID, info *types.GroupInfo, mode, template string, targets []types.JID, skipped int, failMsg string) error {
	if len(targets) == 0 {
		detail := ""
		if failMsg != "" {
			detail = " " + failMsg
		}
		return store.ReplyText(ctx, mctx, "Tak ada target valid."+detail)
	}
	// Target di atas sbprMaxTargets TIDAK ditolak: dipecah jadi chunk-chunk
	// (tiap chunk message ID + entri retry sendiri, perSender di-subset
	// per chunk) yang dieksekusi berurutan di sbprRunChunks.
	chunks := sprChunkTargets(targets, sbprMaxTargets)
	ownID, ok := sprOwnID(mctx.Client, info)
	if !ok {
		return store.ReplyText(ctx, mctx, "Identitas bot belum siap, coba lagi sebentar.")
	}

	sbprMu.Lock()
	sbprSeq++
	batch := &sbprBatch{id: sbprSeq, mode: mode, total: len(targets), started: time.Now()}
	sbprBatches[chat.String()] = batch
	// Jaring pengaman memori: batch selesai yang tua dibuang oportunistik.
	if len(sbprBatches) > 50 {
		var oldestKey string
		var oldest time.Time
		first := true
		for k, b := range sbprBatches {
			if b.done && (first || b.end.Before(oldest)) {
				oldestKey, oldest, first = k, b.end, false
			}
		}
		if oldestKey != "" {
			delete(sbprBatches, oldestKey)
		}
	}
	sbprMu.Unlock()

	extra := ""
	if skipped > 0 {
		extra = fmt.Sprintf(" %d token dilewati.", skipped)
	}
	if failMsg != "" {
		extra += " " + failMsg
	}
	// Lifecycle ke console saja (chat bersih): mulai + selesai tidak
	// mengirim bubble. Progres on-demand via .sbpr status.
	logfmt.Info("SBPR batch #%d dimulai: %d target dalam %d kirim (mode %s, chat %s).%s\n", batch.id, len(targets), len(chunks), mode, chat.String(), extra)

	build := sbprTextBuilder(template)
	if mode == "getpp" {
		build = sbprPPBuilder(template)
	}
	go sbprRunChunks(mctx.Client, mctx, chat, info, ownID, batch, chunks, build)
	return nil
}

// sbprNewEntry membuat entri retry SBPR untuk satu chunk: target chunk
// (+ PN-nya) dan peta perSender kosong yang diisi bertahap tiap relay
// yang selesai dibangun.
func sbprNewEntry(info *types.GroupInfo, targets []types.JID) *sprEntry {
	targetUsers := sprRememberTargetUsers(info, targets)
	for _, tgt := range targets {
		if pn := sbprParticipantPN(info, tgt); pn != "" {
			targetUsers[pn] = true
		}
	}
	return &sprEntry{targets: targetUsers, perSender: make(map[string]*waE2E.Message), created: time.Now()}
}

// sbprRunChunks mengeksekusi chunk-chunk satu batch berurutan di
// background: tiap chunk message ID + entri retry sendiri (didaftarkan
// SEBELUM relay pertama chunk itu, supaya retry receipt bisa dijawab),
// progres batch tetap satu (total/sent/failed gabungan semua chunk).
func sbprRunChunks(client *whatsmeow.Client, mctx *store.MessageContext, chat types.JID, info *types.GroupInfo, ownID types.JID, batch *sbprBatch, chunks [][]types.JID, build sbprContentBuilder) {
	for i, ch := range chunks {
		if i > 0 {
			time.Sleep(sbprSendDelay)
		}
		msgID := client.GenerateMessageID()
		entry := sbprNewEntry(info, ch)
		sprMu.Lock()
		sprPruneLocked()
		sprEntries[sprKey(chat, msgID)] = entry
		sprMu.Unlock()
		sbprRunBatch(client, mctx, chat, info, ownID, msgID, batch, entry, ch, build)
	}
	sbprMu.Lock()
	batch.done = true
	batch.end = time.Now()
	sbprMu.Unlock()
	logfmt.Info("SBPR batch #%d selesai: %d/%d terkirim, %d gagal (chat %s).\n",
		batch.id, batch.sent, batch.total, batch.failed, chat.String())
}

// sbprContentBuilder membangun pesan personal untuk satu target.
type sbprContentBuilder func(ctx context.Context, client *whatsmeow.Client, info *types.GroupInfo, tgt types.JID) (*waE2E.Message, error)

func sbprTextBuilder(template string) sbprContentBuilder {
	return func(ctx context.Context, client *whatsmeow.Client, info *types.GroupInfo, tgt types.JID) (*waE2E.Message, error) {
		name, nomor := sbprTargetName(ctx, client, info, tgt)
		return &waE2E.Message{
			ExtendedTextMessage: &waE2E.ExtendedTextMessage{Text: proto.String(sbprRender(template, name, nomor))},
		}, nil
	}
}

func sbprPPBuilder(captionTemplate string) sbprContentBuilder {
	return func(ctx context.Context, client *whatsmeow.Client, info *types.GroupInfo, tgt types.JID) (*waE2E.Message, error) {
		name, nomor := sbprTargetName(ctx, client, info, tgt)
		caption := ""
		if captionTemplate != "" {
			caption = sbprRender(captionTemplate, name, nomor)
		}
		return sbprBuildPP(ctx, client, tgt, caption, name, nomor)
	}
}

// sbprRunBatch mengeksekusi SATU chunk batch di background: tiap target
// dibangun kontennya, dirotasi kuncinya, di-relay (maks 3x), didaftarkan
// isinya untuk jawaban retry. Di akhir chunk: putus rantai kunci.
// Penyelesaian batch (done + ringkasan) ditangani sbprRunChunks.
func sbprRunBatch(client *whatsmeow.Client, mctx *store.MessageContext, chat types.JID, info *types.GroupInfo, ownID types.JID, msgID types.MessageID, batch *sbprBatch, entry *sprEntry, targets []types.JID, build sbprContentBuilder) {
	ctx := context.Background()
	for i, tgt := range targets {
		if i > 0 {
			time.Sleep(sbprSendDelay)
		}
		content, berr := build(ctx, client, info, tgt)
		if berr != nil {
			sbprMarkFailed(batch)
			logfmt.Error("SBPR #%d: gagal bangun konten untuk %s: %v\n", batch.id, tgt.String(), berr)
			continue
		}
		var serr error
		sent := false
		for a := 0; a < sbprMaxAttempts; a++ {
			if a > 0 {
				time.Sleep(sbprSendDelay)
			}
			if rerr := sprResetSenderKey(ctx, client, chat); rerr != nil {
				serr = rerr
				continue
			}
			if _, serr = sprSendGroupSelective(ctx, client, ownID, chat, []types.JID{tgt}, msgID, content, true, "all"); serr != nil {
				continue
			}
			sent = true
			break
		}
		if !sent {
			sbprMarkFailed(batch)
			logfmt.Error("SBPR #%d: gagal relay ke %s setelah %dx: %v\n", batch.id, tgt.String(), sbprMaxAttempts, serr)
			continue
		}
		// Putus rantai segera setelah kirim.
		if err := sprResetSenderKey(ctx, client, chat); err != nil {
			logfmt.Warn("SBPR #%d: gagal reset kunci pasca-relay %s: %v\n", batch.id, tgt.String(), err)
		}
		sprMu.Lock()
		for _, k := range sbprSenderKeys(info, tgt) {
			entry.perSender[k] = content
		}
		sprMu.Unlock()
		sbprMarkSent(batch)
		store.LogOutgoing(mctx, "sbpr", fmt.Sprintf("batch#%d", batch.id))
	}
	// Putus rantai seperti SPR: kunci terakhir jangan dipakai traffic normal.
	if err := sprResetSenderKey(ctx, client, chat); err != nil {
		logfmt.Warn("SBPR #%d: gagal reset kunci pasca-chunk: %v\n", batch.id, err)
	}
}

// sbprReplyStatus menjawab ".sbpr status": progres batch terakhir.
// Tanpa -g di PC: ringkasan semua grup.
func sbprReplyStatus(ctx context.Context, mctx *store.MessageContext, chat types.JID) error {
	sbprMu.Lock()
	if !mctx.IsGroup() && chat == mctx.Chat {
		// Mode PC tanpa -g: ringkas semua batch yang pernah ada.
		if len(sbprBatches) == 0 {
			sbprMu.Unlock()
			return store.ReplyText(ctx, mctx, "Belum ada batch SBPR.\n\n"+sbprUsage)
		}
		keys := make([]string, 0, len(sbprBatches))
		for k := range sbprBatches {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		var sb strings.Builder
		sb.WriteString("Batch SBPR per grup:")
		for _, k := range keys {
			b := sbprBatches[k]
			state := "berjalan"
			if b.done {
				state = "selesai"
			}
			fmt.Fprintf(&sb, "\n- %s: #%d %s %d/%d (%s)", k, b.id, b.mode, b.sent, b.total, state)
		}
		sbprMu.Unlock()
		return store.ReplyText(ctx, mctx, sb.String())
	}
	b := sbprBatches[chat.String()]
	sbprMu.Unlock()
	if b == nil {
		return store.ReplyText(ctx, mctx, "Belum ada batch SBPR di grup ini.\n\n"+sbprUsage)
	}
	status := fmt.Sprintf("SBPR batch #%d (mode %s): %d/%d terkirim, %d gagal, ",
		b.id, b.mode, b.sent, b.total, b.failed)
	if b.done {
		status += fmt.Sprintf("selesai dalam %s.", b.end.Sub(b.started).Round(time.Second))
	} else {
		status += fmt.Sprintf("berjalan %s…", time.Since(b.started).Round(time.Second))
	}
	return store.ReplyText(ctx, mctx, status)
}

// sbprRender substitusi placeholder per target.
func sbprRender(template, name, nomor string) string {
	r := strings.ReplaceAll(template, "{nama}", name)
	return strings.ReplaceAll(r, "{nomor}", nomor)
}

// sbprParticipantPN mencari nomor telepon (PN) participant yang cocok.
func sbprParticipantPN(info *types.GroupInfo, tgt types.JID) string {
	for _, pt := range info.Participants {
		if store.ParticipantMatchesJID(pt, tgt) && !pt.PhoneNumber.IsEmpty() {
			return pt.PhoneNumber.User
		}
	}
	return ""
}

// sbprSenderKeys semua kunci bare-User untuk target (LID + PN bila ada),
// dipakai agar retry dari format identitas mana pun ketemu kontennya.
func sbprSenderKeys(info *types.GroupInfo, tgt types.JID) []string {
	keys := []string{tgt.ToNonAD().User}
	if pn := sbprParticipantPN(info, tgt); pn != "" && pn != keys[0] {
		keys = append(keys, pn)
	}
	return keys
}

// sbprTargetName resolving nama + nomor target. Nama: pushname kontak →
// nomor → user JID. Tak pernah "" (template tidak boleh berlubang).
func sbprTargetName(ctx context.Context, client *whatsmeow.Client, info *types.GroupInfo, tgt types.JID) (name, nomor string) {
	nomor = sbprParticipantPN(info, tgt)
	if nomor == "" {
		if b := tgt.ToNonAD(); b.Server == types.DefaultUserServer {
			nomor = b.User
		}
	}
	// Fallback nomor telepon dari group_members jika di info grup tersamar (LID).
	if nomor == "" && info != nil && client != nil {
		if gdb := store.GroupsFor(client); gdb != nil {
			if gm, err := gdb.FindGroupMember(ctx, info.JID.String(), tgt.ToNonAD().User); err == nil && gm != nil && gm.PN != "" {
				nomor = gm.PN
			}
		}
	}

	try := []types.JID{tgt}
	if nomor != "" {
		try = append(try, types.NewJID(nomor, types.DefaultUserServer))
	}
	for _, j := range try {
		if c, err := client.Store.Contacts.GetContact(ctx, j); err == nil && c.Found {
			switch {
			case c.PushName != "":
				return c.PushName, nomor
			case c.FullName != "":
				return c.FullName, nomor
			case c.FirstName != "":
				return c.FirstName, nomor
			}
		}
	}

	// Fallback ke data tersimpan di group_members (lokal)
	if info != nil && client != nil {
		if gdb := store.GroupsFor(client); gdb != nil {
			if gm, err := gdb.FindGroupMember(ctx, info.JID.String(), tgt.ToNonAD().User); err == nil && gm != nil && gm.PushName != "" {
				return gm.PushName, nomor
			}
		}
	}

	// Fallback ke direktori identitas global (florian.db)
	if users := store.Users(); users != nil {
		if nomor != "" {
			if u, err := users.FindUserByPN(ctx, nomor); err == nil && u != nil {
				if u.PushName != "" {
					return u.PushName, nomor
				}
				if u.FullName != "" {
					return u.FullName, nomor
				}
			}
		}
		if u, err := users.FindUserByLID(ctx, tgt.ToNonAD().User); err == nil && u != nil {
			if u.PushName != "" {
				return u.PushName, nomor
			}
			if u.FullName != "" {
				return u.FullName, nomor
			}
		}
	}

	if nomor != "" {
		return nomor, nomor
	}
	return tgt.ToNonAD().User, ""
}

// sbprBuildPP membangun pesan gambar foto profil target. Mengutamakan cache
// disk lokal bot (data/pp/) bila tersedia, lalu fallback ke network server WA.
// Gagal fetch/unduh/upload → fallback teks personal.
func sbprBuildPP(ctx context.Context, client *whatsmeow.Client, tgt types.JID, caption, name, nomor string) (*waE2E.Message, error) {
	fallback := func() *waE2E.Message {
		text := caption
		if text == "" {
			text = sbprRender(sbprDefaultSapa, name, nomor)
		}
		return &waE2E.Message{
			ExtendedTextMessage: &waE2E.ExtendedTextMessage{Text: proto.String(text)},
		}
	}

	var data []byte

	// 1. Cek cache foto lokal dari florian.db terlebih dahulu (hemat fetch & download dari server WA)
	if users := store.Users(); users != nil {
		var u *store.UserRecord
		if nomor != "" {
			u, _ = users.FindUserByPN(ctx, nomor)
		}
		if u == nil {
			u, _ = users.FindUserByLID(ctx, tgt.ToNonAD().User)
		}
		if u != nil && u.PPStatus == "ok" && u.PPPath != "" {
			if b, err := os.ReadFile(u.PPPath); err == nil && len(b) > 0 {
				data = b
			}
		}
	}

	// 2. Jika belum ada di lokal, fetch info dan unduh dari server WhatsApp
	if len(data) == 0 {
		ppi, err := client.GetProfilePictureInfo(ctx, tgt, nil)
		if err != nil || ppi == nil || ppi.URL == "" {
			logfmt.Warn("SBPR: PP %s tak tersedia (%v), fallback teks\n", tgt.String(), err)
			return fallback(), nil
		}
		dl, err := sbprDownloadBytes(ppi.URL)
		if err != nil {
			logfmt.Warn("SBPR: unduh PP %s gagal (%v), fallback teks\n", tgt.String(), err)
			return fallback(), nil
		}
		if err := messaging.CheckMediaBytes(dl); err != nil {
			logfmt.Warn("SBPR: PP %s invalid (%v), fallback teks\n", tgt.String(), err)
			return fallback(), nil
		}
		data = dl
	}

	uploaded, err := client.Upload(ctx, data, whatsmeow.MediaImage)
	if err != nil {
		return nil, fmt.Errorf("upload PP: %w", err)
	}
	im := &waE2E.ImageMessage{
		URL:               proto.String(uploaded.URL),
		DirectPath:        proto.String(uploaded.DirectPath),
		MediaKey:          uploaded.MediaKey,
		MediaKeyTimestamp: proto.Int64(time.Now().Unix()),
		Mimetype:          proto.String("image/jpeg"),
		FileEncSHA256:     uploaded.FileEncSHA256,
		FileSHA256:        uploaded.FileSHA256,
		FileLength:        proto.Uint64(uploaded.FileLength),
		Caption:           proto.String(caption),
		JPEGThumbnail:     messaging.InlineThumbForImage(data),
	}
	if cfg, _, cerr := image.DecodeConfig(bytes.NewReader(data)); cerr == nil && cfg.Width > 0 {
		im.Width = proto.Uint32(uint32(cfg.Width))
		im.Height = proto.Uint32(uint32(cfg.Height))
	}
	return &waE2E.Message{ImageMessage: im}, nil
}

// sbprDownloadBytes mengunduh URL ke memori dengan batas ukuran.
func sbprDownloadBytes(url string) ([]byte, error) {
	httpClient := &http.Client{Timeout: sbprPPTimeout}
	resp, err := httpClient.Get(url)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("status HTTP %d", resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, sbprMaxPPBytes+1))
}

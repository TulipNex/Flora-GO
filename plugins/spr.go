package plugins

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"time"

	whatsmeow "github.com/polymorfa/hypermeow"
	"github.com/polymorfa/hypermeow/proto/waE2E"
	"github.com/polymorfa/hypermeow/proto/waMsgApplication"
	hstore "github.com/polymorfa/hypermeow/store"
	"github.com/polymorfa/hypermeow/types"
	"github.com/polymorfa/hypermeow/types/events"
	groupRecord "github.com/polymorfa/libsignal-protocol-go/groups/state/record"
	"google.golang.org/protobuf/proto"

	"wabot-go/internal/logfmt"
	"wabot-go/internal/store"
)

func init() {
	registerPlugin(RegisterSPR)
	// Mode "hide": balasan teks di grup dialihkan ke SPR privat, setara
	// `.spr <id-grup> <nomor-owner> <balasan> -hide` (lihat
	// sprPrivateReplyHook). Hook di-set sekali di sini.
	store.PrivateReplyHook = sprPrivateReplyHook
	// Jalur message-level: semua tipe pesan (teks, media, interaktif) yang
	// dikirim lewat store.SendMessage dialihkan ke SPR privat bila mode hide.
	store.PrivateSendHook = sprPrivateSendHook
}

// RegisterSPR mendaftarkan command ".spr" (Send Private Reply, owner-only).
// Seperti .voicecall, command ini masuk CategoryOwner: otomatis hidden dari menu
// non-owner dan diblokir di clone (jadibot).
func RegisterSPR(r *Registry) {
	r.Register(Command{
		Name:        "spr",
		Description: "Kirim private reply grup per-target (owner). .spr @target <pesan> [| <decoy>] atau -all",
		Category:    CategoryOwner,
		Handler:     handleSPR,
	})
}

// Batas dan perilaku SPR.
const (
	// sprMaxTargets adalah ukuran SATU chunk kirim, bukan batas total
	// target per command. Satu perintah SPR = satu kirim selektif ke grup
	// (sprSendPrivate) + satu entri retry; karena itu target di atas
	// batas ini otomatis dipecah jadi beberapa chunk (tiap chunk message
	// ID + entri retry sendiri). Tanpa pemecahan, satu kirim ke grup
	// besar (700-1000 member) bisa kena rate-limit / ban.
	sprMaxTargets = 300
	// sprSendDelay jeda antar chunk kirim.
	sprSendDelay = 400 * time.Millisecond
	// sprEntryTTL umur entri decoy/retry. Retry WhatsApp normalnya masuk
	// dalam hitungan detik/menit; 24 jam batas aman sebelum map dibersihkan.
	sprEntryTTL = 24 * time.Hour
	// sprMaxEntries pagu entri in-memory (fail-safe kalau bot dipakai agresif).
	sprMaxEntries = 500
)

// sprEntry menyimpan konteks satu pesan SPR yang sudah dikirim, dipakai
// untuk menjawab retry receipt: target → isi asli, non-target → decoy
// (atau retry-nya ditolak bila tanpa decoy).
type sprEntry struct {
	// targets berisi bare-User (tanpa device/server) semua target, dari
	// KEDUA format identitas (LID dan PN) supaya cocok dengan Sender
	// maupun SenderAlt di receipt.
	targets  map[string]bool
	original *waE2E.Message
	decoy    *waE2E.Message // nil bila tanpa decoy
	hasDecoy bool
	// perSender, bila non-nil (mode SBPR: satu message ID, isi beda per
	// target), memetakan bare-User → pesan personal target itu. Dipakai
	// sebelum logika target/decoy biasa.
	perSender map[string]*waE2E.Message
	created   time.Time
}

var (
	sprMu      sync.Mutex
	sprRetryMu sync.Mutex
	sprEntries = map[string]*sprEntry{}
)

func sprKey(chat types.JID, id types.MessageID) string {
	return chat.String() + "\x00" + string(id)
}

// sprRememberTargetUsers membangun set bare-User dari daftar JID target,
// termasuk LID dan PN bila tersedia dari info grup.
func sprRememberTargetUsers(info *types.GroupInfo, targets []types.JID) map[string]bool {
	out := make(map[string]bool, len(targets)*2)
	for _, t := range targets {
		bare := t.ToNonAD()
		if !bare.IsEmpty() {
			out[bare.User] = true
		}
		if info != nil {
			if pn := sbprParticipantPN(info, t); pn != "" {
				out[pn] = true
			}
		}
	}
	return out
}

// sprSenderIsTarget true bila pengirim receipt adalah salah satu target
// (cocok Sender atau SenderAlt — grup mode LID vs PN).
func sprSenderIsTarget(targets map[string]bool, sender, senderAlt types.JID) bool {
	if targets == nil {
		return false
	}
	if !sender.IsEmpty() && targets[sender.ToNonAD().User] {
		return true
	}
	return !senderAlt.IsEmpty() && targets[senderAlt.ToNonAD().User]
}

func sprLookupPerSenderMap(perSender map[string]*waE2E.Message, sender, senderAlt types.JID) *waE2E.Message {
	if perSender == nil {
		return nil
	}
	if !sender.IsEmpty() {
		if c, ok := perSender[sender.ToNonAD().User]; ok {
			return c
		}
	}
	if !senderAlt.IsEmpty() {
		if c, ok := perSender[senderAlt.ToNonAD().User]; ok {
			return c
		}
	}
	return nil
}

func msgSenderKey(msg *waE2E.Message) *waE2E.SenderKeyDistributionMessage {
	if msg == nil {
		return nil
	}
	if msg.DeviceSentMessage != nil && msg.DeviceSentMessage.Message != nil {
		return msg.DeviceSentMessage.Message.SenderKeyDistributionMessage
	}
	return msg.SenderKeyDistributionMessage
}

func restoreSenderKey(msg *waE2E.Message, skdm *waE2E.SenderKeyDistributionMessage) {
	if msg == nil {
		return
	}
	if msg.DeviceSentMessage != nil && msg.DeviceSentMessage.Message != nil {
		msg.DeviceSentMessage.Message.SenderKeyDistributionMessage = skdm
		return
	}
	msg.SenderKeyDistributionMessage = skdm
}

func clearSenderKey(msg *waE2E.Message) {
	if msg == nil {
		return
	}
	if msg.DeviceSentMessage != nil && msg.DeviceSentMessage.Message != nil {
		msg.DeviceSentMessage.Message.SenderKeyDistributionMessage = nil
		return
	}
	msg.SenderKeyDistributionMessage = nil
}

func sprEnsureDeviceSent(msg *waE2E.Message, receipt *events.Receipt) {
	if msg == nil || receipt == nil || !receipt.IsFromMe {
		return
	}
	if msg.DeviceSentMessage != nil && msg.DeviceSentMessage.Message != nil {
		return
	}
	inner := proto.Clone(msg).(*waE2E.Message)
	msg.Reset()
	msg.DeviceSentMessage = &waE2E.DeviceSentMessage{
		DestinationJID: proto.String(receipt.Chat.String()),
		Message:        inner,
	}
}

// sprPruneLocked menghapus entri kadaluarsa. Pemanggil WAJIB pegang sprMu.
func sprPruneLocked() {
	now := time.Now()
	for k, e := range sprEntries {
		if e.created.IsZero() {
			continue
		}
		if now.Sub(e.created) > sprEntryTTL {
			delete(sprEntries, k)
		}
	}
	if len(sprEntries) < sprMaxEntries {
		return
	}
	// Masih penuh (serbuan < TTL): buang yang tertua sampai di bawah pagu.
	for len(sprEntries) >= sprMaxEntries {
		var oldest string
		var oldestAt time.Time
		first := true
		for k, e := range sprEntries {
			if first || e.created.Before(oldestAt) {
				oldest, oldestAt, first = k, e.created, false
			}
		}
		if oldest == "" {
			break
		}
		delete(sprEntries, oldest)
	}
}

// InitSPR memasang hook retry untuk SPR pada client. WAJIB dipanggil dari
// main.go sebelum Connect (sejajar InitCallClient): membungkus
// PreRetryCallback (tukar isi per penerima retry) dan GetMessageForRetry
// (fallback isi asli bila cache library sudah terbuang). Callback lama
// yang sudah terpasang tetap dirantai, bukan dioverwrite buta.
var (
	sprInitMu   sync.Mutex
	sprInitDone = map[*whatsmeow.Client]bool{}
)

func InitSPR(wa *whatsmeow.Client) {
	sprInitMu.Lock()
	defer sprInitMu.Unlock()
	if sprInitDone[wa] {
		return
	}
	sprInitDone[wa] = true

	prevRetry := wa.PreRetryCallback
	wa.PreRetryCallback = func(receipt *events.Receipt, id types.MessageID, retryCount int, msg *waE2E.Message) bool {
		if done, allow := sprHandleRetry(receipt, id, msg); done {
			return allow
		}
		if prevRetry != nil {
			return prevRetry(receipt, id, retryCount, msg)
		}
		return true
	}

	prevGet := wa.GetMessageForRetry
	wa.GetMessageForRetry = func(requester, to types.JID, id types.MessageID) *waE2E.Message {
		if m := sprContentFor(requester, to, id); m != nil {
			return m
		}
		if prevGet != nil {
			return prevGet(requester, to, id)
		}
		return nil
	}
}

// sprHandleRetry menjawab satu retry receipt untuk pesan SPR.
// Balikan done=false berarti bukan pesan SPR (teruskan ke callback lama).
//
// PENTING: isi *msg SELALU ditulis ulang eksplisit (bukan cuma saat decoy),
// karena msg adalah pointer ke cache library — jawaban retry sebelumnya
// untuk penerima lain bisa saja sudah menukar isinya (cache pollution).
func sprHandleRetry(receipt *events.Receipt, id types.MessageID, msg *waE2E.Message) (done, allow bool) {
	if msg == nil {
		return false, true
	}
	sprRetryMu.Lock()
	defer sprRetryMu.Unlock()

	sprMu.Lock()
	sprPruneLocked()
	e, ok := sprEntries[sprKey(receipt.Chat, id)]
	var targets map[string]bool
	var perSender map[string]*waE2E.Message
	var original, decoy *waE2E.Message
	var hasDecoy bool
	if ok {
		targets = e.targets
		if e.perSender != nil {
			perSender = make(map[string]*waE2E.Message, len(e.perSender))
			for k, v := range e.perSender {
				perSender[k] = v
			}
		}
		original = e.original
		decoy = e.decoy
		hasDecoy = e.hasDecoy
	}
	sprMu.Unlock()
	if !ok {
		return false, true
	}

	isTarget := sprSenderIsTarget(targets, receipt.Sender, receipt.SenderAlt)
	if isTarget {
		// Mode batch (SBPR): konten personal per pengirim.
		if perSender != nil {
			if c := sprLookupPerSenderMap(perSender, receipt.Sender, receipt.SenderAlt); c != nil {
				skdm := msgSenderKey(msg)
				sprSwapMessage(msg, c)
				restoreSenderKey(msg, skdm)
				sprEnsureDeviceSent(msg, receipt)
				return true, true
			}
			// Target yang kontennya belum dibangun (batch masih berjalan):
			// tolak, klien akan retry lagi nanti.
			return true, false
		}
		// Pertahankan SKDM yang ditempel library (target berhak atas kunci).
		skdm := msgSenderKey(msg)
		sprSwapMessage(msg, original)
		restoreSenderKey(msg, skdm)
		sprEnsureDeviceSent(msg, receipt)
	} else if hasDecoy {
		sprSwapMessage(msg, decoy)
		// Cabut SKDM kunci terkini yang ditempel library SEBELUM callback
		// (retry.go menempelkannya dulu, baru memanggil PreRetryCallback):
		// untuk 1 target / target terakhir, itu persis kunci yang mengunci
		// bubble asli — kalau ikut terkirim, penerima decoy bisa
		// mendekripsi bubble aslinya juga (bocor lewat pintu belakang).
		clearSenderKey(msg)
		sprEnsureDeviceSent(msg, receipt)
		logfmt.Warn("SPR: retry %s dari non-target %s dijawab decoy\n", id, receipt.Sender.String())
	} else {
		// Tanpa decoy: retry non-target DITOLAK (tidak dijawab apa-apa).
		logfmt.Warn("SPR: retry %s dari non-target %s ditolak (tanpa decoy)\n", id, receipt.Sender.String())
		return true, false
	}
	return true, true
}

// sprSwapMessage menukar isi pesan retry dengan salinan src TANPA
// menyalin mutex internal protobuf (go vet copylocks): Reset + Merge.
func sprSwapMessage(dst, src *waE2E.Message) {
	dst.Reset()
	proto.Merge(dst, proto.Clone(src))
}

// sprLookupPerSender mencari konten personal untuk pengirim receipt
// (cocok Sender dulu, lalu SenderAlt). Nil bila tidak ada.
func sprLookupPerSender(e *sprEntry, sender, senderAlt types.JID) *waE2E.Message {
	if !sender.IsEmpty() {
		if c, ok := e.perSender[sender.ToNonAD().User]; ok {
			return c
		}
	}
	if !senderAlt.IsEmpty() {
		if c, ok := e.perSender[senderAlt.ToNonAD().User]; ok {
			return c
		}
	}
	return nil
}

// sprContentFor mengembalikan salinan konten untuk fallback
// GetMessageForRetry: konten personal bila requester terdaftar di batch,
// kalau tidak isi asli entri (nil bila bukan pesan SPR/batch).
func sprContentFor(requester, chat types.JID, id types.MessageID) *waE2E.Message {
	sprMu.Lock()
	defer sprMu.Unlock()
	sprPruneLocked()
	e, ok := sprEntries[sprKey(chat, id)]
	if !ok {
		return nil
	}
	if e.perSender != nil && !requester.IsEmpty() {
		if c, hit := e.perSender[requester.ToNonAD().User]; hit {
			return proto.Clone(c).(*waE2E.Message)
		}
		return nil
	}
	if e.original == nil {
		return nil
	}
	// Jangan bocor ke non-target pada mode biasa.
	if len(e.targets) > 0 && !requester.IsEmpty() && !e.targets[requester.ToNonAD().User] {
		return nil
	}
	return proto.Clone(e.original).(*waE2E.Message)
}

// ---------------------------------------------------------------------------
// Pengiriman selektif-SKDM
// ---------------------------------------------------------------------------
//
// sendGroup internal hypermeow selalu: rotasi sender key (builder.Create),
// enkripsi skmsg, sebar SKDM pairwise ke `participants`, lalu kirim stanza
// ke grup. Dengan participants = [satu target], hanya target yang dapat
// SKDM — anggota lain menerima skmsg yang tak bisa didekripsi ("setiap
// target dikirim berurutan dengan rotasi sender key sendiri").
//
// Jalur ini diakses lewat DangerousInternals karena API publik SendMessage
// selalu memakai daftar member penuh. Satu-satunya parameter tak-eksport
// (nodeExtraParams) diisi zero value via reflection; field-fieldnya
// (bot/meta/additionalNodes/addressingMode/peerRecipientPN) tidak relevan
// untuk pesan teks grup biasa. Signature divalidasi tiap panggilan supaya
// ketidakcocokan versi hypermeow gagal eksplisit, bukan diam-diam.
func sprSendGroupSelective(ctx context.Context, client *whatsmeow.Client, ownID, chat types.JID, targets []types.JID, id types.MessageID, message *waE2E.Message, hideDecryptFail bool, deviceMode string) (string, error) {
	if len(targets) == 0 {
		return "", fmt.Errorf("target kosong")
	}
	di := client.DangerousInternals()
	mv := reflect.ValueOf(di).MethodByName("SendGroup")
	if !mv.IsValid() {
		return "", fmt.Errorf("hypermeow tak punya DangerousInternals.SendGroup (versi library berubah?)")
	}
	mt := mv.Type()
	if mt.NumIn() != 8 || mt.NumOut() != 3 {
		return "", fmt.Errorf("signature SendGroup berubah (%d in/%d out), batal kirim aman", mt.NumIn(), mt.NumOut())
	}
	timings := reflect.New(mt.In(6).Elem()) // *MessageDebugTimings non-nil (dipakai internal)
	// Susun nodeExtraParams via refleksi agar field decryptFailHide bisa
	// diisi tanpa import tipe unexported hypermeow.
	extra := reflect.New(mt.In(7)).Elem()
	if f := extra.FieldByName("DecryptFailHide"); f.IsValid() && f.CanSet() {
		f.SetBool(hideDecryptFail)
	}
	if f := extra.FieldByName("DeviceMode"); f.IsValid() && f.CanSet() {
		f.SetString(deviceMode)
	}
	out := mv.Call([]reflect.Value{
		reflect.ValueOf(ctx),
		reflect.ValueOf(ownID),
		reflect.ValueOf(chat),
		reflect.ValueOf(targets),
		reflect.ValueOf(id),
		reflect.ValueOf(message),
		timings,
		extra,
	})
	if errVal := out[2]; !errVal.IsNil() {
		return "", errVal.Interface().(error)
	}
	phash, _ := out[0].Interface().(string)
	// Daftarkan ke recent-message store supaya retry receipt bisa dijawab
	// (setara addRecentMessage di jalur SendMessage publik).
	if err := di.AddRecentMessage(ctx, chat, id, message, (*waMsgApplication.MessageApplication)(nil)); err != nil {
		logfmt.Warn("SPR: gagal catat recent message %s: %v\n", id, err)
	}
	return phash, nil
}

// sprResetSenderKey mereset record sender key bot untuk grup ini sehingga
// builder.Create berikutnya terpaksa mint kunci BARU (rotasi beneran).
//
// Latar (wajib dibaca sebelum mengubah): Create di library itu get-or-create,
// BUKAN rotate. Tanpa reset, kiriman "selektif" me-reuse kunci lama yang
// sudah dipegang semua member dari traffic normal sebelumnya → SKDM selektif
// jadi pajangan dan semua orang dekripsi langsung (insiden: semua HP lihat
// isi asli). Trik Put(nil) GAGAL (kolom sender_key NOT NULL, error 1299),
// jadi yang ditulis adalah record KOSONG yang valid: serializer JSON
// me-round-trip-nya jadi `{"SenderKeyStates":[]}` → Load mem-parse kembali
// jadi record kosong → IsEmpty()==true → Create mint baru (lihat
// store/signal.go:214-223 dan groups/state/record/SenderKeyRecord.go).
// Nama record direplika persis dari sendGroup internal: group = JID chat,
// sender = signal address milik sendiri (getOwnLID = LID bila ada).
func sprResetSenderKey(ctx context.Context, client *whatsmeow.Client, chat types.JID) error {
	own := client.Store.GetLID()
	if own.IsEmpty() {
		return fmt.Errorf("LID bot belum siap")
	}
	ser := hstore.SignalProtobufSerializer
	empty := groupRecord.NewSenderKey(ser.SenderKeyRecord, ser.SenderKeyState)
	blob := empty.Serialize()
	if len(blob) == 0 {
		return fmt.Errorf("serialisasi record kosong gagal")
	}
	sender := own.SignalAddress().String()
	return client.Store.SenderKeys.PutSenderKey(ctx, chat.String(), sender, blob)
}

// sprSendPrivate mengirim satu pesan di grup yang hanya bisa dibaca targets.
// Urutan: reset sender key -> kirim selektif -> catat entri retry -> reset
// lagi. Sinkron; pemanggil boleh membungkus goroutine. Mengembalikan message
// ID ("" bila gagal). Dipakai .spr dan hook balasan privat mode "hide",
// supaya keduanya memakai jalur yang sama (bukan duplikasi).
func sprSendPrivate(ctx context.Context, client *whatsmeow.Client, info *types.GroupInfo, chat types.JID, id types.MessageID, targets []types.JID, msg, decoy *waE2E.Message, hasDecoy bool, hideDecryptFail bool, deviceMode string) (types.MessageID, error) {
	ownID, ok := sprOwnID(client, info)
	if !ok {
		return "", fmt.Errorf("identitas bot belum siap")
	}
	// id kosong = generate baru; id terisi dipakai apa adanya — penting untuk
	// pesan yang ID-nya dirujuk pesan lain (mis. induk album: anak-anak
	// mengasosiasikan diri ke ID ini, jadi ID harus sama dengan yang
	// pemanggil tentukan lewat SendRequestExtra).
	msgID := id
	if msgID == "" {
		msgID = client.GenerateMessageID()
	}
	sendErr := func() error {
		if err := sprResetSenderKey(ctx, client, chat); err != nil {
			return err
		}
		if _, err := sprSendGroupSelective(ctx, client, ownID, chat, targets, msgID, proto.Clone(msg).(*waE2E.Message), hideDecryptFail, deviceMode); err != nil {
			return err
		}
		sprMu.Lock()
		sprPruneLocked()
		sprEntries[sprKey(chat, msgID)] = &sprEntry{
			targets:  sprRememberTargetUsers(info, targets),
			original: proto.Clone(msg).(*waE2E.Message),
			decoy:    decoy,
			hasDecoy: hasDecoy,
			created:  time.Now(),
		}
		sprMu.Unlock()
		return nil
	}()
	// Putus rantai segera, apapun hasil kirim, supaya jendela kunci menyusut.
	if err := sprResetSenderKey(ctx, client, chat); err != nil {
		logfmt.Warn("SPR: gagal reset kunci pasca-kirim: %v\n", err)
	}
	if sendErr != nil {
		return "", sendErr
	}
	return msgID, nil
}

// sprPrivateReplyHook mengalihkan balasan teks di grup ke jalur privat SPR
// bila mode bot = "hide". Dipanggil store lewat PrivateReplyHook di awal
// setiap helper teks (ReplyText/SendText/dll).
//
// Format kirim setara `.spr <id> <nomor> <pesan> -hide`:
//   - id = grup tempat command dijalankan (mctx.Chat),
//   - nomor = owner (pengirim command),
//   - pesan = teks balasan bot,
//   - -hide aktif, TANPA decoy (hasDecoy=false).
//
// Non-target yang me-retry ditolak hook (tanpa decoy), dan node enc membawa
// decrypt-fail="hide" sehingga indikator gagal dekripsi disembunyikan.
//
// Syarat aktif: chat adalah grup, mode = "hide", pengirim = owner. Bila salah
// satu tidak terpenuhi, kembalikan (false, nil) supaya balasan dikirim normal.
// Bila syarat terpenuhi, balasan HANYA dikirim privat — tidak pernah fallback
// ke kiriman publik, supaya isi privat tidak bocor ke grup. Kegagalan privat
// dikembalikan sebagai error dengan handled=true, sehingga pemanggil tidak
// mengirim apa-apa ke grup.
func sprPrivateReplyHook(ctx context.Context, mctx *store.MessageContext, text string) (bool, error) {
	if mctx == nil || mctx.Client == nil || !mctx.IsGroup() {
		return false, nil
	}
	mode, err := store.GroupsFor(mctx.Client).GetBotMode(ctx)
	if err != nil || mode != store.BotModeHide {
		return false, nil
	}
	if !IsOwner(mctx) {
		return false, nil
	}
	info, err := sprGroupInfo(ctx, mctx, mctx.Chat)
	if err != nil {
		return true, fmt.Errorf("balasan privat gagal: info grup tak tersedia: %v", err)
	}
	// Target = pengirim command (owner). Coba Sender, lalu SenderAlt.
	var target types.JID
	if c, ok := sprCanonicalJID(info, mctx.Sender); ok {
		target = c
	} else if mctx.RawEvt != nil {
		if c, ok := sprCanonicalJID(info, mctx.RawEvt.Info.SenderAlt); ok {
			target = c
		}
	}
	if target.IsEmpty() {
		return true, fmt.Errorf("balasan privat gagal: owner tak ditemukan di grup")
	}
	privMsg := &waE2E.Message{
		ExtendedTextMessage: &waE2E.ExtendedTextMessage{
			Text: proto.String(text),
		},
	}
	if mctx.RawEvt != nil && mctx.RawEvt.Info.ID != "" {
		privMsg.ExtendedTextMessage.ContextInfo = &waE2E.ContextInfo{
			StanzaID:      proto.String(mctx.RawEvt.Info.ID),
			Participant:   proto.String(mctx.Sender.String()),
			QuotedMessage: mctx.RawEvt.Message,
		}
	}
	// Setara `.spr <id> <nomor> <pesan> -hide`: tanpa decoy, hide aktif.
	msgID, err := sprSendPrivate(ctx, mctx.Client, info, mctx.Chat, "", []types.JID{target}, privMsg, nil, false, true, "all")
	if err != nil {
		return true, fmt.Errorf("balasan privat gagal: %v", err)
	}
	store.LogOutgoing(mctx, "spr-hide", text)
	store.TrackBotMessageID(string(msgID), text)
	if store.IsMainClient(mctx.Client) {
		store.ArchiveOutgoingMessage(mctx.Chat.String(), string(msgID), privMsg)
	}
	return true, nil
}

// sprPrivateSendHook adalah versi message-level dari sprPrivateReplyHook:
// menerima waE2E.Message apa pun — teks, media (gambar/video/audio/dokumen/
// stiker), maupun interaktif (carousel, A2UI/Bloks, tombol, list, polling) —
// dan mengirimnya privat via SPR bila mode=hide + grup + owner. Dipanggil
// store lewat PrivateSendHook dari store.SendMessage.
//
// Ini mengikuti pola sendPrivateRelay (SPRNIXELV1, ValdazGT): satu fungsi
// kirim yang tidak peduli tipe pesan — payload apa pun di-encode lalu
// dienkripsi dengan sender key yang hanya didistribusikan ke target
// (include owner), dengan decrypt-fail="hide" dan mediatype di node enc.
// HyperMeow sudah menaruh mediatype di skmsg untuk pesan media (sendGroup),
// jadi jalur SPR di sini sudah generik per tipe pesan.
//
// Pesan protokol/aksi (ProtocolMessage, SenderKeyDistributionMessage) TIDAK
// disembunyikan — revoke, member label, chat theme, dan sejenisnya harus
// terkirim publik supaya fungsinya jalan. Hook ini HANYA mengirim dan
// mengembalikan ID pesan; bookkeeping tetap tanggung jawab pemanggil
// (pemanggil memakai ID yang dikembalikan untuk LogOutgoing/TrackBotMedia).
// Bila syarat tidak terpenuhi, kembalikan (false, "", nil) supaya pesan
// dikirim normal. Bila syarat terpenuhi, pesan HANYA dikirim privat — tidak
// pernah fallback ke kiriman publik, supaya isi privat tidak bocor ke grup.
func sprPrivateSendHook(ctx context.Context, mctx *store.MessageContext, msg *waE2E.Message, extra ...whatsmeow.SendRequestExtra) (bool, types.MessageID, error) {
	if mctx == nil || mctx.Client == nil || !mctx.IsGroup() || msg == nil {
		return false, "", nil
	}
	if msg.ProtocolMessage != nil || msg.SenderKeyDistributionMessage != nil {
		return false, "", nil
	}
	mode, err := store.GroupsFor(mctx.Client).GetBotMode(ctx)
	if err != nil || mode != store.BotModeHide {
		return false, "", nil
	}
	if !IsOwner(mctx) {
		return false, "", nil
	}
	info, err := sprGroupInfo(ctx, mctx, mctx.Chat)
	if err != nil {
		return true, "", fmt.Errorf("kirim privat gagal: info grup tak tersedia: %v", err)
	}
	// Target = pengirim command (owner). Coba Sender, lalu SenderAlt.
	var target types.JID
	if c, ok := sprCanonicalJID(info, mctx.Sender); ok {
		target = c
	} else if mctx.RawEvt != nil {
		if c, ok := sprCanonicalJID(info, mctx.RawEvt.Info.SenderAlt); ok {
			target = c
		}
	}
	if target.IsEmpty() {
		return true, "", fmt.Errorf("kirim privat gagal: owner tak ditemukan di grup")
	}
	// Setara `.spr <id> <nomor> <pesan> -hide`: tanpa decoy, hide aktif.
	// msg dikirim apa adanya (tipe apa pun); retry target mendapat isi yang
	// sama dari entry SPR, retry non-target ditolak (tanpa decoy).
	// Teruskan ID kustom pemanggil (bila ada di extra) supaya pesan yang
	// ID-nya dirujuk pesan lain (mis. induk album) tetap konsisten.
	var id types.MessageID
	if len(extra) > 0 && extra[0].ID != "" {
		id = types.MessageID(extra[0].ID)
	}
	msgID, err := sprSendPrivate(ctx, mctx.Client, info, mctx.Chat, id, []types.JID{target}, msg, nil, false, true, "all")
	if err != nil {
		return true, "", fmt.Errorf("kirim privat gagal: %v", err)
	}
	return true, msgID, nil
}

// ---------------------------------------------------------------------------
// Handler
// ---------------------------------------------------------------------------

const sprUsage = "*SPR - Send Private Reply*\n" +
	"Bisik ke target di grup. Hanya target baca isi asli.\n" +
	"\n" +
	"Command hanya via chat private ke bot.\n" +
	"Grup pakai ID dari .listgrup, target pakai nomor telepon.\n" +
	"\n" +
	"`Format dasar`\n" +
	".spr <id> [argumen]\n" +
	"\n" +
	"---------------\n" +
	"\n" +
	"*ARGUMEN*\n" +
	"\n" +
	"`Aturan`\n" +
	"Kirim satu bubble privat ke target.\n" +
	"\n" +
	"<nomor> <pesan>\n" +
	"\n" +
	"```ID    : dari .listgrup\n" +
	"Nomor : 628xxx tanpa +\n" +
	"Pesan : teks biasa```\n" +
	"\n" +
	"---------------\n" +
	"\n" +
	"`Decoy`\n" +
	"Target baca asli, lainnya baca decoy.\n" +
	"\n" +
	"<nomor> <asli> | <decoy>\n" +
	"\n" +
	"---------------\n" +
	"\n" +
	"`Media`\n" +
	"Reply ke pesan media (atau lampirkan media ke command) → SPR mengirim media itu ke target. Teks setelah target jadi caption.\n" +
	"\n" +
	"<nomor> <caption>\n" +
	"\n" +
	"---------------\n" +
	"\n" +
	"`Hide`\n" +
	"Non-target tidak melihat apa-apa.\n" +
	"\n" +
	"<nomor> <pesan> [mode]\n" +
	"\n" +
	"```-hide     : sembunyi total\n" +
	"-showfail : tampil menunggu```\n" +
	"\n" +
	"> Tanpa [mode], dianggap -hide.\n" +
	"\n" +
	"---------------\n" +
	"\n" +
	"`Device`\n" +
	"Pilih perangkat target yang menerima pesan.\n" +
	"\n" +
	"<nomor> <pesan> [device]\n" +
	"\n" +
	"```-alldevices : semua\n" +
	"-primary    : utama\n" +
	"-secondary  : tertaut```\n" +
	"\n" +
	"> Argumen kosong akan dianggap sebagai -alldevices.\n" +
	"\n" +
	"---------------\n" +
	"\n" +
	"`Multi`\n" +
	"Kirim ke beberapa target sekaligus.\n" +
	"\n" +
	"[-i | -e] <nomor...> <pesan>\n" +
	"\n" +
	"```-i      : hanya disebut\n" +
	"-e      : kecuali nomor```\n" +
	"\n" +
	"---------------\n" +
	"\n" +
	"`Semua`\n" +
	"Kirim ke semua member grup.\n" +
	"\n" +
	"-all <pesan> [-e <nomor>]\n" +
	"\n" +
	"```Target : nomor, @me```\n" +
	"\n" +
	"> Maks: 300/kirim, otomatis di-chunk\n" +
	"\n" +
	"---------------\n" +
	"\n" +
	"`Debug`\n" +
	"Tampilkan info teknis grup.\n" +
	"\n" +
	"debug\n" +
	"\n" +
	"---------------\n" +
	"\n" +
	"`Catatan`\n" +
	"- Tanpa decoy: non-target tidak melihat apa-apa\n" +
	"- Dengan decoy: non-target melihat decoy\n" +
	"- Grup mode LID: sync dulu (.userdb sync) supaya nomor ketemu\n" +
	"- Command hanya via chat private ke bot\n" +
	"\n" +
	"---------------"

func handleSPR(ctx context.Context, mctx *store.MessageContext) error {
	if msg := requireOwner(mctx); msg != "" {
		return store.ReplyText(ctx, mctx, msg)
	}
	if mctx.IsGroup() {
		return store.ReplyText(ctx, mctx, "Command ini hanya bisa dipakai via chat private ke bot.")
	}
	raw := strings.TrimSpace(mctx.RawArgs)
	if raw == "" {
		return store.ReplyText(ctx, mctx, sprUsage)
	}
	fields := strings.Fields(raw)
	if len(fields) == 0 {
		return store.ReplyText(ctx, mctx, sprUsage)
	}
	chat, _, err := sprResolveGroupID(ctx, mctx, fields[0])
	if err != nil {
		return store.ReplyText(ctx, mctx, err.Error())
	}
	rest := strings.TrimSpace(strings.Join(fields[1:], " "))
	rest = sprNormalizePhoneArgs(rest)
	p := parseSPRArgs(rest)
	if p.isDebug {
		return sprReplyDebug(ctx, mctx, chat)
	}

	info, err := sprGroupInfo(ctx, mctx, chat)
	if err != nil {
		return store.ReplyText(ctx, mctx, fmt.Sprintf("Gagal ambil data grup: %v", err))
	}
	if isCommunityAnnouncementGroup(info) {
		return store.ReplyText(ctx, mctx, "Fitur ini hanya untuk grup biasa.")
	}

	// Mention terparse untuk pemetaan @user → JID beneran.
	mentions := sprParseMentions(mctx)

	includes, failInc := sprResolveTokenList(mctx, mentions, p.includes)
	excludes, failExc := sprResolveTokenList(mctx, mentions, p.excludes)

	// Tanpa token target sama sekali: pakai pesan yang di-reply.
	if p.quotedOnly {
		if q := mctx.QuotedParticipant(); q != "" {
			if jid, err := types.ParseJID(q); err == nil {
				includes = append(includes, jid)
			}
		}
	}
	if len(includes) == 0 && !p.hasExclude && !p.hasAll {
		detail := ""
		if len(failInc) > 0 {
			detail = " Target tak dikenal: " + strings.Join(failInc, " ")
		}
		return store.ReplyText(ctx, mctx, "Tak ada target valid. Tulis nomornya (628xxx) atau tag member (@user)."+detail+"\n\n"+sprUsage)
	}
	hasMedia := sprSourceMediaMessage(mctx) != nil
	if p.message == "" && !hasMedia && !(p.hasDecoy && p.decoy != "") {
		return store.ReplyText(ctx, mctx, "Pesan kosong.\n\n"+sprUsage)
	}

	// Bangun target final: kanonikalisasi ke JID participant grup (bentuk
	// @lid/@pn sesuai mode grup) + saring non-member dan bot sendiri.
	targets, skippedNonMember := sprBuildTargets(mctx.Client, info, p, includes, excludes)
	skipped := skippedNonMember + len(failInc) + len(failExc)

	if len(targets) == 0 {
		return store.ReplyText(ctx, mctx, "Tak ada target valid (mungkin bukan member grup atau hanya bot).")
	}
	// Target di atas sprMaxTargets TIDAK ditolak: dipecah jadi chunk-chunk
	// (tiap chunk satu kirim + satu entri retry) di goroutine bawah.

	// ownID mengikuti addressing mode grup (cermin logika SendMessage).
	// Cek kesiapan identitas di sini; pengiriman ulang dihitung sendiri
	// oleh sprSendPrivate per chunk.
	if _, ok := sprOwnID(mctx.Client, info); !ok {
		return store.ReplyText(ctx, mctx, "Identitas bot belum siap, coba lagi sebentar.")
	}

	var realMsg *waE2E.Message
	var decoyMsg *waE2E.Message
	if src := sprSourceMediaMessage(mctx); src != nil {
		built, err := sprBuildMediaMessage(ctx, mctx, src, p.message)
		if err != nil {
			return store.ReplyText(ctx, mctx, fmt.Sprintf("Gagal siapkan media SPR: %v", err))
		}
		realMsg = built
	} else {
		realMsg = &waE2E.Message{
			ExtendedTextMessage: &waE2E.ExtendedTextMessage{Text: proto.String(p.message)},
		}
	}
	if p.hasDecoy {
		decoyMsg = &waE2E.Message{
			ExtendedTextMessage: &waE2E.ExtendedTextMessage{Text: proto.String(p.decoy)},
		}
	}

	// Kirim per chunk (maks sprMaxTargets target per chunk): tiap chunk
	// satu bubble + satu entri retry (ID pesan baru), berurutan dengan
	// jeda sprSendDelay antar chunk. Chunk yang gagal tidak menggagalkan
	// chunk lain; kegagalan dilaporkan di akhir.
	chunks := sprChunkTargets(targets, sprMaxTargets)
	origin := mctx.Chat
	_ = store.ReplyText(ctx, mctx, fmt.Sprintf("SPR dimulai: %d target dalam %d kirim.", len(targets), len(chunks)))

	go func(mctx *store.MessageContext, chat types.JID, info *types.GroupInfo, p sprParsed, targets []types.JID, chunks [][]types.JID, realMsg, decoyMsg *waE2E.Message) {
		bg := context.Background()
		client := mctx.Client
		sentTargets, failedTargets := 0, 0
		var firstErr error
		for i, ch := range chunks {
			if i > 0 {
				time.Sleep(sprSendDelay)
			}
			// Jalur kirim yang sama dipakai hook balasan privat mode "hide"
			// (sprSendPrivate): ID kosong = message ID baru per chunk.
			if _, err := sprSendPrivate(bg, client, info, chat, "", ch, realMsg, decoyMsg, p.hasDecoy, p.hideDecryptFail, p.deviceMode); err != nil {
				failedTargets += len(ch)
				if firstErr == nil {
					firstErr = err
				}
				continue
			}
			sentTargets += len(ch)
		}
		if sentTargets > 0 {
			store.LogOutgoing(mctx, "spr", p.message)
		}

		var msg string
		switch {
		case sentTargets == 0:
			msg = fmt.Sprintf("SPR gagal: %s", firstErr)
		case failedTargets > 0:
			msg = fmt.Sprintf("SPR terkirim ke %d dari %d target (%d kirim). %d target gagal: %s.", sentTargets, len(targets), len(chunks), failedTargets, firstErr)
		default:
			var sb strings.Builder
			fmt.Fprintf(&sb, "SPR terkirim ke %d target (%d kirim)", sentTargets, len(chunks))
			if p.hasDecoy {
				sb.WriteString(" (mode decoy on)")
			} else {
				sb.WriteString(" (tanpa decoy: non-target tak melihat apa-apa)")
			}
			sb.WriteString(".")
			if skipped > 0 {
				fmt.Fprintf(&sb, " %d token dilewati (tak dikenal/bukan member/duplikat).", skipped)
			}
			msg = sb.String()
		}
		out := &store.MessageContext{Client: client, Chat: origin}
		_ = store.SendText(bg, out, msg)
	}(mctx, chat, info, p, targets, chunks, realMsg, decoyMsg)

	return nil
}

// sprChunkTargets memecah daftar target jadi chunk-chunk sebesar size
// (chunk terakhir boleh lebih kecil, urutan dipertahankan). size <= 0
// → satu chunk utuh.
func sprChunkTargets(targets []types.JID, size int) [][]types.JID {
	if len(targets) == 0 {
		return nil
	}
	if size <= 0 || size >= len(targets) {
		return [][]types.JID{targets}
	}
	chunks := make([][]types.JID, 0, (len(targets)+size-1)/size)
	for len(targets) > size {
		chunks = append(chunks, targets[:size])
		targets = targets[size:]
	}
	return append(chunks, targets)
}

// sprReplyDebug menjawab ".spr debug": info teknis grup + status SPR.
// Read-only — tidak memutar atau memutasi sender key.
func sprReplyDebug(ctx context.Context, mctx *store.MessageContext, chat types.JID) error {
	info, err := sprGroupInfo(ctx, mctx, chat)
	if err != nil {
		return store.ReplyText(ctx, mctx, fmt.Sprintf("Gagal ambil data grup: %v", err))
	}
	lidCount := 0
	for _, pt := range info.Participants {
		if pt.JID.Server == types.HiddenUserServer {
			lidCount++
		}
	}
	sprMu.Lock()
	active := 0
	for k, e := range sprEntries {
		if strings.HasPrefix(k, chat.String()+"\x00") && time.Since(e.created) <= sprEntryTTL {
			active++
		}
	}
	sprMu.Unlock()
	hook := "off"
	if mctx.Client.PreRetryCallback != nil {
		hook = "on"
	}
	mode := string(info.AddressingMode)
	if mode == "" {
		mode = "pn (default)"
	}
	botLID := mctx.Client.Store.LID.String()
	if mctx.Client.Store.LID.IsEmpty() {
		botLID = "-"
	}
	botID := "-"
	if mctx.Client.Store.ID != nil {
		botID = mctx.Client.Store.ID.String()
	}
	out := fmt.Sprintf("SPR debug grup %s:\n- addressing: %s\n- member: %d (@lid: %d)\n- bot PN: %s\n- bot LID: %s\n- retry-hook: %s\n- entri SPR aktif: %d\n- rotasi: sender key baru per kirim (chunk maks %d target, -all didukung)",
		chat.User, mode, len(info.Participants), lidCount, botID, botLID, hook, active, sprMaxTargets)
	return store.ReplyText(ctx, mctx, out)
}

package plugins

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"wabot-go/internal/store"

	whatsmeow "github.com/polymorfa/hypermeow"
	"github.com/polymorfa/hypermeow/proto/waE2E"
	"github.com/polymorfa/hypermeow/types"
	"github.com/polymorfa/hypermeow/types/events"
)

func init() {
	registerPlugin(RegisterMetaAI)
}

// RegisterMetaAI mendaftarkan command `.metaai` kategori Owner: meneruskan
// pertanyaan owner/user terpercaya ke Meta AI lewat WhatsApp, lalu
// menyampaikan jawabannya kembali ke chat peminta.
//
// Tanpa API key dan tanpa ubah .env — jalurnya memakai dukungan msmsg
// HyperMeow yang sudah ter-vendor: mengirim teks ke types.NewMetaAIJID
// (867051314767696@bot) otomatis menempelkan MessageSecret + BotMetadata
// (send.go, mode bot), secret-nya tersimpan persisten di tabel
// whatsmeow_message_secrets, dan balasan msmsg didekripsi library
// sebelum sampai ke handler.
//
// PENTING: JANGAN kirim ke types.MetaAIJID (13135550002@s.whatsapp.net).
// Jalur kirim untuk server s.whatsapp.net selalu me-resolve PN ke LID
// via USync (send.go), dan nomor Meta AI tidak punya LID — kirim gagal
// dengan "recipient is not on WhatsApp". JID server bot (@bot) melewati
// cabang yang tidak me-resolve LID sama sekali. Balasan Meta AI sendiri
// tetap bisa datang sebagai salah satu dari kedua JID itu, jadi
// metaAIIsSender memeriksa keduanya.
//
// Jawaban Meta AI datang bertahap (streaming): pesan pertama hanya
// awalannya, lalu dilengkapi lewat edit pesan yang sama dan/atau pesan
// lanjutan. Karena itu balasan TIDAK langsung diteruskan — dikumpulkan
// dulu, dan baru dikirim ke peminta setelah 6 detik tanpa update baru.
func RegisterMetaAI(r *Registry) {
	r.Register(Command{
		Name:        "metaai",
		Description: "Tanya Meta AI, jawaban diteruskan ke chat ini (.metaai <pertanyaan>)",
		Category:    CategoryOwner,
		Handler:     handleMetaAI,
	})
}

// metaAITimeout batas tunggu balasan Meta AI per pertanyaan.
const metaAITimeout = 90 * time.Second

// metaAIFlushQuiet jendela tenang sebelum jawaban yang terkumpul
// diteruskan: tiap update baru (edit/pesan lanjutan) me-reset timer ini.
const metaAIFlushQuiet = 6 * time.Second

// metaAIPending satu pertanyaan yang sedang menunggu balasan Meta AI.
type metaAIPending struct {
	client     *whatsmeow.Client
	chat       types.JID // chat peminta (tempat jawaban diteruskan)
	promptID   types.MessageID
	sentAt     time.Time
	timer      *time.Timer // timeout luar 90 detik
	flushTimer *time.Timer // timer kirim jawaban setelah jendela tenang

	lastReplyID types.MessageID // ID pesan balasan yang sedang dikumpulkan
	lastText    string          // teks jawaban terbaru (lengkap sejauh ini)
	flushed     bool
}

var metaAIMu sync.Mutex
var metaAIPendingReq *metaAIPending

func handleMetaAI(ctx context.Context, mctx *store.MessageContext) error {
	if !IsOwnerOrTrusted(ctx, mctx) {
		return store.ReplyText(ctx, mctx, "Perintah ini hanya untuk owner dan user terpercaya.")
	}
	q := strings.TrimSpace(mctx.RawArgs)
	if q == "" {
		return store.ReplyText(ctx, mctx, "Format: .metaai <pertanyaan>\nContoh: .metaai apa itu fotosintesis?")
	}

	metaAIMu.Lock()
	if metaAIPendingReq != nil {
		metaAIMu.Unlock()
		return store.ReplyText(ctx, mctx, "Masih ada pertanyaan ke Meta AI yang belum dijawab, tunggu sebentar ya.")
	}
	metaAIMu.Unlock()

	promptID := whatsmeow.GenerateMessageID()
	_, err := mctx.Client.SendMessage(ctx, types.NewMetaAIJID, textMessage(q),
		whatsmeow.SendRequestExtra{ID: promptID})
	if err != nil {
		return store.ReplyText(ctx, mctx, fmt.Sprintf("Gagal mengirim ke Meta AI: %v", err))
	}

	pending := &metaAIPending{
		client:   mctx.Client,
		chat:     mctx.Chat,
		promptID: types.MessageID(promptID),
		sentAt:   time.Now(),
	}
	pending.timer = time.AfterFunc(metaAITimeout, func() {
		metaAIMu.Lock()
		if metaAIPendingReq != pending || pending.flushed {
			metaAIMu.Unlock()
			return
		}
		metaAIPendingReq = nil
		pending.flushed = true
		text := strings.TrimSpace(pending.lastText)
		metaAIMu.Unlock()
		if pending.flushTimer != nil {
			pending.flushTimer.Stop()
		}
		if text != "" {
			_, _ = pending.client.SendMessage(context.Background(), pending.chat,
				textMessage(text+"\n\n(Meta AI berhenti di tengah — jawaban mungkin belum lengkap.)"),
				whatsmeow.SendRequestExtra{ID: pending.client.GenerateMessageID()})
			return
		}
		_, _ = pending.client.SendMessage(context.Background(), pending.chat,
			textMessage("Meta AI tidak membalas dalam 90 detik, coba lagi nanti."),
			whatsmeow.SendRequestExtra{ID: pending.client.GenerateMessageID()})
	})

	metaAIMu.Lock()
	metaAIPendingReq = pending
	metaAIMu.Unlock()

	return store.ReplyText(ctx, mctx, "Pertanyaan dikirim ke Meta AI, tunggu sebentar…")
}

// metaAIFlush meneruskan jawaban yang terkumpul ke peminta dan menutup
// pending. Dipanggil setelah jendela tenang berakhir.
func metaAIFlush(pending *metaAIPending) {
	metaAIMu.Lock()
	if metaAIPendingReq != pending || pending.flushed {
		metaAIMu.Unlock()
		return
	}
	metaAIPendingReq = nil
	pending.flushed = true
	text := strings.TrimSpace(pending.lastText)
	metaAIMu.Unlock()
	pending.timer.Stop()
	if text == "" {
		return
	}
	_, err := pending.client.SendMessage(context.Background(), pending.chat,
		textMessage(text), whatsmeow.SendRequestExtra{ID: pending.client.GenerateMessageID()})
	if err != nil {
		_, _ = pending.client.SendMessage(context.Background(), pending.chat,
			textMessage(fmt.Sprintf("Meta AI sudah membalas, tapi gagal diteruskan: %v", err)),
			whatsmeow.SendRequestExtra{ID: pending.client.GenerateMessageID()})
	}
}

// HandleMetaAIReply menangkap balasan dari Meta AI dan mengumpulkannya
// sampai streaming selesai (jendela tenang), baru diteruskan ke peminta.
// Dipanggil dispatcher di awal handleMessage, sebelum gerbang
// owner/self-mode. Mengembalikan true kalau pesan ditelan (balasan Meta AI
// saat ada pending), false kalau bukan urusannya.
func HandleMetaAIReply(client *whatsmeow.Client, evt *events.Message) bool {
	if evt.Info.IsFromMe {
		return false
	}
	if !metaAIIsSender(evt) {
		return false
	}

	metaAIMu.Lock()
	pending := metaAIPendingReq
	if pending == nil || pending.flushed {
		metaAIMu.Unlock()
		return false
	}
	metaAIMu.Unlock()

	text, targetID := metaAIExtractText(evt)
	if strings.TrimSpace(text) == "" {
		// Balasan tanpa teks yang bisa dibaca (mis. hanya media):
		// jangan tutup pending, tunggu update berikutnya.
		return true
	}

	metaAIMu.Lock()
	defer metaAIMu.Unlock()
	if metaAIPendingReq != pending || pending.flushed {
		return true
	}
	if targetID != "" && pending.lastReplyID != "" && targetID == pending.lastReplyID {
		// Edit atas pesan balasan yang sama: ganti dengan versi terbaru.
		pending.lastText = text
	} else if pending.lastReplyID == "" {
		pending.lastReplyID = targetID
		pending.lastText = text
	} else {
		// Pesan balasan baru (chunk lanjutan): sambung.
		if targetID != "" {
			pending.lastReplyID = targetID
		}
		pending.lastText = strings.TrimRight(pending.lastText, "\n") + "\n" + text
	}
	if pending.flushTimer != nil {
		pending.flushTimer.Stop()
	}
	pending.flushTimer = time.AfterFunc(metaAIFlushQuiet, func() { metaAIFlush(pending) })
	return true
}

// metaAIIsSender true kalau pengirim pesan adalah Meta AI (JID lama
// s.whatsapp.net, JID bot baru, atau LID alternatifnya).
func metaAIIsSender(evt *events.Message) bool {
	for _, jid := range []types.JID{evt.Info.Sender, evt.Info.SenderAlt} {
		if jid.IsEmpty() {
			continue
		}
		if jid == types.MetaAIJID || jid == types.NewMetaAIJID {
			return true
		}
	}
	return false
}

// metaAIExtractText mengambil teks jawaban dari event balasan Meta AI dan
// ID pesan yang dituju (untuk edit, ID pesan asli yang diedit).
// Mengembalikan ("", "") kalau tidak ada teks yang bisa dibaca.
func metaAIExtractText(evt *events.Message) (string, types.MessageID) {
	msg := evt.Message
	if msg == nil {
		return "", ""
	}
	// Edit atas pesan balasan (streaming Meta AI): isi ada di EditedMessage,
	// targetnya di ProtocolMessage.Key.ID.
	if pm := msg.GetProtocolMessage(); pm != nil && pm.GetType() == waE2E.ProtocolMessage_MESSAGE_EDIT {
		edited := pm.GetEditedMessage()
		target := types.MessageID(pm.GetKey().GetID())
		return metaAIExtractTextFromMessage(edited), target
	}
	return metaAIExtractTextFromMessage(msg), evt.Info.ID
}

// metaAIExtractTextFromMessage mengambil teks dari satu pesan: teks biasa,
// caption, atau rich response (submessage teks / tabel / kode / LaTeX
// dirangkai jadi teks polos).
func metaAIExtractTextFromMessage(msg *waE2E.Message) string {
	msg = store.UnwrapMessage(msg)
	if msg == nil {
		return ""
	}
	if t := msg.GetConversation(); t != "" {
		return t
	}
	if ext := msg.GetExtendedTextMessage(); ext != nil && ext.GetText() != "" {
		return ext.GetText()
	}
	if rich := metaAIRichMessage(msg); rich != nil {
		return metaAIRichText(rich)
	}
	return ""
}

// metaAIRichMessage menemukan AIRichResponseMessage, baik langsung maupun
// di dalam BotForwardedMessage (bentuk balasan Meta AI yang umum).
func metaAIRichMessage(msg *waE2E.Message) *waE2E.AIRichResponseMessage {
	if r := msg.GetRichResponseMessage(); r != nil {
		return r
	}
	if fwd := msg.GetBotForwardedMessage(); fwd != nil {
		return fwd.GetMessage().GetRichResponseMessage()
	}
	return nil
}

// metaAIRichText merangkai isi rich response jadi teks polos.
func metaAIRichText(rich *waE2E.AIRichResponseMessage) string {
	var parts []string
	for _, sub := range rich.GetSubmessages() {
		if sub == nil {
			continue
		}
		if t := sub.GetMessageText(); t != "" {
			parts = append(parts, t)
			continue
		}
		if tbl := sub.GetTableMetadata(); tbl != nil {
			var rows []string
			for _, row := range tbl.GetRows() {
				rows = append(rows, strings.Join(row.GetItems(), " | "))
			}
			if len(rows) > 0 {
				parts = append(parts, strings.Join(rows, "\n"))
			}
			continue
		}
		if code := sub.GetCodeMetadata(); code != nil {
			var blocks []string
			for _, b := range code.GetCodeBlocks() {
				if b.GetCodeContent() != "" {
					blocks = append(blocks, b.GetCodeContent())
				}
			}
			if len(blocks) > 0 {
				parts = append(parts, strings.Join(blocks, "\n"))
			}
			continue
		}
		if latex := sub.GetLatexMetadata(); latex != nil && latex.GetText() != "" {
			parts = append(parts, latex.GetText())
			continue
		}
	}
	return strings.Join(parts, "\n")
}

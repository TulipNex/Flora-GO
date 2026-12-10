package plugins

import (
	"context"
	"fmt"
	"strings"
	"time"

	"wabot-go/internal/store"

	whatsmeow "github.com/polymorfa/hypermeow"
	"github.com/polymorfa/hypermeow/proto/waCommon"
	"github.com/polymorfa/hypermeow/proto/waE2E"
	"github.com/polymorfa/hypermeow/types"
	"google.golang.org/protobuf/proto"
)

func init() {
	registerPlugin(RegisterFakeMsg)
}

// Dua trik "pesan palsu" di grup, hasil port resep Baileys (paste Nixel):
//
//   - `.fakemsg <teks>` mengganti teks pesan yang di-reply.
//   - `.dmsg` membuat pesan yang di-reply tampil kosong (seolah terhapus)
//     tanpa perlu hak admin.
//
// Kuncinya BUKAN `Client.BuildEdit`: versi library itu membungkus
// protocolMessage ke `EditedMessage` FutureProofMessage dan mengirim dengan id
// pesan baru — tujuannya mengedit pesan kita sendiri. Trik ini butuh
// protocolMessage tipe 14 POLOS yang dikirim dengan stanza id = id pesan
// target (SendRequestExtra{ID}), sementara `Key` di dalamnya menunjuk pesan
// decoy milik bot sendiri. Server memvalidasi `Key` (pesan kita), klien
// memasang hasil edit pada stanza id (pesan orang lain) — itulah celahnya.
//
// Karena stanza id harus persis, pengiriman memakai mctx.Client.SendMessage
// LANGSUNG, bukan store.SendMessage: hook "mode hide"/SPR akan mengirim ulang
// dengan jalur lain dan id yang berbeda.
func RegisterFakeMsg(r *Registry) {
	r.Register(Command{
		Name:        "fakemsg",
		Description: "Ganti teks pesan yang di-reply (reply, grup)",
		Category:    CategoryOwner,
		Handler:     handleFakeMsg,
	})
	r.Register(Command{
		Name:        "dmsg",
		Description: "Buat pesan yang di-reply tampak terhapus (reply, grup)",
		Category:    CategoryOwner,
		Handler:     handleDmsg,
	})
}

// fakeMsgSettleDelay = jeda sebelum decoy dihapus, mengikuti resep aslinya
// (delay(100)) supaya server sempat mencatat edit lebih dulu.
const fakeMsgSettleDelay = 100 * time.Millisecond

// dmsgBlankText adalah isi pengganti untuk `.dmsg`: NUL, sehingga klien
// menampilkan pesan kosong. Bukan revoke — pesan aslinya tetap di server.
const dmsgBlankText = "\x00"

func fakeMsgHelp() string {
	return Help(HelpSpec{
		Title:   "Palsukan isi pesan",
		Cmd:     "Fakemsg",
		Formats: []string{".fakemsg <teks> (reply pesan)"},
		Contoh:  ".fakemsg rapat pindah jam 20",
		Note:    "Hanya di grup. Pesan asli tetap di server; yang berubah hanya teks yang tampil.",
	})
}

func dmsgHelp() string {
	return Help(HelpSpec{
		Title:   "Sembunyikan pesan orang lain",
		Cmd:     "Dmsg",
		Formats: []string{".dmsg (reply pesan)"},
		Note:    "Hanya di grup. Pesan tidak benar-benar terhapus — isinya diganti kosong.",
	})
}

func handleFakeMsg(ctx context.Context, mctx *store.MessageContext) error {
	if msg := requireOwner(mctx); msg != "" {
		return store.ReplyText(ctx, mctx, msg)
	}
	if !mctx.IsGroup() {
		return store.ReplyText(ctx, mctx, "Command ini hanya bisa dipakai di dalam grup.")
	}
	target := store.ExtractStanzaID(mctx.RawEvt)
	text := strings.TrimSpace(mctx.RawArgs)
	if target == "" || text == "" {
		return store.ReplyText(ctx, mctx, fakeMsgHelp())
	}
	if err := fakeEditSend(ctx, mctx, target, fakeDecoyText(), text); err != nil {
		return store.ReplyText(ctx, mctx, Fail("Gagal memalsukan pesan", err))
	}
	store.LogOutgoing(mctx, "fakemsg", text)
	return nil
}

func handleDmsg(ctx context.Context, mctx *store.MessageContext) error {
	if msg := requireOwner(mctx); msg != "" {
		return store.ReplyText(ctx, mctx, msg)
	}
	if !mctx.IsGroup() {
		return store.ReplyText(ctx, mctx, "Command ini hanya bisa dipakai di dalam grup.")
	}
	target := store.ExtractStanzaID(mctx.RawEvt)
	if target == "" {
		return store.ReplyText(ctx, mctx, dmsgHelp())
	}
	err := fakeEditSend(ctx, mctx, target, dmsgDecoyStatus(), dmsgBlankText)
	if err != nil {
		// Decoy groupStatusMessageV2 bisa ditolak server (mis. grup tanpa hak
		// status). Decoy teks biasa sudah terbukti jalan untuk .fakemsg, jadi
		// dicoba sekali sebelum menyerah.
		if fallbackErr := fakeEditSend(ctx, mctx, target, fakeDecoyText(), dmsgBlankText); fallbackErr != nil {
			return store.ReplyText(ctx, mctx, Fail("Gagal menyembunyikan pesan", fallbackErr))
		}
	}
	store.LogOutgoing(mctx, "dmsg", "")
	return nil
}

// fakeEditSend menjalankan urutan triknya: kirim decoy → kirim protocolMessage
// MESSAGE_EDIT dengan stanza id = target → jeda → hapus decoy.
func fakeEditSend(ctx context.Context, mctx *store.MessageContext, target string, decoy *waE2E.Message, newText string) error {
	decoyResp, err := mctx.Client.SendMessage(ctx, mctx.Chat, decoy)
	if err != nil {
		return fmt.Errorf("pesan decoy ditolak: %w", err)
	}

	envelope := fakeEditEnvelope(mctx.Chat, decoyResp.ID, newText)
	if _, err := mctx.Client.SendMessage(ctx, mctx.Chat, envelope,
		whatsmeow.SendRequestExtra{ID: types.MessageID(target)}); err != nil {
		fakeRevokeDecoy(ctx, mctx, decoyResp.ID)
		return fmt.Errorf("edit ditolak: %w", err)
	}

	time.Sleep(fakeMsgSettleDelay)
	fakeRevokeDecoy(ctx, mctx, decoyResp.ID)
	return nil
}

// fakeRevokeDecoy menghapus bubble decoy milik bot sendiri. Error diabaikan:
// decoy yang tertinggal hanya satu bubble kosong, bukan kegagalan trik.
func fakeRevokeDecoy(ctx context.Context, mctx *store.MessageContext, id string) {
	if id == "" {
		return
	}
	_, _ = mctx.Client.SendMessage(ctx, mctx.Chat,
		mctx.Client.BuildRevoke(mctx.Chat, types.EmptyJID, types.MessageID(id)))
}

// fakeDecoyText adalah decoy `.fakemsg`: teks kosong bertanda isGroupStatus.
func fakeDecoyText() *waE2E.Message {
	return &waE2E.Message{
		ExtendedTextMessage: &waE2E.ExtendedTextMessage{
			Text:        proto.String(""),
			ContextInfo: &waE2E.ContextInfo{IsGroupStatus: proto.Bool(true)},
		},
	}
}

// dmsgDecoyStatus adalah decoy `.dmsg`: groupStatusMessageV2 (resep aslinya).
// Sengaja tanpa MessageContextInfo/messageSecret — decoy ini langsung dihapus,
// isinya tidak perlu bisa dibuka.
func dmsgDecoyStatus() *waE2E.Message {
	return &waE2E.Message{
		GroupStatusMessageV2: &waE2E.FutureProofMessage{
			Message: &waE2E.Message{
				ExtendedTextMessage: &waE2E.ExtendedTextMessage{
					Text:        proto.String(""),
					ContextInfo: &waE2E.ContextInfo{IsGroupStatus: proto.Bool(true)},
				},
			},
		},
	}
}

// fakeEditEnvelope merakit protocolMessage tipe 14 yang harus dikirim dengan
// SendRequestExtra{ID: target}. decoyID adalah id pesan decoy milik bot.
// Tidak dibungkus FutureProofMessage — lihat komentar RegisterFakeMsg.
func fakeEditEnvelope(chat types.JID, decoyID string, newText string) *waE2E.Message {
	return &waE2E.Message{
		ProtocolMessage: &waE2E.ProtocolMessage{
			Key: &waCommon.MessageKey{
				RemoteJID: proto.String(chat.String()),
				FromMe:    proto.Bool(true),
				ID:        proto.String(decoyID),
			},
			Type:        waE2E.ProtocolMessage_MESSAGE_EDIT.Enum(),
			TimestampMS: proto.Int64(time.Now().UnixMilli()),
			EditedMessage: &waE2E.Message{
				ExtendedTextMessage: &waE2E.ExtendedTextMessage{
					Text:        proto.String(newText),
					ContextInfo: &waE2E.ContextInfo{IsGroupStatus: proto.Bool(false)},
				},
			},
		},
	}
}

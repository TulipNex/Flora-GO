package plugins

import (
	"context"
	"fmt"

	"github.com/polymorfa/hypermeow/proto/waE2E"
	"google.golang.org/protobuf/proto"

	"wabot-go/internal/store"
)

func init() {
	// Mode "hide": semua balasan teks di grup dialihkan ke DM owner
	// (lihat hideModeReplyHook). Satu-satunya cara agar grup benar-benar
	// bersih tanpa bubble apapun: jangan kirim apa-apa ke grup.
	store.PrivateReplyHook = hideModeReplyHook
}

// hideModeReplyHook mengalihkan balasan teks di grup ke DM owner bila mode
// bot = "hide". Dipanggil store lewat PrivateReplyHook di awal setiap helper
// teks (ReplyText/SendText/dll).
//
// Kenapa DM, bukan SPR di grup: pesan grup selalu di-fan-out ke semua member
// dan klien selalu me-render sesuatu untuk node yang diterima — isi asli,
// "menunggu pesan", atau bubble kosong dari decoy tak-kelihatan. Nol bubble
// di grup hanya mungkin bila tidak ada pesan yang dikirim ke grup sama sekali.
// Jadi mode hide membalas lewat DM owner; grup tidak menerima apa-apa.
//
// Syarat aktif: chat adalah grup, mode = "hide", pengirim = owner. Bila salah
// satu tidak terpenuhi, kembalikan (false, nil) supaya balasan dikirim normal.
// Bila syarat terpenuhi, balasan HANYA dikirim ke DM — tidak pernah fallback
// ke kiriman grup, supaya isi privat tidak bocor. Kegagalan DM dikembalikan
// sebagai error dengan handled=true, sehingga pemanggil tidak mengirim
// apa-apa ke grup.
func hideModeReplyHook(ctx context.Context, mctx *store.MessageContext, text string) (bool, error) {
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
	// Target DM = owner. Utamakan nomor HP (PN) supaya mendarat di thread DM
	// yang sudah ada; fallback ke Sender apa adanya.
	ownerJID, ok := resolveSenderPN(mctx)
	if !ok || ownerJID.IsEmpty() {
		ownerJID = mctx.Sender
	}
	if ownerJID.IsEmpty() {
		return true, fmt.Errorf("balasan DM gagal: owner tak dikenal")
	}
	// Pesan DM polos (tanpa quote: quote-nya merujuk pesan grup, tidak
	// berlaku di DM). Isi sama dengan yang tadinya mau dibalas di grup.
	dmMsg := &waE2E.Message{
		ExtendedTextMessage: &waE2E.ExtendedTextMessage{
			Text: proto.String(text),
		},
	}
	resp, err := mctx.Client.SendMessage(ctx, ownerJID, dmMsg)
	if err != nil {
		return true, fmt.Errorf("balasan DM gagal: %v", err)
	}
	dmCtx := &store.MessageContext{Client: mctx.Client, Chat: ownerJID, Sender: mctx.Sender, RawEvt: mctx.RawEvt}
	store.LogOutgoing(dmCtx, "hide-dm", text)
	store.TrackBotMessageID(resp.ID, text)
	if store.IsMainClient(mctx.Client) {
		store.ArchiveOutgoingMessage(ownerJID.String(), resp.ID, dmMsg)
	}
	return true, nil
}

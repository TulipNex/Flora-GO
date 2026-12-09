package plugins

import (
	"context"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	waE2E "github.com/polymorfa/hypermeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
	"wabot-go/internal/store"
)

func init() {
	registerPlugin(RegisterMemberLabel)
}

// RegisterMemberLabel mendaftarkan `.setlabel` (tag anggota grup) dan
// `.adminbadge` (tampilkan badge Admin) — keduanya mengirim protocolMessage
// tipe 30 (GROUP_MEMBER_LABEL_CHANGE) ke grup, mengikuti cara WhatsApp Web
// mengirim member label: lewat SendMessage biasa, bukan IQ.
//
//   - `.setlabel <teks>`: pasang tag custom Florian di grup ini (maks 30
//     karakter, teks polos). Tanpa argumen = hapus tag.
//   - `.adminbadge` (alias `.badge`, `.ab`): tampilkan badge Admin Florian
//     di grup ini. Tanpa argumen = cuma badge (label ""). Dengan argumen
//     (mis. `.adminbadge Florian`) = tag "Florian" + badge Admin. Bot harus
//     jadi admin grup supaya badge-nya muncul.
//
// MemberLabel di proto HyperMeow yang ter-vendor cuma punya label +
// labelTimestamp; showAdminBadge (field 3, varint bool) belum ada, jadi
// di-encode sebagai unknown field (tag 0x18, value 0x01) supaya tetap
// terkirim. Field 3 terkonfirmasi dari waproto (whatsapp-rust) yang
// mendefinisikan MemberLabel { label=1, label_timestamp=2,
// show_admin_badge=3 }.
func RegisterMemberLabel(r *Registry) {
	r.Register(Command{
		Name:        "setlabel",
		Aliases:     []string{"tag"},
		Description: "Atur tag anggota Florian di grup ini (.setlabel <teks>, kosong = hapus)",
		Category:    CategoryOwner,
		Handler:     handleSetLabel,
	})
	r.Register(Command{
		Name:        "adminbadge",
		Aliases:     []string{"badge", "ab"},
		Description: "Tampilkan badge Admin Florian di grup ini (.adminbadge [teks], dengan teks = tag + badge)",
		Category:    CategoryOwner,
		Handler:     handleAdminBadge,
	})
}

const memberLabelMaxLen = 30

// sendMemberLabel mengirim protocolMessage GROUP_MEMBER_LABEL_CHANGE ke
// grup saat ini. label kosong = hapus tag.
func sendMemberLabel(ctx context.Context, mctx *store.MessageContext, label string, showAdminBadge bool) error {
	ml := &waE2E.MemberLabel{
		Label:          proto.String(label),
		LabelTimestamp: proto.Int64(time.Now().Unix()),
	}
	if showAdminBadge {
		// Field 3 (showAdminBadge, varint bool=true): tag (3<<3|0)=0x18, value 0x01.
		ml.ProtoReflect().SetUnknown([]byte{0x18, 0x01})
	}
	msg := &waE2E.Message{
		ProtocolMessage: &waE2E.ProtocolMessage{
			Type:        waE2E.ProtocolMessage_GROUP_MEMBER_LABEL_CHANGE.Enum(),
			MemberLabel: ml,
		},
	}
	_, err := mctx.Client.SendMessage(ctx, mctx.Chat, msg)
	return err
}

// requireMemberLabelGate: hanya di grup, hanya owner (label/badge ini
// identitas bot sendiri). Tidak mensyaratkan bot jadi admin — pasang tag
// bisa dilakukan member biasa; badge Admin baru tampil kalau bot memang
// admin grup.
func requireMemberLabelGate(mctx *store.MessageContext) string {
	if !mctx.IsGroup() {
		return "Command ini hanya bisa dipakai di dalam grup."
	}
	if !IsOwner(mctx) {
		return "Hanya owner yang bisa mengatur label/badge bot."
	}
	return ""
}

func handleSetLabel(ctx context.Context, mctx *store.MessageContext) error {
	if msg := requireMemberLabelGate(mctx); msg != "" {
		return store.ReplyText(ctx, mctx, msg)
	}
	label := strings.TrimSpace(mctx.RawArgs)
	if utf8.RuneCountInString(label) > memberLabelMaxLen {
		return store.ReplyText(ctx, mctx, fmt.Sprintf("Tag maksimal %d karakter.", memberLabelMaxLen))
	}
	if err := sendMemberLabel(ctx, mctx, label, false); err != nil {
		return store.ReplyText(ctx, mctx, Fail("Gagal mengatur tag", err))
	}
	if label == "" {
		return store.ReplyText(ctx, mctx, "Tag Florian di grup ini dihapus.")
	}
	return store.ReplyText(ctx, mctx, fmt.Sprintf("Tag Florian di grup ini: %q", label))
}

func handleAdminBadge(ctx context.Context, mctx *store.MessageContext) error {
	if msg := requireMemberLabelGate(mctx); msg != "" {
		return store.ReplyText(ctx, mctx, msg)
	}
	// Tanpa argumen: cuma badge Admin (label ""). Dengan argumen
	// (mis. `.adminbadge Florian`): tag "Florian" + badge Admin.
	label := strings.TrimSpace(mctx.RawArgs)
	if utf8.RuneCountInString(label) > memberLabelMaxLen {
		return store.ReplyText(ctx, mctx, fmt.Sprintf("Tag maksimal %d karakter.", memberLabelMaxLen))
	}
	if err := sendMemberLabel(ctx, mctx, label, true); err != nil {
		return store.ReplyText(ctx, mctx, Fail("Gagal menampilkan badge Admin", err))
	}
	if label == "" {
		return store.ReplyText(ctx, mctx, "Badge Admin Florian ditampilkan di grup ini. (Badge baru muncul kalau Florian memang admin grup.)")
	}
	return store.ReplyText(ctx, mctx, fmt.Sprintf("Florian di grup ini: tag %q + badge Admin. (Badge baru muncul kalau Florian memang admin grup.)", label))
}

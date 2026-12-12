package plugins

import (
	"strings"
	"testing"

	"github.com/polymorfa/hypermeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
)

// TestSanitizeRunInteractive memastikan keluarga interaktif bisa di-.run:
// native-flow (tombol) -> "interaktif", carousel -> "carousel", BloksWidget
// (A2UI) -> "a2ui", plus varian legacy template/tombol/list. ContextInfo
// wajib dibuang supaya quote/stanza basi tidak ikut terkirim.
func TestSanitizeRunInteractive(t *testing.T) {
	ctx := &waE2E.ContextInfo{StanzaID: proto.String("stale")}
	cases := []struct {
		name  string
		msg   *waE2E.Message
		label string
	}{
		{"native-flow", &waE2E.Message{InteractiveMessage: &waE2E.InteractiveMessage{
			InteractiveMessage: &waE2E.InteractiveMessage_NativeFlowMessage_{NativeFlowMessage: &waE2E.InteractiveMessage_NativeFlowMessage{}},
			ContextInfo:        ctx,
		}}, "interaktif"},
		{"carousel", &waE2E.Message{InteractiveMessage: &waE2E.InteractiveMessage{
			InteractiveMessage: &waE2E.InteractiveMessage_CarouselMessage_{CarouselMessage: &waE2E.InteractiveMessage_CarouselMessage{}},
			ContextInfo:        ctx,
		}}, "carousel"},
		{"a2ui", &waE2E.Message{InteractiveMessage: &waE2E.InteractiveMessage{
			BloksWidget: &waE2E.InteractiveMessage_BloksWidget{},
			ContextInfo: ctx,
		}}, "a2ui"},
		{"template", &waE2E.Message{TemplateMessage: &waE2E.TemplateMessage{
			ContextInfo: ctx,
		}}, "template"},
		{"tombol", &waE2E.Message{ButtonsMessage: &waE2E.ButtonsMessage{
			ContextInfo: ctx,
		}}, "tombol"},
		{"list", &waE2E.Message{ListMessage: &waE2E.ListMessage{
			ContextInfo: ctx,
		}}, "list"},
	}
	for _, tc := range cases {
		if !hasRunContent(tc.msg) {
			t.Fatalf("%s: hasRunContent false", tc.name)
		}
		out, label, err := sanitizeRunMessage(tc.msg)
		if err != nil {
			t.Fatalf("%s: sanitize: %v", tc.name, err)
		}
		if label != tc.label {
			t.Fatalf("%s: label=%q, want %q", tc.name, label, tc.label)
		}
		if out.GetMessageContextInfo() != nil {
			t.Fatalf("%s: MessageContextInfo tidak dibuang", tc.name)
		}
		var gotCtx *waE2E.ContextInfo
		switch {
		case out.GetInteractiveMessage() != nil:
			gotCtx = out.GetInteractiveMessage().GetContextInfo()
		case out.GetTemplateMessage() != nil:
			gotCtx = out.GetTemplateMessage().GetContextInfo()
		case out.GetButtonsMessage() != nil:
			gotCtx = out.GetButtonsMessage().GetContextInfo()
		case out.GetListMessage() != nil:
			gotCtx = out.GetListMessage().GetContextInfo()
		}
		if gotCtx != nil {
			t.Fatalf("%s: ContextInfo tidak dibuang", tc.name)
		}
	}
}

// TestSanitizeRunNewsletterImage memastikan gambar forward-an newsletter
// (media domain NON_E2EE + messageContextInfo) tetap bisa di-.run sebagai
// "gambar", dengan kedua context dibuang dan referensi media dipertahankan
// (kirim ulang by-reference, tanpa upload ulang).
func TestSanitizeRunNewsletterImage(t *testing.T) {
	msg := &waE2E.Message{
		ImageMessage: &waE2E.ImageMessage{
			URL:        proto.String("https://mmg.whatsapp.net/o1/v/t24/f2/m233/xxx"),
			Mimetype:   proto.String("image/jpeg"),
			Caption:    proto.String("contoh caption"),
			MediaKey:   []byte("0123456789abcdef0123456789abcdef"),
			DirectPath: proto.String("/o1/v/t24/f2/m233/xxx"),
			ContextInfo: &waE2E.ContextInfo{
				ForwardingScore: proto.Uint32(1),
				IsForwarded:     proto.Bool(true),
				ForwardedNewsletterMessageInfo: &waE2E.ContextInfo_ForwardedNewsletterMessageInfo{
					NewsletterJID: proto.String("120363405040255836@newsletter"),
				},
				StanzaID:      proto.String("stale-id"),
				QuotedMessage: &waE2E.Message{Conversation: proto.String("kutipan lama")},
			},
		},
		MessageContextInfo: &waE2E.MessageContextInfo{
			MessageSecret: []byte("0123456789abcdef0123456789abcdef"),
		},
	}
	if !hasRunContent(msg) {
		t.Fatal("hasRunContent false untuk imageMessage newsletter")
	}
	out, label, err := sanitizeRunMessage(msg)
	if err != nil {
		t.Fatalf("sanitize: %v", err)
	}
	if label != "gambar" {
		t.Fatalf("label=%q, want gambar", label)
	}
	img := out.GetImageMessage()
	if img == nil || img.GetURL() == "" || img.GetDirectPath() == "" || len(img.GetMediaKey()) != 32 {
		t.Fatal("referensi media tidak dipertahankan")
	}
	if out.GetMessageContextInfo() != nil {
		t.Fatal("MessageContextInfo tidak dibuang")
	}
	fci := img.GetContextInfo()
	if fci == nil {
		t.Fatal("ContextInfo forward hilang")
	}
	if !fci.GetIsForwarded() || fci.GetForwardingScore() != 1 {
		t.Fatal("isForwarded/forwardingScore tidak dipertahankan")
	}
	if fci.GetForwardedNewsletterMessageInfo().GetNewsletterJID() != "120363405040255836@newsletter" {
		t.Fatal("info newsletter tidak dipertahankan")
	}
	if fci.GetStanzaID() != "" || fci.GetQuotedMessage() != nil {
		t.Fatal("quote basi ikut terkirim")
	}
}

// TestSanitizeRunRejectsReaction memastikan tipe yang terikat ke pesan lain
// (reaksi) tetap ditolak eksplisit, bukan dikirim diam-diam.
func TestSanitizeRunRejectsReaction(t *testing.T) {
	msg := &waE2E.Message{ReactionMessage: &waE2E.ReactionMessage{
		Text: proto.String("👍"),
	}}
	if _, _, err := sanitizeRunMessage(msg); err == nil {
		t.Fatal("reaksi seharusnya ditolak")
	} else if !strings.Contains(err.Error(), "belum mendukung") {
		t.Fatalf("error tak terduga: %v", err)
	}
}

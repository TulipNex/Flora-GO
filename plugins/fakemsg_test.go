package plugins

import (
	"testing"

	"github.com/polymorfa/hypermeow/proto/waE2E"
	"github.com/polymorfa/hypermeow/types"
)

// fakeEditEnvelope harus berupa protocolMessage tipe 14 POLOS (bukan dibungkus
// EditedMessage FutureProofMessage seperti Client.BuildEdit) dengan Key
// menunjuk pesan decoy — inti trik .fakemsg/.dmsg.
func TestFakeEditEnvelopeShape(t *testing.T) {
	chat := types.NewJID("120363000000000000", types.GroupServer)
	msg := fakeEditEnvelope(chat, "decoy-id", "halo dunia")

	if msg.GetEditedMessage() != nil {
		t.Fatal("envelope tidak boleh dibungkus EditedMessage FutureProofMessage")
	}
	pm := msg.GetProtocolMessage()
	if pm == nil {
		t.Fatal("protocolMessage nil")
	}
	if pm.GetType() != waE2E.ProtocolMessage_MESSAGE_EDIT {
		t.Fatalf("type = %v, mau MESSAGE_EDIT (14)", pm.GetType())
	}
	if got := pm.GetKey().GetID(); got != "decoy-id" {
		t.Fatalf("key.id = %q, mau id decoy", got)
	}
	if !pm.GetKey().GetFromMe() {
		t.Fatal("key.fromMe harus true (decoy milik bot)")
	}
	if got := pm.GetKey().GetRemoteJID(); got != chat.String() {
		t.Fatalf("key.remoteJid = %q, mau %q", got, chat.String())
	}
	if pm.GetTimestampMS() == 0 {
		t.Fatal("timestampMS kosong")
	}
	et := pm.GetEditedMessage().GetExtendedTextMessage()
	if et == nil {
		t.Fatal("editedMessage.extendedTextMessage nil")
	}
	if got := et.GetText(); got != "halo dunia" {
		t.Fatalf("teks = %q", got)
	}
	if et.GetContextInfo().GetIsGroupStatus() {
		t.Fatal("isGroupStatus pada isi edit harus false")
	}
}

func TestDmsgBlankTextIsNul(t *testing.T) {
	if dmsgBlankText != "\x00" {
		t.Fatalf("teks dmsg = %q, mau NUL", dmsgBlankText)
	}
}

// Decoy .fakemsg: teks kosong + isGroupStatus true.
func TestFakeDecoyText(t *testing.T) {
	msg := fakeDecoyText()
	et := msg.GetExtendedTextMessage()
	if et == nil {
		t.Fatal("extendedTextMessage nil")
	}
	if et.GetText() != "" {
		t.Fatalf("decoy harus teks kosong, dapat %q", et.GetText())
	}
	if !et.GetContextInfo().GetIsGroupStatus() {
		t.Fatal("decoy harus isGroupStatus=true")
	}
	if msg.GetProtocolMessage() != nil {
		t.Fatal("decoy tidak boleh mengandung protocolMessage")
	}
}

// Decoy .dmsg mengikuti paste aslinya: groupStatusMessageV2 membungkus teks kosong.
func TestDmsgDecoyStatus(t *testing.T) {
	msg := dmsgDecoyStatus()
	inner := msg.GetGroupStatusMessageV2().GetMessage()
	if inner == nil {
		t.Fatal("groupStatusMessageV2.message nil")
	}
	et := inner.GetExtendedTextMessage()
	if et == nil {
		t.Fatal("inner extendedTextMessage nil")
	}
	if et.GetText() != "" {
		t.Fatalf("decoy harus teks kosong, dapat %q", et.GetText())
	}
	if !et.GetContextInfo().GetIsGroupStatus() {
		t.Fatal("decoy harus isGroupStatus=true")
	}
}

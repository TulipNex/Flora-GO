package plugins

import (
	"testing"
	"time"

	waE2E "github.com/polymorfa/hypermeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
)

// TestMemberLabelEncode memastikan MemberLabel yang dikirim .adminbadge
// benar-benar membawa field 3 (showAdminBadge=true) di wire bytes,
// meskipun field itu belum ada di proto HyperMeow yang ter-vendor dan
// di-encode sebagai unknown field.
func TestMemberLabelEncode(t *testing.T) {
	ml := &waE2E.MemberLabel{
		Label:          proto.String(""),
		LabelTimestamp: proto.Int64(time.Now().Unix()),
	}
	ml.ProtoReflect().SetUnknown([]byte{0x18, 0x01})

	b, err := proto.Marshal(ml)
	if err != nil {
		t.Fatalf("marshal MemberLabel: %v", err)
	}
	// Wire bytes yang diharapkan: 0a 00 (field 1 label="") lalu
	// 10 <varint ts> (field 2) lalu 18 01 (field 3 varint true).
	if len(b) < 4 || b[0] != 0x0a || b[1] != 0x00 {
		t.Fatalf("label kosong tidak ter-encode di awal wire bytes: %x", b)
	}
	if b[len(b)-2] != 0x18 || b[len(b)-1] != 0x01 {
		t.Fatalf("field 3 (showAdminBadge=true) tidak ada di akhir wire bytes: %x", b)
	}
	// Round-trip: unknown field harus bertahan.
	ml2 := &waE2E.MemberLabel{}
	if err := proto.Unmarshal(b, ml2); err != nil {
		t.Fatalf("unmarshal MemberLabel: %v", err)
	}
	if got := ml2.ProtoReflect().GetUnknown(); len(got) != 2 || got[0] != 0x18 || got[1] != 0x01 {
		t.Fatalf("unknown field tidak bertahan setelah round-trip: %x", got)
	}
}

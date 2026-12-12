package plugins

import (
	"context"
	"strings"
	"testing"

	"wabot-go/internal/bridgejob"
)

// TestBuildBridgeMessageNonMedia merakit pesan tiap tipe non-media tanpa
// client WhatsApp (tidak ada kiriman nyata dalam pengujian).
func TestBuildBridgeMessageNonMedia(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name    string
		payload string
		check   func(t *testing.T, label string)
	}{
		{"text", `{"chat":"111@g.us","type":"text","text":"halo @6281","mentions":["6281@s.whatsapp.net"]}`, nil},
		{"poll", `{"chat":"111@g.us","type":"poll","question":"Makan?","options":["Nasi","Mie"],"selectable":2}`, nil},
		{"location", `{"chat":"111@g.us","type":"location","latitude":-6.2,"longitude":106.8,"name":"Jakarta"}`, nil},
		{"live_location", `{"chat":"6281@s.whatsapp.net","type":"live_location","latitude":-6.1754,"longitude":106.8272,"caption":"tes live","accuracy":15,"speed":1.5,"degrees":90,"sequence":3}`, nil},
		{"live_location_default", `{"chat":"6281@s.whatsapp.net","type":"live_location","latitude":-6.1754,"longitude":106.8272}`, nil},
		{"contact", `{"chat":"111@g.us","type":"contact","contact_name":"Mitra","contact_number":"628123456789"}`, nil},
		{"react", `{"chat":"111@g.us","type":"react","target_id":"ABC","target_sender":"6281@s.whatsapp.net","emoji":"🔥"}`, nil},
		{"raw", `{"chat":"111@g.us","type":"raw","raw":{"conversation":"dari raw"}}`, nil},
		{"playground", "{\"chat\":\"111@g.us\",\"type\":\"playground\",\"script\":\"#playground\\ntitle: Halo\\nbody: Isi bubble\\n+ cta reply | Oke\"}", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p, err := bridgejob.Parse([]byte(tc.payload))
			if err != nil {
				t.Fatal(err)
			}
			msg, _, label, err := buildBridgeMessage(ctx, nil, p)
			if err != nil {
				t.Fatalf("build: %v", err)
			}
			if msg == nil || label == "" {
				t.Fatalf("msg/label kosong: %v %q", msg, label)
			}
			switch tc.name {
			case "text":
				ci := msg.GetExtendedTextMessage().GetContextInfo()
				if len(ci.GetMentionedJID()) != 1 {
					t.Fatalf("mentions = %v", ci.GetMentionedJID())
				}
			case "poll":
				poll := msg.GetPollCreationMessage()
				if poll.GetName() != "Makan?" || len(poll.GetOptions()) != 2 || poll.GetSelectableOptionsCount() != 2 {
					t.Fatalf("poll salah: %+v", poll)
				}
				if len(msg.GetMessageContextInfo().GetMessageSecret()) != 32 {
					t.Fatal("poll secret harus 32 byte")
				}
			case "live_location":
				ll := msg.GetLiveLocationMessage()
				if ll.GetDegreesLatitude() != -6.1754 || ll.GetDegreesLongitude() != 106.8272 ||
					ll.GetAccuracyInMeters() != 15 || ll.GetSpeedInMps() != 1.5 ||
					ll.GetDegreesClockwiseFromMagneticNorth() != 90 || ll.GetSequenceNumber() != 3 ||
					ll.GetCaption() != "tes live" {
					t.Fatalf("live location salah: %+v", ll)
				}
			case "live_location_default":
				ll := msg.GetLiveLocationMessage()
				if ll.GetAccuracyInMeters() != 10 || ll.GetSequenceNumber() != 1 || ll.GetCaption() != "" || ll.GetTimeOffset() != 0 {
					t.Fatalf("default live location salah: %+v", ll)
				}
			case "contact":
				if !strings.Contains(msg.GetContactMessage().GetVcard(), "waid=628123456789") {
					t.Fatalf("vcard salah: %s", msg.GetContactMessage().GetVcard())
				}
			case "react":
				key := msg.GetReactionMessage().GetKey()
				if key.GetID() != "ABC" || key.GetParticipant() != "6281@s.whatsapp.net" || key.GetFromMe() {
					t.Fatalf("reaction key salah: %+v", key)
				}
			case "raw":
				if msg.GetConversation() != "dari raw" {
					t.Fatalf("raw conversation = %q", msg.GetConversation())
				}
			}
		})
	}
}

// TestBuildBridgeMessageRejects: payload lolos validasi bentuk tapi gagal
// di perakitan (quote tak ada di arsip, media tanpa client, raw kosong).
func TestBuildBridgeMessageRejects(t *testing.T) {
	ctx := context.Background()
	cases := []string{
		`{"chat":"111@g.us","type":"text","text":"x","quote_id":"TIDAKADA"}`,
		`{"chat":"111@g.us","type":"media","media_kind":"image","url":"https://example.com/x.jpg"}`,
		`{"chat":"111@g.us","type":"raw","raw":{}}`,
		`{"chat":"111@g.us","type":"react","target_id":"TIDAKADA","emoji":"🔥"}`,
	}
	for _, s := range cases {
		p, err := bridgejob.Parse([]byte(s))
		if err != nil {
			t.Fatalf("parse %s: %v", s, err)
		}
		if _, _, _, err := buildBridgeMessage(ctx, nil, p); err == nil {
			t.Errorf("build %s harusnya error", s)
		}
	}
}

// TestBridgeMediaPathGuard: path di luar /root ditolak sebelum baca file.
func TestBridgeMediaPathGuard(t *testing.T) {
	p, err := bridgejob.Parse([]byte(`{"chat":"111@g.us","type":"media","media_kind":"document","path":"/etc/passwd"}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := bridgeMediaBytes(context.Background(), p); err == nil {
		t.Fatal("path /etc harus ditolak")
	}
}

// TestLiveLocationUpdateProgression: update sesi menaikkan sequence dan
// timeOffset, field lain tetap — inilah yang membuat live location
// tampil aktif, bukan kedaluwarsa.
func TestLiveLocationUpdateProgression(t *testing.T) {
	p, err := bridgejob.Parse([]byte(`{"chat":"6281@s.whatsapp.net","type":"live_location","latitude":-6.1754,"longitude":106.8272,"caption":"tes","duration_minutes":15,"update_interval_seconds":30}`))
	if err != nil {
		t.Fatal(err)
	}
	initial := buildLiveLocationMessage(p, bridgeLiveInitialSequence(p), 0).GetLiveLocationMessage()
	if initial.GetSequenceNumber() != 1 || initial.GetTimeOffset() != 0 {
		t.Fatalf("pesan awal salah: seq=%d offset=%d", initial.GetSequenceNumber(), initial.GetTimeOffset())
	}
	update := buildLiveLocationMessage(p, 2, 30).GetLiveLocationMessage()
	if update.GetSequenceNumber() != 2 || update.GetTimeOffset() != 30 {
		t.Fatalf("update salah: seq=%d offset=%d", update.GetSequenceNumber(), update.GetTimeOffset())
	}
	if update.GetDegreesLatitude() != initial.GetDegreesLatitude() ||
		update.GetDegreesLongitude() != initial.GetDegreesLongitude() ||
		update.GetCaption() != "tes" || update.GetAccuracyInMeters() != 10 {
		t.Fatalf("field update berubah: %+v", update)
	}
}

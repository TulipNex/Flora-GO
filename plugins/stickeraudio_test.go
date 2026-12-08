package plugins

import (
	"bytes"
	"strings"
	"testing"

	whatsmeow "github.com/polymorfa/hypermeow"
	"github.com/polymorfa/hypermeow/proto/waE2E"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
)

func TestStickerAudioField134RoundTrip(t *testing.T) {
	sticker := &waE2E.StickerMessage{URL: proto.String("https://example.com/s.webp")}
	// field 26 (audio) sengaja disuntik sebagai unknown field agar ikut
	// ter-marshal bersama StickerMessage.
	rawSticker, err := proto.Marshal(sticker)
	if err != nil {
		t.Fatal(err)
	}
	rawSticker = append(rawSticker, ldField(26, []byte{0x0a, 0x01, 0x41})...)
	sm := &waE2E.StickerMessage{}
	if err := proto.Unmarshal(rawSticker, sm); err != nil {
		t.Fatal(err)
	}

	msg := &waE2E.Message{
		MessageContextInfo: &waE2E.MessageContextInfo{MessageSecret: make([]byte, 32)},
		AudioStickerMessage: &waE2E.FutureProofMessage{
			Message: &waE2E.Message{StickerMessage: sm},
		},
	}
	b, err := proto.Marshal(msg)
	if err != nil {
		t.Fatal(err)
	}

	tag := protowire.AppendTag(nil, 134, protowire.BytesType)
	if !bytes.Contains(b, tag) {
		t.Fatal("field 134 tidak ada di pesan")
	}
	if msg.GetAudioStickerMessage().GetMessage().GetStickerMessage() == nil {
		t.Fatal("stiker di dalam field 134 hilang")
	}
}

func TestStickerAudioField26UsesAudioOneofWrapper(t *testing.T) {
	audio := &waE2E.AudioMessage{URL: proto.String("https://example.com/a.ogg")}
	audioBytes, err := proto.Marshal(audio)
	if err != nil {
		t.Fatal(err)
	}
	// Field 26 adalah field AudioMessage langsung dari oneof Audio —
	// bukan wrapper bertingkat ld(1, ...).
	sm := &waE2E.StickerMessage{}
	if err := proto.Unmarshal(ldField(26, audioBytes), sm); err != nil {
		t.Fatal(err)
	}
	if sm.GetAudioMessage() == nil {
		t.Fatal("field 26 tidak terbaca sebagai StickerMessage.Audio")
	}
	if got := sm.GetAudioMessage().GetURL(); got != "https://example.com/a.ogg" {
		t.Fatalf("AudioMessage di field 26 rusak: %q", got)
	}
}

func TestStickerAudioFullRoundTripKeepsAudio(t *testing.T) {
	up := whatsmeow.UploadResponse{
		URL:           "https://example.com/a.ogg",
		DirectPath:    "/v/t61.24694-24/xyz",
		MediaKey:      bytes.Repeat([]byte{0x11}, 32),
		FileSHA256:    bytes.Repeat([]byte{0x22}, 32),
		FileEncSHA256: bytes.Repeat([]byte{0x33}, 32),
		FileLength:    1234,
	}
	audioBytes, err := buildStickerAudioAudioBytes(up, 1700000000, 5)
	if err != nil {
		t.Fatal(err)
	}
	stickerURL := up
	stickerURL.URL = "https://example.com/s.webp"
	stickerBytes, err := buildStickerAudioStickerBytes(stickerURL, 1700000000, audioBytes)
	if err != nil {
		t.Fatal(err)
	}
	stickerMsg := &waE2E.StickerMessage{}
	if err := proto.Unmarshal(stickerBytes, stickerMsg); err != nil {
		t.Fatal(err)
	}
	msg := &waE2E.Message{
		MessageContextInfo: &waE2E.MessageContextInfo{MessageSecret: bytes.Repeat([]byte{0x44}, 32)},
		StickerMessage:     stickerMsg,
		AudioStickerMessage: &waE2E.FutureProofMessage{
			Message: &waE2E.Message{StickerMessage: stickerMsg},
		},
	}
	wire, err := proto.Marshal(msg)
	if err != nil {
		t.Fatal(err)
	}
	got := &waE2E.Message{}
	if err := proto.Unmarshal(wire, got); err != nil {
		t.Fatal(err)
	}
	for _, label := range []string{"top-level", "field-134"} {
		var sm *waE2E.StickerMessage
		if label == "top-level" {
			sm = got.GetStickerMessage()
		} else {
			sm = got.GetAudioStickerMessage().GetMessage().GetStickerMessage()
		}
		if sm == nil {
			t.Fatalf("%s sticker hilang", label)
		}
		audio := sm.GetAudioMessage()
		if audio == nil {
			t.Fatalf("%s audio hilang", label)
		}
		if audio.GetURL() != "https://example.com/a.ogg" {
			t.Fatalf("%s audio URL rusak: %q", label, audio.GetURL())
		}
	}
}

func TestStickerAudioVideoInputExt(t *testing.T) {
	cases := map[string]string{
		"video/mp4":        ".mp4",
		"video/quicktime":  ".mov",
		"video/webm":       ".webm",
		"video/x-matroska": ".mkv",
		"":                 ".mp4",
	}
	for mime, want := range cases {
		if got := videoInputExt(mime); got != want {
			t.Fatalf("videoInputExt(%q) = %q, ingin %q", mime, got, want)
		}
	}
}

func TestStickerAudioMediaDomainInfoShape(t *testing.T) {
	key := bytes.Repeat([]byte{0x7f}, 32)
	got := mediaDomainInfo(key)
	want := protowire.AppendTag(nil, 74, protowire.BytesType)
	inner := []byte{0x08, 0x01}
	inner = append(inner, ldField(2, key)...)
	want = protowire.AppendBytes(want, inner)
	if !bytes.Equal(got, want) {
		t.Fatalf("bentuk mediaDomainInfo salah:\n got %x\nwant %x", got, want)
	}
}

func TestStickerAudioCropParse(t *testing.T) {
	cases := []struct {
		args []string
		want stickerAudioCropMode
	}{
		{nil, stickerAudioCropFit},
		{[]string{}, stickerAudioCropFit},
		{[]string{"crop"}, stickerAudioCropCenter},
		{[]string{" CROP "}, stickerAudioCropCenter},
		{[]string{"up"}, stickerAudioCropTop},
		{[]string{"bottom"}, stickerAudioCropBottom},
		{[]string{"left"}, stickerAudioCropLeft},
		{[]string{"right"}, stickerAudioCropRight},
		// Caption bebas tidak boleh dianggap flag yang salah.
		{[]string{"lucu"}, stickerAudioCropFit},
		// Hanya argumen pertama yang dibaca.
		{[]string{"crop", "up"}, stickerAudioCropCenter},
		{[]string{"lucu", "crop"}, stickerAudioCropFit},
	}
	for _, tc := range cases {
		if got := parseStickerAudioCrop(tc.args); got != tc.want {
			t.Fatalf("parseStickerAudioCrop(%v) = %d, ingin %d", tc.args, got, tc.want)
		}
	}
}

func TestStickerAudioVideoFilter(t *testing.T) {
	fit := stickerAudioVideoFilter(stickerAudioCropFit)
	if !strings.Contains(fit, "pad=512:512") {
		t.Fatalf("mode fit harus memakai pad transparan: %q", fit)
	}

	cropCases := map[stickerAudioCropMode]string{
		stickerAudioCropCenter: `crop=min(iw\,ih):min(iw\,ih),scale=512:512`,
		stickerAudioCropTop:    `crop=min(iw\,ih):min(iw\,ih):(iw-ow)/2:0,scale=512:512`,
		stickerAudioCropBottom: `crop=min(iw\,ih):min(iw\,ih):(iw-ow)/2:ih-oh,scale=512:512`,
		stickerAudioCropLeft:   `crop=min(iw\,ih):min(iw\,ih):0:(ih-oh)/2,scale=512:512`,
		stickerAudioCropRight:  `crop=min(iw\,ih):min(iw\,ih):iw-ow:(ih-oh)/2,scale=512:512`,
	}
	for mode, want := range cropCases {
		got := stickerAudioVideoFilter(mode)
		if !strings.Contains(got, want) {
			t.Fatalf("filter mode %d salah:\n got %q\nbutuh %q", mode, got, want)
		}
		if strings.Contains(got, "pad=") {
			t.Fatalf("filter crop mode %d tidak boleh memakai pad: %q", mode, got)
		}
		if !strings.HasPrefix(got, "fps=fps=10,") || !strings.HasSuffix(got, "format=rgba") {
			t.Fatalf("filter mode %d kehilangan fps/format: %q", mode, got)
		}
	}
}

func TestStickerAudioTargetDuration(t *testing.T) {
	cases := map[float64]float64{
		0:    1,
		-2:   1,
		0.04: 0.1,
		1.04: 1.0,
		3.42: 3.4,
		3.46: 3.5,
		9.96: 10,
		12:   10,
	}
	for in, want := range cases {
		if got := stickerAudioTargetDuration(in); got != want {
			t.Fatalf("stickerAudioTargetDuration(%v) = %v, ingin %v", in, got, want)
		}
	}
}

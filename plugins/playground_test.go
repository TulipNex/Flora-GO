package plugins

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/polymorfa/hypermeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
)

const playTestScript = `#playground
title: Promo Kopi
body: Diskon 20% untuk semua menu hari ini.
footer: Flora • Promo
image: https://contoh.com/promo.jpg
+ cta url | Beli Sekarang | https://contoh.com/beli
+ cta reply | Tanya Admin
`

func TestPlaygroundParseInteractive(t *testing.T) {
	sp, errs := playParse(playTestScript)
	if len(errs) != 0 {
		t.Fatalf("parse error: %v", errs)
	}
	if sp.kind != playKindInteractive {
		t.Fatalf("kind = %q, mau interactive", sp.kind)
	}
	if sp.title != "Promo Kopi" || sp.footer != "Flora • Promo" {
		t.Fatalf("field header/footer salah: %+v", sp)
	}
	if sp.image != "https://contoh.com/promo.jpg" {
		t.Fatalf("image = %q", sp.image)
	}
	if len(sp.buttons) != 2 {
		t.Fatalf("buttons = %d, mau 2", len(sp.buttons))
	}
	if b := sp.buttons[0]; b.typ != "url" || b.label != "Beli Sekarang" || b.arg != "https://contoh.com/beli" {
		t.Fatalf("tombol url salah: %+v", b)
	}
	if b := sp.buttons[1]; b.typ != "reply" || b.label != "Tanya Admin" || b.arg != "" {
		t.Fatalf("tombol reply salah: %+v", b)
	}
}

func TestPlaygroundMarker(t *testing.T) {
	if !playHasMarker("\n\n" + playMarker + "\ntitle: x") {
		t.Fatal("marker setelah baris kosong harus diterima")
	}
	if !playHasMarker(strings.ToUpper(playMarker)) {
		t.Fatal("marker harus case-insensitive")
	}
	if playHasMarker("title: x\n" + playMarker) {
		t.Fatal("marker di tengah script tidak boleh diterima")
	}
	if playHasMarker(playMarker + "x") {
		t.Fatal("marker dengan akhiran lain tidak boleh diterima")
	}
}

func TestPlaygroundParseErrors(t *testing.T) {
	cases := []struct {
		name   string
		script string
		want   string
	}{
		{"tanpa marker", "title: x", "Baris pertama"},
		{"kunci asing", playMarker + "\nbodyy: x", "kunci `bodyy`"},
		{"baris asing", playMarker + "\nhalo dunia", "baris tidak dikenal"},
		{"tipe cta asing", playMarker + "\n+ cta nope | X", "tipe CTA"},
		{"row tanpa select", playMarker + "\n+ row | A", "harus ditulis setelah"},
		{"hapus berlebihan", playMarker + "\n- cta 2", "tidak ada"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, errs := playParse(tc.script)
			if len(errs) == 0 {
				t.Fatal("mau error, dapat kosong")
			}
			joined := strings.Join(errs, "\n")
			if !strings.Contains(joined, tc.want) {
				t.Fatalf("error %q tidak memuat %q", joined, tc.want)
			}
		})
	}
}

func TestPlaygroundDeleteButton(t *testing.T) {
	sp, errs := playParse(playMarker + "\nbody: x\n+ cta reply | A\n+ cta reply | B\n+ cta reply | C\n- cta 2")
	if len(errs) != 0 {
		t.Fatalf("parse error: %v", errs)
	}
	if len(sp.buttons) != 2 || sp.buttons[0].label != "A" || sp.buttons[1].label != "C" {
		t.Fatalf("hasil hapus salah: %+v", sp.buttons)
	}
}

func TestPlaygroundSplitEscaped(t *testing.T) {
	got := playSplit(`url | A \| B | https://x`)
	want := []string{"url", "A | B", "https://x"}
	if len(got) != len(want) {
		t.Fatalf("split = %#v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("bagian %d = %q, mau %q", i, got[i], want[i])
		}
	}
}

// TestPlaygroundButtonAlias memastikan skrip lama (`+ button` / `- button N`)
// tetap diterima setelah istilahnya diganti menjadi `cta`.
func TestPlaygroundButtonAlias(t *testing.T) {
	sp, errs := playParse(playMarker + "\nbody: x\n+ button reply | Lama\n+ cta reply | Baru\n- button 2")
	if len(errs) != 0 {
		t.Fatalf("parse error: %v", errs)
	}
	if errs := playValidate(&sp); len(errs) != 0 {
		t.Fatalf("validate error: %v", errs)
	}
	if len(sp.buttons) != 1 || sp.buttons[0].label != "Lama" {
		t.Fatalf("campuran cta/button tidak seperti mau: %+v", sp.buttons)
	}
}

func TestPlaygroundValidate(t *testing.T) {
	cases := []struct {
		name   string
		script string
		want   string
	}{
		{"body kosong", playMarker + "\n+ cta reply | A", "`body:` wajib"},
		{"carousel tanpa kartu", playMarker + "\nbody: x\nslot: carousel", "minimal satu `+ card`"},
		{"cta di luar kartu", playMarker + "\nbody: x\n+ cta reply | A\n+ card | C | B", "di luar kartu"},
		{"kartu dengan slot buttons", playMarker + "\nbody: x\nslot: buttons\n+ card | C | B", "tidak terpakai"},
		{"label panjang", playMarker + "\nbody: x\n+ cta url | " + strings.Repeat("A", 1001) + " | https://x", "label 1001 rune"},
		{"row judul panjang", playMarker + "\nbody: x\n+ cta select | Pilih\n+ row | " + strings.Repeat("B", 1001) + " | isi", "judul 1001 rune"},
		{"row deskripsi panjang", playMarker + "\nbody: x\n+ cta select | Pilih\n+ row | Opsi | " + strings.Repeat("C", 1001), "deskripsi 1001 rune"},
		{"url salah", playMarker + "\nbody: x\n+ cta url | A | ftp://x", "harus diawali http"},
		{"gambar kartu url salah", playMarker + "\nbody: x\nslot: carousel\n+ card | C | B | ftp://x", "kartu 1 gambar: URL harus diawali http"},
		{"airich footer", playMarker + "\nkind: airich\nbody: x\nfooter: y", "tidak memakai `footer:`"},
		{"event tanpa judul", playMarker + "\nkind: event", "butuh `title:`"},
		{"phone dengan field", playMarker + "\nkind: phone\ntitle: x", "tidak memakai field lain"},
		{"kind asing", playMarker + "\nkind: video", "tidak dikenal"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sp, errs := playParse(tc.script)
			if len(errs) == 0 {
				errs = playValidate(&sp)
			}
			joined := strings.Join(errs, "\n")
			if !strings.Contains(joined, tc.want) {
				t.Fatalf("error %q tidak memuat %q", joined, tc.want)
			}
		})
	}
}

func TestPlaygroundLongTextAccepted(t *testing.T) {
	long := strings.Repeat("A", playMaxLabel)
	script := playMarker + "\nbody: x\n+ cta reply | " + long +
		"\n+ cta select | Pilih\n+ row | " + long + " | " + long
	sp, errs := playParse(script)
	if len(errs) != 0 {
		t.Fatalf("parse error: %v", errs)
	}
	if errs := playValidate(&sp); len(errs) != 0 {
		t.Fatalf("label/teks row %d rune harus lolos, dapat: %v", playMaxLabel, errs)
	}
	if got := utf8.RuneCountInString(sp.buttons[0].label); got != playMaxLabel {
		t.Fatalf("panjang label = %d, mau %d", got, playMaxLabel)
	}
	if got := utf8.RuneCountInString(sp.buttons[1].rows[0].title); got != playMaxRowText {
		t.Fatalf("panjang judul row = %d, mau %d", got, playMaxRowText)
	}
	if got := utf8.RuneCountInString(sp.buttons[1].rows[0].desc); got != playMaxRowText {
		t.Fatalf("panjang deskripsi row = %d, mau %d", got, playMaxRowText)
	}
}

func TestPlaygroundBuildInteractive(t *testing.T) {
	sp, errs := playParse(playTestScript)
	if len(errs) != 0 {
		t.Fatalf("parse error: %v", errs)
	}
	if errs := playValidate(&sp); len(errs) != 0 {
		t.Fatalf("validate error: %v", errs)
	}
	msg, err := playBuild(context.Background(), sp, nil, nil)
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	im := msg.GetInteractiveMessage()
	if im == nil {
		t.Fatal("bukan interactive message")
	}
	if got := im.GetBody().GetText(); got != sp.body {
		t.Fatalf("body = %q", got)
	}
	if got := im.GetHeader().GetTitle(); got != "Promo Kopi" {
		t.Fatalf("title = %q", got)
	}
	if got := im.GetFooter().GetText(); got != "Flora • Promo" {
		t.Fatalf("footer = %q", got)
	}

	nf := im.GetNativeFlowMessage()
	if nf == nil || len(nf.GetButtons()) != 2 {
		t.Fatalf("native flow buttons = %+v", nf)
	}
	var params map[string]string
	if err := json.Unmarshal([]byte(nf.GetButtons()[1].GetButtonParamsJSON()), &params); err != nil {
		t.Fatalf("params bukan JSON: %v", err)
	}
	if params["id"] != "play:2" || params["display_text"] != "Tanya Admin" {
		t.Fatalf("params reply = %+v", params)
	}
}

func TestPlaygroundBuildCarousel(t *testing.T) {
	script := playMarker + `
slot: carousel
body: Pilih paket.
+ card | Basic | Akses standar. | https://contoh.com/basic.jpg
+ cta url | Detail | https://contoh.com/basic
+ card | Premium | Semua fitur.
+ cta url | Detail | https://contoh.com/premium
`
	sp, errs := playParse(script)
	if len(errs) != 0 {
		t.Fatalf("parse error: %v", errs)
	}
	if errs := playValidate(&sp); len(errs) != 0 {
		t.Fatalf("validate error: %v", errs)
	}
	if sp.cards[0].image != "https://contoh.com/basic.jpg" || sp.cards[1].image != "" {
		t.Fatalf("gambar kartu salah: %+v", sp.cards)
	}
	cardImg := &waE2E.ImageMessage{URL: proto.String("https://mmg.whatsapp.net/basic.enc")}
	msg, err := playBuildWithCardImages(context.Background(), sp, nil, []*waE2E.ImageMessage{cardImg, nil}, nil)
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	carousel := msg.GetInteractiveMessage().GetCarouselMessage()
	if carousel.GetMessageVersion() != 1 {
		t.Fatalf("message version carousel = %d, mau 1", carousel.GetMessageVersion())
	}
	if carousel.GetCarouselCardType() != waE2E.InteractiveMessage_CarouselMessage_HSCROLL_CARDS {
		t.Fatalf("tipe kartu carousel = %v, mau HSCROLL_CARDS", carousel.GetCarouselCardType())
	}
	cards := carousel.GetCards()
	if len(cards) != 2 {
		t.Fatalf("kartu = %d, mau 2", len(cards))
	}
	if cards[0].GetHeader().GetTitle() != "Basic" || cards[1].GetHeader().GetTitle() != "Premium" {
		t.Fatalf("judul kartu salah: %q / %q", cards[0].GetHeader().GetTitle(), cards[1].GetHeader().GetTitle())
	}
	for i, c := range cards {
		if n := len(c.GetNativeFlowMessage().GetButtons()); n != 1 {
			t.Fatalf("kartu %d punya %d tombol, mau 1", i+1, n)
		}
	}
	if got := cards[0].GetHeader().GetImageMessage(); got != cardImg {
		t.Fatalf("header gambar kartu pertama = %+v, mau gambar terupload", got)
	}
	if !cards[0].GetHeader().GetHasMediaAttachment() {
		t.Fatal("kartu bergambar harus hasMediaAttachment")
	}
	if cards[1].GetHeader().GetImageMessage() != nil || cards[1].GetHeader().GetHasMediaAttachment() {
		t.Fatal("kartu tanpa gambar tidak boleh punya media header")
	}
}

func TestPlaygroundBuildA2UI(t *testing.T) {
	script := playMarker + `
body: Ringkasan.
+ a2ui heading | Dashboard
+ a2ui card | Memori | Alloc 18 MB
+ cta url | Monitor | https://contoh.com
`
	sp, errs := playParse(script)
	if len(errs) != 0 {
		t.Fatalf("parse error: %v", errs)
	}
	if errs := playValidate(&sp); len(errs) != 0 {
		t.Fatalf("validate error: %v", errs)
	}
	msg, err := playBuild(context.Background(), sp, nil, nil)
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	im := msg.GetInteractiveMessage()
	if im.GetBloksWidget() == nil {
		t.Fatal("bloks widget tidak terpasang")
	}
	if im.GetBloksWidget().GetType() != "im_a2ui" {
		t.Fatalf("tipe widget = %q", im.GetBloksWidget().GetType())
	}
	if data := im.GetBloksWidget().GetData(); !strings.Contains(data, "createSurface") || !strings.Contains(data, "Dashboard") {
		t.Fatalf("data A2UI tidak memuat surface/heading: %s", data)
	}
	if n := len(im.GetNativeFlowMessage().GetButtons()); n != 1 {
		t.Fatalf("tombol = %d, mau 1", n)
	}
}

func TestPlaygroundBuildAirich(t *testing.T) {
	script := playMarker + `
kind: airich
title: Portal
+ section md | Baca dokumentasi.
+ section link | Dokumentasi | https://go.dev/doc/
`
	sp, errs := playParse(script)
	if len(errs) != 0 {
		t.Fatalf("parse error: %v", errs)
	}
	if errs := playValidate(&sp); len(errs) != 0 {
		t.Fatalf("validate error: %v", errs)
	}
	msg, err := playBuild(context.Background(), sp, nil, nil)
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	data := string(msg.GetBotForwardedMessage().GetMessage().GetRichResponseMessage().GetUnifiedResponse().GetData())
	if !strings.Contains(data, "Portal") || !strings.Contains(data, "GenAIFooterActionPrimitive") {
		t.Fatalf("payload airich tidak lengkap: %s", data)
	}
}

func TestPlaygroundBuildAirichV47Sections(t *testing.T) {
	script := playMarker + `
kind: airich
title: AI Tour
body: Ringkasan tur.
+ section code | python | def greet(): return 'hello'
+ section table | Nama,Peran | Nixel,Dev | Flora,Bot
+ section suggest | Lanjutkan | Selesai
+ section tip | Tips menggunakan fitur ini
+ section meta | Versi 4.7
+ section imagine | https://contoh.com/img.jpg | GENERATING | Menyiapkan gambar...
+ section source | Dokumentasi | Panduan | https://contoh.com/docs | https://contoh.com/icon.png
`
	sp, errs := playParse(script)
	if len(errs) != 0 {
		t.Fatalf("parse error: %v", errs)
	}
	if errs := playValidate(&sp); len(errs) != 0 {
		t.Fatalf("validate error: %v", errs)
	}
	msg, err := playBuild(context.Background(), sp, nil, nil)
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	rich := msg.GetBotForwardedMessage().GetMessage().GetRichResponseMessage()
	if rich == nil {
		t.Fatal("RichResponseMessage nil")
	}
	data := string(rich.GetUnifiedResponse().GetData())
	for _, expected := range []string{
		"GenAICodeUXPrimitive",
		"GenATableUXPrimitive",
		"GenAIFollowUpSuggestionPillPrimitive",
		"GenAIMetadataTextPrimitive",
		"GenAIImaginePrimitive",
		"GenAISearchCitationItem",
		"Menyiapkan gambar...",
	} {
		if !strings.Contains(data, expected) {
			t.Errorf("data tidak memuat %q: %s", expected, data)
		}
	}
	if len(rich.GetSubmessages()) < 4 {
		t.Fatalf("submessages kurang: %d", len(rich.GetSubmessages()))
	}
}

func TestPlaygroundBuildEventPhone(t *testing.T) {
	ev, err := playBuild(context.Background(), playSpec{kind: playKindEvent, title: "Meetup"}, nil, []byte{0xFF, 0xD8})
	if err != nil {
		t.Fatalf("build event: %v", err)
	}
	if got := ev.GetEventInviteMessage().GetEventTitle(); got != "Meetup" {
		t.Fatalf("judul event = %q", got)
	}
	if n := len(ev.GetEventInviteMessage().GetJPEGThumbnail()); n != 2 {
		t.Fatalf("thumbnail = %d byte", n)
	}

	phone, err := playBuild(context.Background(), playSpec{kind: playKindPhone}, nil, nil)
	if err != nil {
		t.Fatalf("build phone: %v", err)
	}
	if phone.GetRequestPhoneNumberMessage() == nil {
		t.Fatal("bukan RequestPhoneNumberMessage")
	}
}

func TestPlaygroundUsage(t *testing.T) {
	all := playUsage("")
	for _, want := range []string{playMarker, "*Alur*", "*Umum*", "*CTA*", "*Carousel*", "*A2UI*", "*Airich*", "*Event*", "*Contoh*"} {
		if !strings.Contains(all, want) {
			t.Fatalf("referensi tidak memuat %q", want)
		}
	}
	filtered := playUsage("cta")
	if !strings.Contains(filtered, "*CTA*") {
		t.Fatal("filter cta tidak menampilkan seksi CTA")
	}
	if strings.Contains(filtered, "*Carousel*") {
		t.Fatal("filter cta masih menampilkan seksi carousel")
	}
}

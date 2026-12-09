package plugins

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	whatsmeow "github.com/polymorfa/hypermeow"
	"github.com/polymorfa/hypermeow/proto/waE2E"
	"wabot-go/internal/messaging"
	"wabot-go/internal/messaging/msgbuilder"
	"wabot-go/internal/store"
)

func init() {
	registerPlugin(RegisterCarousel)
}

// RegisterCarousel mendaftarkan command `.carousel` (alias `.caro`)
// kategori Umum: mengirim pesan carousel interaktif (kartu geser).
//
// Tanpa argumen -> carousel demo bawaan (3 kartu bergambar).
// Dengan argumen -> kartu kustom, format per kartu "Judul|Isi kartu"
// dipisahkan ";" — wajib 2 kartu, maksimal caroMaxCards kartu:
//
//	.carousel Promo|Diskon hari ini;Info|Buka jam 9-17
func RegisterCarousel(r *Registry) {
	r.Register(Command{
		Name:        "carousel",
		Aliases:     []string{"caro"},
		Description: "Kirim pesan carousel kartu geser (.carousel / .caro)",
		Category:    CategoryUmum,
		Handler:     handleCarousel,
	})
}

// caroMaxCards batas jumlah kartu per carousel kustom.
const caroMaxCards = 10

// caroDemoImage gambar header kartu demo: thumbnail yang sama dengan
// MENU_THUMB_URL bot (sudah dipakai .menu, jadi pasti bisa diunduh).
const caroDemoImage = "https://files.catbox.moe/r5mhgg.jpg"

const caroUsage = "Format: .carousel Judul 1|Isi 1;Judul 2|Isi 2\n" +
	"Minimal 2 kartu, maksimal 10 kartu. Tanpa argumen = carousel demo."

func handleCarousel(ctx context.Context, mctx *store.MessageContext) error {
	raw := strings.TrimSpace(mctx.RawArgs)

	carousel := msgbuilder.NewCarousel()
	carousel.SetFooter("Florian")

	if raw == "" {
		// Demo: setiap kartu WAJIB bergambar header. Klien WhatsApp
		// menolak render carousel yang kartunya tanpa media (pesan
		// jatuh jadi "versi WhatsApp Anda tidak mendukungnya").
		img, err := caroFetchHeaderImage(ctx, mctx)
		if err != nil {
			return store.ReplyText(ctx, mctx, "Gagal menyiapkan gambar demo carousel: "+err.Error())
		}
		carousel.SetBody("🎠 *Carousel Demo*\nGeser kartunya ke samping. Bikin punyamu sendiri:\n.carousel Judul 1|Isi 1;Judul 2|Isi 2")
		carousel.AddCard(msgbuilder.NewCard().
			SetTitle("Kartu Pertama").
			SetBody("Setiap kartu carousel bisa punya judul, isi teks, gambar header, dan tombolnya sendiri.").
			SetHeaderImage(img).
			AddQuickReply("caro:demo:1", "Pilih ini"))
		carousel.AddCard(msgbuilder.NewCard().
			SetTitle("Kartu Kedua").
			SetBody("Tombol di kartu bisa berupa quick reply seperti di bawah ini, atau tombol buka URL.").
			SetHeaderImage(img).
			AddQuickReply("caro:demo:2", "Siap"))
		carousel.AddCard(msgbuilder.NewCard().
			SetTitle("Kode Sumber").
			SetBody("Carousel ini dibuat plugin .carousel di Flora-Go, pakai msgbuilder bawaan repo ini.").
			SetHeaderImage(img).
			AddURLButton("Lihat Repo", "https://github.com/TulipNex/Flora-Go"))
	} else {
		parts := strings.Split(raw, ";")
		if len(parts) > caroMaxCards {
			return store.ReplyText(ctx, mctx, fmt.Sprintf("Kebanyakan kartu (maksimal %d).\n%s", caroMaxCards, caroUsage))
		}
		cards := 0
		for i, part := range parts {
			kv := strings.SplitN(part, "|", 2)
			title := strings.TrimSpace(kv[0])
			body := ""
			if len(kv) == 2 {
				body = strings.TrimSpace(kv[1])
			}
			if title == "" && body == "" {
				continue
			}
			card := msgbuilder.NewCard().SetTitle(title).SetBody(body)
			card.AddQuickReply(fmt.Sprintf("caro:%d", i+1), "Pilih")
			carousel.AddCard(card)
			cards++
		}
		if cards < 2 {
			return store.ReplyText(ctx, mctx, "Carousel butuh minimal 2 kartu.\n"+caroUsage)
		}
		carousel.SetBody("🎠 *Carousel*")
	}

	_, err := store.SendMessage(ctx, mctx, carousel.Build(), whatsmeow.SendRequestExtra{ID: whatsmeow.GenerateMessageID()})
	return err
}

// caroFetchHeaderImage mengunduh gambar demo lalu meng-upload-nya ke
// server WhatsApp menjadi ImageMessage siap header kartu.
func caroFetchHeaderImage(ctx context.Context, mctx *store.MessageContext) (*waE2E.ImageMessage, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, caroDemoImage, nil)
	if err != nil {
		return nil, err
	}
	httpClient := &http.Client{Timeout: 20 * time.Second}
	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("unduh gambar demo gagal: HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	jpeg := messaging.HeaderJPEG(data, 1600, 85)
	if len(jpeg) == 0 {
		return nil, fmt.Errorf("gambar demo tidak bisa dibaca (butuh JPEG/PNG/GIF/WebP)")
	}
	return messaging.UploadImageMessage(ctx, mctx.Client, jpeg)
}

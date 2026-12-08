package plugins

import (
	"context"
	"fmt"
	"strings"

	"wabot-go/internal/messaging/msgbuilder"
	"wabot-go/internal/store"

	whatsmeow "github.com/polymorfa/hypermeow"
)

func init() {
	registerPlugin(RegisterA2UIPlayground)
}

// RegisterA2UIPlayground mendaftarkan command `.a2ui` (alias `.bloks`)
// kategori Alat: playground widget A2UI v0.9 (Meta Bloks) via A2UIBuilder
// bawaan repo (internal/messaging/msgbuilder/a2ui.go).
// Tanpa argumen -> demo lengkap (heading, teks, gambar banner, kartu,
// tombol URL). Dengan argumen -> widget kustom:
// .a2ui Judul | Teks [| https://url]
// Rendering di klien sudah teruji tampil; teks dibungkus AddSectionCard
// (Card) supaya tidak menempel di pinggir bubble — A2UI v0.9 tidak punya
// properti padding, tapi renderer Bloks memberi padding di dalam Card.
func RegisterA2UIPlayground(r *Registry) {
	r.Register(Command{
		Name:        "a2ui",
		Aliases:     []string{"bloks"},
		Description: "Playground widget A2UI (.a2ui)",
		Category:    CategoryAlat,
		Handler:     handleA2UIPlayground,
	})
}

const a2uiDemoImage = "https://files.catbox.moe/r5mhgg.jpg"

const a2uiUsage = "Pakai: .a2ui | .a2ui Judul | Teks | https://url (URL boleh kosong)"

func handleA2UIPlayground(ctx context.Context, mctx *store.MessageContext) error {
	raw := strings.TrimSpace(mctx.RawArgs)

	b := msgbuilder.NewA2UI()
	b.SetFooter("Florian \u2022 A2UI")

	if raw == "" {
		// Demo lengkap: judul + intro dibungkus kartu supaya ber-padding,
		// banner gambar full-bleed, lalu satu kartu contoh.
		b.SetBody("Widget A2UI \u2014 demo Flora")
		b.AddSectionCard("demo_head", "Widget A2UI", "h1", "Ini contoh Server-Driven UI A2UI v0.9 (Meta Bloks) yang dikirim Florian. Kalau widget ini tampil, berarti klienmu mendukung BloksWidget im_a2ui.")
		b.AddImage("demo_img", a2uiDemoImage)
		b.AddCardBox("demo_card", "Kartu A2UI", "Kartu ini dirakit dari komponen Card + Column + Text di dalam surface yang sama.")
		b.AddURLButton("Buka a2ui.org", "https://a2ui.org/")
	} else {
		// Kustom: Judul | Teks [| URL]
		parts := strings.Split(raw, "|")
		if len(parts) < 2 || strings.TrimSpace(parts[0]) == "" || strings.TrimSpace(parts[1]) == "" {
			return store.ReplyText(ctx, mctx, a2uiUsage)
		}
		title := strings.TrimSpace(parts[0])
		text := strings.TrimSpace(parts[1])
		b.SetBody(title)
		b.AddSectionCard("custom_head", title, "h1", text)
		if len(parts) >= 3 {
			if u := strings.TrimSpace(parts[2]); u != "" {
				b.AddURLButton("Buka tautan", u)
			}
		}
	}

	_, err := mctx.Client.SendMessage(ctx, mctx.Chat, b.Build(), whatsmeow.SendRequestExtra{ID: whatsmeow.GenerateMessageID()})
	if err != nil {
		return store.ReplyText(ctx, mctx, fmt.Sprintf("Gagal kirim widget A2UI: %v", err))
	}
	return nil
}
